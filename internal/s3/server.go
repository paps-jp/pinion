// SPDX-License-Identifier: MIT OR Apache-2.0

// Package s3 implements the Amazon S3 compatible HTTP API.
package s3

import (
	"bytes"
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
	"github.com/paps-jp/pinion/internal/iam"
	"github.com/paps-jp/pinion/internal/kms"
	"github.com/paps-jp/pinion/internal/mcp"
	"github.com/paps-jp/pinion/internal/metrics"
	"github.com/paps-jp/pinion/internal/otel"
	"github.com/paps-jp/pinion/internal/plugin"
	"github.com/paps-jp/pinion/internal/replication"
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
	// IAM resolves identities and evaluates their policies. When nil, every
	// authenticated request is treated as root (single-key mode).
	IAM *iam.Store
	// Admin serves /pinion/admin/v1 (optional).
	Admin AdminHandler
	// CORSAllowAll answers every cross-origin request permissively
	// (PINION_CORS_ALLOW_ALL=1; development only). Otherwise per-bucket
	// CORS configurations apply, as in S3.
	CORSAllowAll bool
	// TrashDefaultDays enables versioning and the trash preset on every new
	// bucket (pinion server --trash-default 7d).
	TrashDefaultDays int

	// Metrics records S3 request metrics (optional).
	Metrics *metrics.S3
	// MetricsAuth is "public" (no auth), "bearer" (MetricsToken) or ""
	// (SigV4-signed requests by root or admin:Prometheus).
	MetricsAuth  string
	MetricsToken string
	// ExtraMetrics adds server-level gauges (usage, drives, ...).
	ExtraMetrics func(ctx context.Context, w *metrics.Writer)
	// NotifyTargets returns the configured notification target IDs.
	NotifyTargets func() map[string]bool
	// Hooks run before writes (webhook hooks, plugins).
	Hooks []ext.WriteHook
	// KMS seals the data keys of SSE-S3 and SSE-KMS objects (nil: only
	// SSE-C is available).
	KMS *kms.KMS
	// KMSPlugin is an external key manager (kms/v1 plugin,
	// PINION_KMS_PLUGIN); it takes precedence over KMS for new objects.
	KMSPlugin KMSPlugin
	// AllowInsecureSSEC accepts SSE-C keys over plain HTTP (tests only).
	AllowInsecureSSEC bool
	// Replication marks new versions for replication (optional).
	Replication Replicator
	// Telemetry exports traces and the audit log (optional).
	Telemetry *otel.Telemetry
	// OIDC verifies web identity tokens for STS (optional).
	OIDC WebIdentity
	// Dev marks a development server (health answers carry X-Pinion-Dev).
	Dev bool
	// Plugins provides transform/v1 plugins for GET (optional).
	Plugins *plugin.Manager
	// MCP serves the Model Context Protocol at /pinion/mcp (optional).
	MCP MCPHandler
	// Pairing serves the backup pairing endpoints under PairingPrefix
	// (optional). Their first steps are not signed: the receiving code
	// authenticates them.
	Pairing PairingHandler
	// ReplicaSeen is told the access key of every write a replicator makes
	// (optional).
	ReplicaSeen func(accessKey string)

	completed completedUploads
}

// PairingPrefix is the path of the backup pairing endpoints.
const PairingPrefix = "/pinion/pair/v1/backup/"

// PairingHandler serves the backup pairing endpoints. accessKey is "" for
// an unsigned request.
type PairingHandler interface {
	ServePairing(w http.ResponseWriter, r *http.Request, accessKey string, body io.Reader)
}

// AdminHandler serves the admin API for an authenticated identity.
type AdminHandler interface {
	ServeAdmin(w http.ResponseWriter, r *http.Request, id iam.Identity, body io.Reader, requestID string)
}

