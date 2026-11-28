// SPDX-License-Identifier: MIT OR Apache-2.0

// Package s3 implements the Amazon S3 compatible HTTP API.
package s3

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/paps-jp/pinion/internal/auth"
	"github.com/paps-jp/pinion/internal/ext"
	"github.com/paps-jp/pinion/internal/s3err"
	"github.com/paps-jp/pinion/internal/storage"
)

// Server serves the S3 API.
type Server struct {
	Layer  *storage.ClusterLayer
	Auth   *auth.Verifier
	Region string
	// Domains enables virtual-host style requests (bucket.<domain>).
	Domains []string
	Log     *slog.Logger
	Events  ext.EventSink
	// Ready reports readiness for /minio/health/ready; nil means ready.
	Ready func() bool
}

type request struct {
	s      *Server
	w      http.ResponseWriter
	r      *http.Request
	id     string
	bucket string
	key    string
	auth   *auth.Result
}

func (q *request) ctx() context.Context { return q.r.Context() }

func newRequestID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return strings.ToUpper(hex.EncodeToString(b[:]))
}

type statusWriter struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(p)
	w.bytes += int64(n)
	return n, err
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	start := time.Now()
	w := &statusWriter{ResponseWriter: rw}
	id := newRequestID()
	h := w.Header()
	h.Set("Server", "Pinion")
	h.Set("X-Amz-Request-Id", id)
	h.Set("X-Amz-Id-2", id)
	h.Set("Accept-Ranges", "bytes")
	if r.Header.Get("Origin") != "" {
		// Browser access via presigned URLs; full CORS rules arrive in P1.
		h.Set("Access-Control-Allow-Origin", "*")
		h.Set("Access-Control-Expose-Headers", "ETag, x-amz-request-id, x-amz-version-id")
	}
	defer func() {
		lvl := slog.LevelDebug
		if w.status >= 500 {
			lvl = slog.LevelWarn
		}
		s.Log.Log(r.Context(), lvl, "request", "method", r.Method, "path", r.URL.Path,
			"query", r.URL.RawQuery, "status", w.status, "bytes", w.bytes,
			"duration", time.Since(start).String(), "requestId", id, "remote", r.RemoteAddr)
	}()
	if s.serveHealth(w, r) {
		return
	}
	q := &request{s: s, w: w, r: r, id: id}
	q.bucket, q.key = s.route(r)
	if r.Method == http.MethodOptions {
		s.preflight(w, r)
		return
	}
	res, err := s.Auth.Verify(r)
	if err != nil {
		q.writeError(err)
		return
	}
	q.auth = res
	if err := q.dispatch(); err != nil {
		q.writeError(err)
	}
}

func (s *Server) preflight(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Access-Control-Allow-Methods", "GET, PUT, POST, DELETE, HEAD")
	if v := r.Header.Get("Access-Control-Request-Headers"); v != "" {
		h.Set("Access-Control-Allow-Headers", v)
	}
	h.Set("Access-Control-Max-Age", "3600")
	w.WriteHeader(http.StatusOK)
}

var healthPaths = map[string]bool{
	"/minio/health/live": true, "/minio/health/ready": true, "/minio/health/cluster": true,
	"/minio/health/cluster/read": true, "/pinion/health/live": true, "/pinion/health/ready": true,
}

func (s *Server) serveHealth(w http.ResponseWriter, r *http.Request) bool {
	if !healthPaths[r.URL.Path] || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
		return false
	}
	live := strings.HasSuffix(r.URL.Path, "/live")
	if !live && s.Ready != nil && !s.Ready() {
		w.WriteHeader(http.StatusServiceUnavailable)
		return true
	}
	w.WriteHeader(http.StatusOK)
	return true
}

// route extracts bucket and key from a path-style or virtual-host request.
func (s *Server) route(r *http.Request) (bucket, key string) {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.ToLower(host)
	for _, d := range s.Domains {
		if strings.HasSuffix(host, "."+d) {
			return strings.TrimSuffix(host, "."+d), strings.TrimPrefix(r.URL.Path, "/")
		}
	}
	p := strings.TrimPrefix(r.URL.Path, "/")
	bucket, key, _ = strings.Cut(p, "/")
	return bucket, key
}