type request struct {
	s      *Server
	w      http.ResponseWriter
	r      *http.Request
	id     string
	bucket string
	key    string
	auth   *auth.Result
	ident  iam.Identity
	api    string // metrics label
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
	span := s.Telemetry.Start(r.Context(), "S3", otel.KindServer, r)
	if span != nil {
		r = r.WithContext(otel.ContextWithSpan(r.Context(), span))
	}
	var q *request
	defer func() {
		if span != nil {
			api, bucket, key, user := "", "", "", ""
			if q != nil {
				api, bucket, key = q.api, q.bucket, q.key
				if q.auth != nil {
					user = q.auth.AccessKey
				}
			}
			if api == "" {
				api = "unknown"
			}
			span.Name = "S3 " + api
			span.SetAttr("http.request.method", r.Method)
			span.SetAttr("url.path", r.URL.Path)
			span.SetAttr("http.response.status_code", w.status)
			span.SetAttr("s3.bucket", bucket)
			span.SetAttr("s3.key", key)
			span.SetAttr("pinion.request_id", id)
			if w.status >= 500 {
				span.SetError(http.StatusText(w.status))
			}
			span.End()
			sev := otel.SeverityInfo
			if w.status >= 500 {
				sev = otel.SeverityError
			} else if w.status >= 400 {
				sev = otel.SeverityWarn
			}
			s.Telemetry.Log(sev, "S3 "+api, span,
				"event.name", "pinion.s3.request", "s3.api", api, "s3.bucket", bucket, "s3.key", key,
				"http.request.method", r.Method, "http.response.status_code", w.status, "user.id", user,
				"client.address", r.RemoteAddr, "user_agent.original", r.UserAgent(), "pinion.request_id", id,
				"pinion.agent.session", r.Header.Get("X-Pinion-Agent-Session"),
				"duration_ms", float64(time.Since(start).Microseconds())/1000)
		}
		if q != nil && s.Metrics != nil {
			api := q.api
			if api == "" {
				api = "unknown"
			}
			var rx int64
			if q.auth != nil && q.auth.Body != nil {
				rx = q.auth.Body.BytesRead()
			}
			s.Metrics.Observe(api, w.status, time.Since(start), rx, w.bytes)
		}
		lvl := slog.LevelDebug
		if w.status >= 500 {
			lvl = slog.LevelWarn
		}
		s.Log.Log(r.Context(), lvl, "request", "method", r.Method, "path", r.URL.Path,
			"query", loggedQuery(r), "status", w.status, "bytes", w.bytes,
			"duration", time.Since(start).String(), "requestId", id, "remote", r.RemoteAddr)
	}()
	if s.serveHealth(w, r) {
		return
	}
	if metricsPaths[r.URL.Path] {
		s.serveMetrics(w, r, id)
		return
	}
	q = &request{s: s, w: w, r: r, id: id}
	q.bucket, q.key = s.route(r)
	if r.Method == http.MethodOptions {
		s.preflightBucket(q)
		return
	}
	s.corsHeaders(q)
	if isSTS(r, q.bucket) {
		s.serveSTS(q)
		return
	}
	if isPostObject(r, q.bucket, q.key) {
		s.servePostObject(q)
		return
	}
	if r.URL.Path == mcp.Path && s.MCP != nil {
		s.serveMCP(q)
		return
	}
	pairing := s.Pairing != nil && strings.HasPrefix(r.URL.Path, PairingPrefix)
	if pairing && r.Header.Get("Authorization") == "" && !r.URL.Query().Has("X-Amz-Signature") {
		q.bucket, q.key, q.api = "", "", "pairing"
		s.Pairing.ServePairing(w, r, "", r.Body)
		return
	}
	res, err := s.Auth.Verify(r)
	if err != nil {
		q.writeError(err)
		return
	}
	q.auth = res
	if q.ident, err = s.identity(res); err != nil {
		q.writeError(err)
		return
	}
	if pairing {
		q.bucket, q.key, q.api = "", "", "pairing"
		if res.Anonymous {
			q.writeError(s3err.AccessDenied)
			return
		}
		s.Pairing.ServePairing(w, r, res.AccessKey, res.Body)
		return
	}
	if s.ReplicaSeen != nil && !res.Anonymous && r.Header.Get(replication.HeaderReplica) != "" {
		s.ReplicaSeen(res.AccessKey)
	}
	if isAdminPath(r.URL.Path) {
		if s.Admin == nil || res.Anonymous {
			q.writeError(s3err.AccessDenied.WithHint("The admin API requires a signed request."))
			return
		}
		q.bucket, q.key, q.api = "", "", "admin"
		s.Admin.ServeAdmin(w, r, q.ident, res.Body, id)
		return
	}
	if err := q.dispatch(); err != nil {
		q.writeError(err)
	}
}

// loggedQuery returns the query string for the request log, without the
// search query of the admin search endpoint (it may hold text: words, which
// are never logged; such a request is refused, but it reached the log).
func loggedQuery(r *http.Request) string {
	if !strings.HasSuffix(r.URL.Path, "/search") || !isAdminPath(r.URL.Path) || !strings.Contains(r.URL.RawQuery, "q=") {
		return r.URL.RawQuery
	}
	v := r.URL.Query()
	if v.Has("q") {
		v.Set("q", "REDACTED")
	}
	return v.Encode()
}

var healthPaths = map[string]bool{
	"/minio/health/live": true, "/minio/health/ready": true, "/minio/health/cluster": true,
	"/minio/health/cluster/read": true, "/pinion/health/live": true, "/pinion/health/ready": true,
}

func (s *Server) serveHealth(w http.ResponseWriter, r *http.Request) bool {
	if !healthPaths[r.URL.Path] || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
		return false
	}
	if s.Dev {
		w.Header().Set("X-Pinion-Dev", "true")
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
	o, err := q.resolve()
	if err != nil {
		return err
	}
	q.api = strings.TrimPrefix(o.action, "s3:")
	if o.action == "" {
		q.api = "DeleteObjects"
	}
	if err := q.authorize(o.action, o.resource); err != nil {
		return err
	}
	return o.run()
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
	case errors.Is(err, storage.ErrChecksumMismatch):
		return s3err.BadDigest
	case errors.Is(err, kms.ErrNotConfigured):
		return errKMSNotConfigured
	case errors.Is(err, storage.ErrObjectLocked):
		return s3err.ObjectLocked.WithMessage("Access Denied because object protected by object lock: %s", strings.TrimPrefix(err.Error(), storage.ErrObjectLocked.Error()+": "))
	case errors.Is(err, storage.ErrReadQuorum), errors.Is(err, storage.ErrWriteQuorum):
		return s3err.ServiceUnavailable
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
	ip, _, _ := net.SplitHostPort(q.r.RemoteAddr)
	q.s.Events.Emit(q.ctx(), ext.Event{
		Name: name, Bucket: q.bucket, Key: oi.Key, Size: oi.Size, ETag: oi.ETag,
		Time: time.Now().UTC(), RequestID: q.id, AccessKey: q.auth.AccessKey,
		VersionID: oi.VersionID, SourceIP: ip,
	})
}

var metricsPaths = map[string]bool{
	"/pinion/metrics": true, "/minio/v2/metrics/cluster": true, "/minio/v2/metrics/node": true, "/minio/v2/metrics/bucket": true,
}

// RenderMetrics returns the Prometheus text of the S3 and server metrics.
func (s *Server) RenderMetrics(ctx context.Context) []byte {
	var b bytes.Buffer
	mw := metrics.NewWriter(&b)
	if s.Metrics != nil {
		s.Metrics.Write(mw)
	}
	if s.ExtraMetrics != nil {
		s.ExtraMetrics(ctx, mw)
	}
	return b.Bytes()
}

// serveMetrics serves the Prometheus endpoint.
func (s *Server) serveMetrics(w http.ResponseWriter, r *http.Request, id string) {
	q := &request{s: s, w: w, r: r, id: id}
	switch s.MetricsAuth {
	case "public":
	case "bearer":
		if s.MetricsToken == "" || r.Header.Get("Authorization") != "Bearer "+s.MetricsToken {
			q.writeError(s3err.AccessDenied.WithHint("Send `Authorization: Bearer <PINION_PROMETHEUS_TOKEN>`."))
			return
		}
	default:
		res, err := s.Auth.Verify(r)
		if err != nil {
			q.writeError(err)
			return
		}
		q.auth = res
		if res.Anonymous {
			q.writeError(s3err.AccessDenied.WithHint("Metrics need a signed request, PINION_PROMETHEUS_TOKEN (bearer) or PINION_PROMETHEUS_AUTH_TYPE=public."))
			return
		}
		ok := s.IAM == nil
		if s.IAM != nil {
			if ident, err := s.identity(res); err == nil {
				ok = ident.Root || s.IAM.Authorize(ident, iam.Request{Action: "admin:Prometheus", Resource: "arn:pinion:admin:::*"}) == iam.Allow
			}
		}
		if !ok {
			q.writeError(s3err.AccessDenied.WithHint("Attach a policy that allows admin:Prometheus."))
			return
		}
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	mw := metrics.NewWriter(w)
	if s.Metrics != nil {
		s.Metrics.Write(mw)
	}
	if s.ExtraMetrics != nil {
		s.ExtraMetrics(r.Context(), mw)
	}
}