func has(r *http.Request, name string) bool {
	_, ok := r.URL.Query()[name]
	return ok
}

func (q *request) dispatch() error {
	r := q.r
	if q.bucket == "" {
		if r.Method == http.MethodGet {
			return q.listBuckets()
		}
		return s3err.MethodNotAllowed
	}
	if err := validBucketName(q.bucket); err != nil && !(r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodDelete) {
		return err
	}
	if q.key == "" {
		return q.dispatchBucket()
	}
	return q.dispatchObject()
}

// Bucket subresources that clients probe; they map to "not configured".
var bucketGetNotFound = map[string]*s3err.Error{
	"policy":      s3err.NoSuchBucketPolicy,
	"cors":        s3err.NoSuchCORSConfiguration,
	"lifecycle":   s3err.NoSuchLifecycleConfiguration,
	"tagging":     s3err.NoSuchTagSet,
	"website":     s3err.NoSuchWebsiteConfiguration,
	"encryption":  s3err.ServerSideEncryptionConfigurationNotFound,
	"object-lock": s3err.ObjectLockConfigurationNotFound,
	"replication": s3err.ReplicationConfigurationNotFound,
}

var bucketSubresources = []string{
	"acl", "policy", "cors", "lifecycle", "tagging", "website", "encryption", "object-lock",
	"replication", "notification", "logging", "accelerate", "requestPayment", "ownershipControls",
	"publicAccessBlock", "intelligent-tiering", "metrics", "inventory", "analytics", "versioning",
	"policyStatus", "metadataTable",
}

func (q *request) subresource() string {
	for _, s := range bucketSubresources {
		if has(q.r, s) {
			return s
		}
	}
	return ""
}

func (q *request) dispatchBucket() error {
	r := q.r
	sub := q.subresource()
	switch r.Method {
	case http.MethodGet:
		switch {
		case has(r, "location"):
			return q.getBucketLocation()
		case has(r, "uploads"):
			return q.listMultipartUploads()
		case has(r, "versions"):
			return q.listObjectVersions()
		case sub == "versioning":
			return q.getBucketVersioning()
		case sub == "acl":
			return q.getACL()
		case sub != "":
			if _, err := q.s.Layer.BucketInfo(q.ctx(), q.bucket); err != nil {
				return err
			}
			if e, ok := bucketGetNotFound[sub]; ok {
				return e
			}
			if sub == "notification" {
				return q.writeRaw(http.StatusOK, `<NotificationConfiguration xmlns="`+xmlns+`"></NotificationConfiguration>`)
			}
			return s3err.NotImplemented
		case r.URL.Query().Get("list-type") == "2":
			return q.listObjectsV2()
		default:
			return q.listObjectsV1()
		}
	case http.MethodHead:
		return q.headBucket()
	case http.MethodPut:
		if sub == "versioning" {
			return q.putBucketVersioning()
		}
		if sub != "" {
			return s3err.NotImplemented.WithMessage("PutBucket %s is not implemented yet.", sub)
		}
		return q.createBucket()
	case http.MethodDelete:
		switch sub {
		case "":
			return q.deleteBucket()
		case "policy", "cors", "lifecycle", "tagging", "website", "encryption", "replication":
			if _, err := q.s.Layer.BucketInfo(q.ctx(), q.bucket); err != nil {
				return err
			}
			q.w.WriteHeader(http.StatusNoContent)
			return nil
		}
		return s3err.NotImplemented
	case http.MethodPost:
		if has(r, "delete") {
			return q.deleteObjects()
		}
		return s3err.NotImplemented
	}
	return s3err.MethodNotAllowed
}

func (q *request) dispatchObject() error {
	r := q.r
	if err := validKey(q.key); err != nil {
		return err
	}
	switch r.Method {
	case http.MethodGet:
		switch {
		case has(r, "uploadId"):
			return q.listParts()
		case has(r, "acl"):
			return q.getACL()
		case has(r, "tagging"):
			return q.getObjectTagging()
		case has(r, "attributes"), has(r, "retention"), has(r, "legal-hold"), has(r, "torrent"):
			return s3err.NotImplemented
		}
		return q.getObject(false)
	case http.MethodHead:
		return q.getObject(true)
	case http.MethodPut:
		switch {
		case has(r, "uploadId") && has(r, "partNumber"):
			if r.Header.Get("X-Amz-Copy-Source") != "" {
				return q.uploadPartCopy()
			}
			return q.uploadPart()
		case has(r, "tagging"):
			return q.putObjectTagging()
		case has(r, "acl"), has(r, "retention"), has(r, "legal-hold"):
			return s3err.NotImplemented
		case r.Header.Get("X-Amz-Copy-Source") != "":
			return q.copyObject()
		}
		return q.putObject()
	case http.MethodPost:
		switch {
		case has(r, "uploads"):
			return q.createMultipartUpload()
		case has(r, "uploadId"):
			return q.completeMultipartUpload()
		}
		return s3err.NotImplemented
	case http.MethodDelete:
		switch {
		case has(r, "uploadId"):
			return q.abortMultipartUpload()
		case has(r, "tagging"):
			return q.deleteObjectTagging()
		}
		return q.deleteObject()
	}
	return s3err.MethodNotAllowed
}

// ---------------------------------------------------------------- output

func (q *request) writeXML(status int, v any) error {
	q.w.Header().Set("Content-Type", "application/xml")
	q.w.WriteHeader(status)
	if q.r.Method == http.MethodHead {
		return nil
	}
	_, _ = io.WriteString(q.w, xml.Header)
	return xml.NewEncoder(q.w).Encode(v)
}

func (q *request) writeRaw(status int, body string) error {
	q.w.Header().Set("Content-Type", "application/xml")
	q.w.WriteHeader(status)
	_, err := io.WriteString(q.w, xml.Header+body)
	return err
}

func mapError(err error) *s3err.Error {
	var e *s3err.Error
	switch {
	case errors.As(err, &e):
		return e
	case errors.Is(err, storage.ErrBucketNotFound):
		return s3err.NoSuchBucket
	case errors.Is(err, storage.ErrBucketExists):
		return s3err.BucketAlreadyOwnedByYou
	case errors.Is(err, storage.ErrBucketNotEmpty):
		return s3err.BucketNotEmpty
	case errors.Is(err, storage.ErrVersionNotFound):
		return s3err.NoSuchVersion
	case errors.Is(err, storage.ErrObjectNotFound):
		return s3err.NoSuchKey
	case errors.Is(err, storage.ErrUploadNotFound):
		return s3err.NoSuchUpload
	case errors.Is(err, storage.ErrInvalidPart):
		return s3err.InvalidPart
	case errors.Is(err, storage.ErrInvalidPartOrder):
		return s3err.InvalidPartOrder
	case errors.Is(err, storage.ErrPartTooSmall):
		return s3err.EntityTooSmall
	case errors.Is(err, storage.ErrPreconditionFailed):
		return s3err.PreconditionFailed
	}
	return nil
}

func (q *request) writeError(err error) {
	e := mapError(err)
	if e == nil {
		if errors.Is(err, context.Canceled) {
			q.s.Log.Debug("client went away", "requestId", q.id, "err", err)
		} else {
			q.s.Log.Error("internal error", "requestId", q.id, "method", q.r.Method, "path", q.r.URL.Path, "err", err)
		}
		e = s3err.InternalError
	}
	h := q.w.Header()
	h.Del("ETag")
	h.Del("Content-Length")
	h.Set("Content-Type", "application/xml")
	if e.Hint != "" {
		h.Set("X-Pinion-Hint", e.Hint)
	}
	q.w.WriteHeader(e.StatusCode)
	if q.r.Method == http.MethodHead || e.StatusCode == http.StatusNotModified {
		return
	}
	resource := q.r.URL.Path
	_, _ = io.WriteString(q.w, xml.Header)
	_ = xml.NewEncoder(q.w).Encode(errorResponse{
		Code: e.Code, Message: e.Message, BucketName: q.bucket, Key: q.key,
		Resource: resource, RequestID: q.id, HostID: q.id, Hint: e.Hint,
	})
}

func (q *request) emit(name string, oi storage.ObjectInfo) {
	if q.s.Events == nil {
		return
	}
	q.s.Events.Emit(q.ctx(), ext.Event{
		Name: name, Bucket: q.bucket, Key: oi.Key, Size: oi.Size, ETag: oi.ETag,
		Time: time.Now().UTC(), RequestID: q.id, AccessKey: q.auth.AccessKey,
	})
}
