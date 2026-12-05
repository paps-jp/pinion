// SPDX-License-Identifier: MIT OR Apache-2.0

package s3

import (
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/paps-jp/pinion/internal/checksum"
	"github.com/paps-jp/pinion/internal/s3err"
	"github.com/paps-jp/pinion/internal/storage"
)

// System metadata headers stored with the object and returned on GET/HEAD.
var sysMetaHeaders = []string{"Cache-Control", "Content-Disposition", "Content-Encoding", "Content-Language", "Expires"}

func putOptions(h http.Header) (storage.PutOptions, error) {
	opts := storage.PutOptions{ContentType: h.Get("Content-Type"), StorageClass: h.Get("X-Amz-Storage-Class")}
	size := 0
	for name, vals := range h {
		l := strings.ToLower(name)
		if !strings.HasPrefix(l, "x-amz-meta-") || len(vals) == 0 {
			continue
		}
		if opts.UserMeta == nil {
			opts.UserMeta = map[string]string{}
		}
		k := strings.TrimPrefix(l, "x-amz-meta-")
		v := strings.Join(vals, ",")
		opts.UserMeta[k] = v
		size += len(k) + len(v)
	}
	if size > storage.MaxUserMetaBytes {
		return opts, s3err.MetadataTooLarge
	}
	if v := h.Get("X-Amz-Tagging"); v != "" {
		tags, err := parseTaggingHeader(v)
		if err != nil {
			return opts, err
		}
		opts.Tags = tags
	}
	for _, name := range sysMetaHeaders {
		v := h.Get(name)
		if name == "Content-Encoding" {
			v = stripAWSChunked(v)
		}
		if v == "" {
			continue
		}
		if opts.SysMeta == nil {
			opts.SysMeta = map[string]string{}
		}
		opts.SysMeta[strings.ToLower(name)] = v
	}
	return opts, nil
}

// parseTaggingHeader parses x-amz-tagging ("k1=v1&k2=v2", URL-encoded).
func parseTaggingHeader(v string) (map[string]string, error) {
	q, err := url.ParseQuery(v)
	if err != nil {
		return nil, s3err.InvalidArgument.WithMessage("The x-amz-tagging header is not valid URL-encoded data.")
	}
	tags := map[string]string{}
	for k, vs := range q {
		if len(vs) != 1 {
			return nil, s3err.InvalidTag.WithMessage("Cannot provide multiple Tags with the same key %q.", k)
		}
		tags[k] = vs[0]
	}
	return tags, validateTags(tags)
}

func validateTags(tags map[string]string) error {
	if len(tags) > 10 {
		return s3err.InvalidTag.WithMessage("Object tags cannot be greater than 10.")
	}
	for k, v := range tags {
		if n := utf8.RuneCountInString(k); n < 1 || n > 128 {
			return s3err.InvalidTag.WithMessage("The TagKey you have provided is invalid.")
		}
		if utf8.RuneCountInString(v) > 256 {
			return s3err.InvalidTag.WithMessage("The TagValue you have provided is invalid.")
		}
	}
	return nil
}

// versionID returns the versionId query parameter.
func (q *request) versionID() string { return q.r.URL.Query().Get("versionId") }

// bucketVersioned reports whether the bucket has ever had versioning set.
func (q *request) bucketVersioned() bool {
	cfg, err := q.s.Layer.GetBucketConfig(q.ctx(), q.bucket)
	return err == nil && cfg.Versioning != ""
}

// setVersionHeader adds x-amz-version-id like S3: real version IDs always,
// "null" only in buckets that have versioning configured.
func (q *request) setVersionHeader(h http.Header, name, vid string) {
	if vid == "" || (vid == storage.NullVersionID && !q.bucketVersioned()) {
		return
	}
	h.Set(name, vid)
}

// deleteMarkerHeaders decorates a 404/405 caused by a delete marker.
func (q *request) deleteMarkerHeaders(err error) {
	var dm *storage.DeleteMarkerError
	if errors.As(err, &dm) {
		q.w.Header().Set("X-Amz-Delete-Marker", "true")
		q.setVersionHeader(q.w.Header(), "X-Amz-Version-Id", dm.VersionID)
	}
}

func (q *request) getObjectTagging() error {
	info, err := q.s.Layer.StatObject(q.ctx(), q.bucket, q.key, q.versionID())
	if err != nil {
		q.deleteMarkerHeaders(err)
		return err
	}
	q.setVersionHeader(q.w.Header(), "X-Amz-Version-Id", info.VersionID)
	res := tagging{Xmlns: xmlns, Tags: []tagXML{}}
	keys := make([]string, 0, len(info.Tags))
	for k := range info.Tags {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		res.Tags = append(res.Tags, tagXML{Key: k, Value: info.Tags[k]})
	}
	return q.writeXML(http.StatusOK, res)
}

func (q *request) putObjectTagging() error {
	var req tagging
	if err := readXMLBody(q.auth.Body, &req); err != nil {
		return err
	}
	tags := map[string]string{}
	for _, t := range req.Tags {
		if _, dup := tags[t.Key]; dup {
			return s3err.InvalidTag.WithMessage("Cannot provide multiple Tags with the same key %q.", t.Key)
		}
		tags[t.Key] = t.Value
	}
	if err := validateTags(tags); err != nil {
		return err
	}
	if len(tags) == 0 {
		tags = nil
	}
	if err := q.s.Layer.PutObjectTags(q.ctx(), q.bucket, q.key, q.versionID(), tags); err != nil {
		return err
	}
	q.w.WriteHeader(http.StatusOK)
	q.emit("s3:ObjectTagging:Put", storage.ObjectInfo{Key: q.key, VersionID: q.versionID()})
	return nil
}

func (q *request) deleteObjectTagging() error {
	if err := q.s.Layer.PutObjectTags(q.ctx(), q.bucket, q.key, q.versionID(), nil); err != nil {
		return err
	}
	q.w.WriteHeader(http.StatusNoContent)
	q.emit("s3:ObjectTagging:Delete", storage.ObjectInfo{Key: q.key, VersionID: q.versionID()})
	return nil
}

func stripAWSChunked(v string) string {
	var keep []string
	for _, p := range strings.Split(v, ",") {
		p = strings.TrimSpace(p)
		if p != "" && !strings.EqualFold(p, "aws-chunked") {
			keep = append(keep, p)
		}
	}
	return strings.Join(keep, ",")
}

func (q *request) bodyLength() (int64, error) {
	n := q.auth.ContentLength
	if n < 0 && !q.auth.Chunked {
		return 0, s3err.MissingContentLength
	}
	return n, nil
}

func setChecksumHeaders(h http.Header, sums map[string]string, typ string) {
	for a, v := range sums {
		h.Set(checksum.HeaderName(a), v)
	}
	if len(sums) > 0 && typ != "" {
		h.Set("X-Amz-Checksum-Type", typ)
	}
}

func (q *request) putObject() error {
	n, err := q.bodyLength()
	if err != nil {
		return err
	}
	if n > storage.MaxPutSize {
		return s3err.EntityTooLarge
	}
	opts, err := putOptions(q.r.Header)
	if err != nil {
		return err
	}
	opts.IfMatch = q.r.Header.Get("If-Match")
	opts.IfNoneMatch = q.r.Header.Get("If-None-Match")
	opts.Checksums = q.auth.Body.Checksums
	if err := q.lockOptions(&opts); err != nil {
		return err
	}
	if err := q.checkQuota(n); err != nil {
		return err
	}
	if err := q.runHooks("PutObject", q.key, n, opts); err != nil {
		return err
	}
	var body io.Reader = q.auth.Body
	sr, err := q.writeEncryption()
	if err != nil {
		return err
	}
	if sr != nil {
		e, dk, base, err := q.newEncryption(sr, q.bucket, q.key)
		if err != nil {
			return err
		}
		if body, err = newSealingReader(q.auth.Body, e, dk, base, 1); err != nil {
			return err
		}
		opts.Encryption = e
	}
	opts.ReplicationStatus = q.replicationStatus(q.key, opts.Tags)
	oi, err := q.s.Layer.PutObject(q.ctx(), q.bucket, q.key, body, opts)
	if err != nil {
		return err
	}
	h := q.w.Header()
	setSSEHeaders(h, oi.Encryption)
	setReplicationHeader(h, oi)
	h.Set("ETag", `"`+oi.ETag+`"`)
	setChecksumHeaders(h, oi.Checksums, oi.ChecksumType)
	q.setVersionHeader(h, "X-Amz-Version-Id", oi.VersionID)
	q.w.WriteHeader(http.StatusOK)
	q.emit("s3:ObjectCreated:Put", oi)
	return nil
}

func etagMatches(header, etag string) bool {
	for _, p := range strings.Split(header, ",") {
		p = strings.TrimSpace(p)
		if p == "*" {
			return true
		}
		p = strings.Trim(strings.TrimPrefix(p, "W/"), `"`)
		if p == etag {
			return true
		}
	}
	return false
}

// checkReadPreconditions evaluates If-Match, If-Unmodified-Since,
// If-None-Match and If-Modified-Since. It returns (true, nil) for 304.
func checkReadPreconditions(h http.Header, prefix string, info storage.ObjectInfo) (notModified bool, err error) {
	mod := info.ModTime.Truncate(time.Second)
	if v := h.Get(prefix + "If-Match"); v != "" {
		if !etagMatches(v, info.ETag) {
			return false, s3err.PreconditionFailed
		}
	} else if v := h.Get(prefix + "If-Unmodified-Since"); v != "" {
		if t, err := http.ParseTime(v); err == nil && mod.After(t) {
			return false, s3err.PreconditionFailed
		}
	}
	if v := h.Get(prefix + "If-None-Match"); v != "" {
		if etagMatches(v, info.ETag) {
			return true, nil
		}
	} else if v := h.Get(prefix + "If-Modified-Since"); v != "" {
		if t, err := http.ParseTime(v); err == nil && !mod.After(t) {
			return true, nil
		}
	}
	return false, nil
}

// parseRange parses a single "bytes=" range. ok is false when the header
// should be ignored (absent, malformed or multi-range), like Amazon S3.
func parseRange(h string, size int64) (start, length int64, ok bool, err error) {
	if h == "" {
		return 0, 0, false, nil
	}
	spec, found := strings.CutPrefix(strings.TrimSpace(h), "bytes=")
	if !found || strings.Contains(spec, ",") {
		return 0, 0, false, nil
	}
	a, b, found := strings.Cut(spec, "-")
	if !found {
		return 0, 0, false, nil
	}
	a, b = strings.TrimSpace(a), strings.TrimSpace(b)
	invalid := s3err.InvalidRange.WithMessage("The requested range %q is not satisfiable for an object of %d bytes.", h, size)
	if a == "" {
		n, err := strconv.ParseInt(b, 10, 64)
		if err != nil || n < 0 {
			return 0, 0, false, nil
		}
		if n == 0 || size == 0 {
			return 0, 0, false, invalid
		}
		if n > size {
			n = size
		}
		return size - n, n, true, nil
	}
	s, err := strconv.ParseInt(a, 10, 64)
	if err != nil || s < 0 {
		return 0, 0, false, nil
	}
	e := size - 1
	if b != "" {
		e, err = strconv.ParseInt(b, 10, 64)
		if err != nil || e < s {
			return 0, 0, false, nil
		}
		if e > size-1 {
			e = size - 1
		}
	}
	if s >= size {
		return 0, 0, false, invalid
	}
	return s, e - s + 1, true, nil
}

func setObjectHeaders(h http.Header, info storage.ObjectInfo) {
	h.Set("Last-Modified", info.ModTime.UTC().Format(http.TimeFormat))
	h.Set("ETag", `"`+info.ETag+`"`)
	ct := info.ContentType
	if ct == "" {
		ct = "binary/octet-stream"
	}
	h.Set("Content-Type", ct)
	for k, v := range info.SysMeta {
		h.Set(k, v)
	}
	for k, v := range info.UserMeta {
		// Lowercase like S3: SDKs keep the name after the prefix as sent,
		// and Go would canonicalize it to X-Amz-Meta-Foo.
		h["x-amz-meta-"+strings.ToLower(k)] = []string{v}
	}
	if len(info.Tags) > 0 {
		h.Set("X-Amz-Tagging-Count", strconv.Itoa(len(info.Tags)))
	}
	if info.StorageClass != "" && info.StorageClass != storage.StandardClass {
		h.Set("X-Amz-Storage-Class", info.StorageClass) // S3 leaves STANDARD out
	}
	setLockHeaders(h, info)
}

var responseOverrides = map[string]string{
	"response-content-type":        "Content-Type",
	"response-content-language":    "Content-Language",
	"response-expires":             "Expires",
	"response-cache-control":       "Cache-Control",
	"response-content-disposition": "Content-Disposition",
	"response-content-encoding":    "Content-Encoding",
}

func (q *request) getObject(head bool) error {
	vid := q.versionID()
	obj, err := q.s.Layer.OpenObject(q.ctx(), q.bucket, q.key, vid)
	if err != nil {
		q.deleteMarkerHeaders(err)
		var dm *storage.DeleteMarkerError
		if vid != "" && errors.As(err, &dm) {
			return s3err.MethodNotAllowed.WithMessage("The specified method is not allowed against this resource (the version is a delete marker).")
		}
		return err
	}
	defer obj.Close()
	info := obj.Info()
	h := q.w.Header()
	q.setVersionHeader(h, "X-Amz-Version-Id", info.VersionID)
	var dk [32]byte
	var base [12]byte
	if info.Encryption != nil {
		if dk, base, err = q.openEncryption(info.Encryption, q.bucket, q.key, prefixSSEC); err != nil {
			return err
		}
	}
	notModified, err := checkReadPreconditions(q.r.Header, "", info)
	if err != nil {
		return err
	}
	if notModified {
		h.Set("ETag", `"`+info.ETag+`"`)
		h.Set("Last-Modified", info.ModTime.UTC().Format(http.TimeFormat))
		q.w.WriteHeader(http.StatusNotModified)
		return nil
	}
	if name := transformName(q.r); name != "" {
		return q.transformObject(obj, info, name, dk, base, head)
	}
	start, length, partial := int64(0), info.Size, false
	if pn := q.r.URL.Query().Get("partNumber"); pn != "" {
		n, err := strconv.Atoi(pn)
		if err != nil || n < 1 || n > storage.MaxPartNumber {
			return s3err.InvalidArgument.WithMessage("Part number must be an integer between 1 and 10000, inclusive.")
		}
		if info.Multipart {
			if n > len(info.Parts) {
				return s3err.InvalidPartNumber
			}
			for _, p := range info.Parts[:n-1] {
				start += p.Size
			}
			length = info.Parts[n-1].Size
			h.Set("X-Amz-Mp-Parts-Count", strconv.Itoa(len(info.Parts)))
			partial = true
		} else if n != 1 {
			return s3err.InvalidPartNumber
		}
	} else {
		s, l, ok, err := parseRange(q.r.Header.Get("Range"), info.Size)
		if err != nil {
			h.Set("Content-Range", fmt.Sprintf("bytes */%d", info.Size))
			return err
		}
		if ok {
			start, length, partial = s, l, true
		}
	}
	setObjectHeaders(h, info)
	setSSEHeaders(h, info.Encryption)
	setReplicationHeader(h, info)
	for qp, hdr := range responseOverrides {
		if v := q.r.URL.Query().Get(qp); v != "" {
			h.Set(hdr, v)
		}
	}
	if !partial && strings.EqualFold(q.r.Header.Get("X-Amz-Checksum-Mode"), "ENABLED") {
		setChecksumHeaders(h, info.Checksums, info.ChecksumType)
	}
	h.Set("Content-Length", strconv.FormatInt(length, 10))
	status := http.StatusOK
	if partial {
		h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, start+length-1, info.Size))
		status = http.StatusPartialContent
	}
	if head {
		q.w.WriteHeader(status)
		return nil
	}
	var rd io.ReadCloser
	if info.Encryption != nil {
		rd = plainReader(obj, dk, base, start, length)
	} else if rd, err = obj.Reader(start, length); err != nil {
		return err
	}
	defer rd.Close()
	q.w.WriteHeader(status)
	if _, err := io.Copy(q.w, rd); err != nil {
		// Headers are already sent; the client sees a truncated body.
		q.s.Log.Warn("GetObject aborted", "requestId", q.id, "bucket", q.bucket, "key", q.key, "err", err)
	}
	return nil
}

func (q *request) deleteObject() error {
	bypass, err := q.bypassGovernance(q.key)
	if err != nil {
		return err
	}
	res, err := q.s.Layer.DeleteObject(q.ctx(), q.bucket, q.key, storage.DeleteOptions{VersionID: q.versionID(), BypassGovernance: bypass})
	if err != nil && !errors.Is(err, storage.ErrObjectNotFound) && !errors.Is(err, storage.ErrVersionNotFound) {
		return err
	}
	h := q.w.Header()
	if res.DeleteMarker {
		h.Set("X-Amz-Delete-Marker", "true")
	}
	q.setVersionHeader(h, "X-Amz-Version-Id", res.VersionID)
	q.w.WriteHeader(http.StatusNoContent)
	if err == nil {
		q.emit(deleteEventName(res, q.versionID()), storage.ObjectInfo{Key: q.key, VersionID: res.VersionID})
	}
	return nil
}

// deleteEventName is the event of a delete: a delete without a version ID
// that adds a delete marker is s3:ObjectRemoved:DeleteMarkerCreated, every
// other delete s3:ObjectRemoved:Delete.
func deleteEventName(res storage.DeleteResult, versionID string) string {
	if res.DeleteMarker && versionID == "" {
		return "s3:ObjectRemoved:DeleteMarkerCreated"
	}
	return "s3:ObjectRemoved:Delete"
}

// parseCopySource parses x-amz-copy-source ("/bucket/key" or "bucket/key",
// URL-encoded, optional ?versionId=).
func parseCopySource(v string) (bucket, key, versionID string, err error) {
	if i := strings.Index(v, "?"); i >= 0 {
		vals, _ := url.ParseQuery(v[i+1:])
		versionID = vals.Get("versionId")
		v = v[:i]
	}
	dec, err := url.PathUnescape(v)
	if err != nil {
		return "", "", "", s3err.InvalidArgument.WithMessage("Invalid copy source encoding.")
	}
	dec = strings.TrimPrefix(dec, "/")
	bucket, key, _ = strings.Cut(dec, "/")
	if bucket == "" || key == "" {
		return "", "", "", s3err.InvalidArgument.WithMessage("Copy Source must mention the source bucket and key: sourcebucket/sourcekey.")
	}
	return bucket, key, versionID, validKey(key)
}

// hashingReader computes a checksum of everything read through it.
type hashingReader struct {
	r    io.Reader
	algo string
	h    hash.Hash
}

func newHashingReader(r io.Reader, algo string) *hashingReader {
	return &hashingReader{r: r, algo: algo, h: checksum.New(algo)}
}

func (h *hashingReader) Read(p []byte) (int, error) {
	n, err := h.r.Read(p)
	h.h.Write(p[:n])
	return n, err
}

func (h *hashingReader) Checksums() map[string]string {
	return map[string]string{h.algo: checksum.Encode(h.h)}
}

// copyAlgorithm picks the checksum algorithm for a copy destination.
func copyAlgorithm(h http.Header, src storage.ObjectInfo) (string, error) {
	if a := h.Get("X-Amz-Checksum-Algorithm"); a != "" {
		if !checksum.Valid(a) {
			return "", s3err.InvalidRequest.WithMessage("Checksum algorithm %q is not supported.", a)
		}
		return strings.ToUpper(a), nil
	}
	if src.ChecksumType == checksum.TypeFullObject {
		for a := range src.Checksums {
			return a, nil
		}
	}
	return checksum.CRC64NVME, nil
}

func (q *request) copyObject() error {
	sb, sk, svid, err := parseCopySource(q.r.Header.Get("X-Amz-Copy-Source"))
	if err != nil {
		return err
	}
	directive := strings.ToUpper(q.r.Header.Get("X-Amz-Metadata-Directive"))
	if directive == "" {
		directive = "COPY"
	}
	if directive != "COPY" && directive != "REPLACE" {
		return s3err.InvalidArgument.WithMessage("Unknown metadata directive.")
	}
	if sb == q.bucket && sk == q.key && svid == "" && directive == "COPY" && q.r.Header.Get(hdrSSE) == "" && q.r.Header.Get(prefixSSEC+"Algorithm") == "" &&
		q.r.Header.Get("X-Amz-Storage-Class") == "" {
		return s3err.InvalidRequest.WithMessage("This copy request is illegal because it is trying to copy an object to itself without changing the object's metadata, storage class, website redirect location or encryption attributes.")
	}
	if err := q.authorizeCopySource(sb, sk, svid); err != nil {
		return err
	}
	src, err := q.s.Layer.OpenObject(q.ctx(), sb, sk, svid)
	if err != nil {
		var dm *storage.DeleteMarkerError
		if errors.As(err, &dm) && svid != "" {
			return s3err.InvalidRequest.WithMessage("The source of a copy request may not specifically refer to a delete marker by version id.")
		}
		return err
	}
	defer src.Close()
	info := src.Info()
	if nm, err := checkReadPreconditions(q.r.Header, "X-Amz-Copy-Source-", info); err != nil || nm {
		return s3err.PreconditionFailed
	}
	if svid != "" {
		q.w.Header().Set("X-Amz-Copy-Source-Version-Id", info.VersionID)
	}
	if info.Size > storage.MaxPutSize {
		return s3err.InvalidRequest.WithMessage("The specified copy source is larger than the maximum allowable size for a copy source: 5368709120.").
			WithHint("Use UploadPartCopy with x-amz-copy-source-range to copy objects larger than 5 GiB.")
	}
	var opts storage.PutOptions
	if directive == "REPLACE" {
		if opts, err = putOptions(q.r.Header); err != nil {
			return err
		}
	} else {
		opts = storage.PutOptions{ContentType: info.ContentType, UserMeta: info.UserMeta, SysMeta: info.SysMeta}
	}
	opts.StorageClass = q.r.Header.Get("X-Amz-Storage-Class") // the copy's class, whatever the directive
	switch td := strings.ToUpper(q.r.Header.Get("X-Amz-Tagging-Directive")); td {
	case "", "COPY": // tags are copied from the source by default
		opts.Tags = info.Tags
	case "REPLACE":
		tags, err := parseTaggingHeader(q.r.Header.Get("X-Amz-Tagging"))
		if err != nil {
			return err
		}
		opts.Tags = tags
	default:
		return s3err.InvalidArgument.WithMessage("Unknown tagging directive.")
	}
	algo, err := copyAlgorithm(q.r.Header, info)
	if err != nil {
		return err
	}
	rd, err := q.sourceReader(src, sb, sk, 0, info.Size)
	if err != nil {
		return err
	}
	defer rd.Close()
	hr := newHashingReader(rd, algo)
	opts.Checksums = hr.Checksums
	if err := q.checkQuota(info.Size); err != nil {
		return err
	}
	if err := q.runHooks("CopyObject", q.key, info.Size, opts); err != nil {
		return err
	}
	opts.IfMatch = q.r.Header.Get("If-Match")
	opts.IfNoneMatch = q.r.Header.Get("If-None-Match")
	if err := q.lockOptions(&opts); err != nil {
		return err
	}
	var body io.Reader = hr
	sr, err := q.writeEncryption()
	if err != nil {
		return err
	}
	if sr != nil {
		e, dk, base, err := q.newEncryption(sr, q.bucket, q.key)
		if err != nil {
			return err
		}
		if body, err = newSealingReader(hr, e, dk, base, 1); err != nil {
			return err
		}
		opts.Encryption = e
	}
	opts.ReplicationStatus = q.replicationStatus(q.key, opts.Tags)
	oi, err := q.s.Layer.PutObject(q.ctx(), q.bucket, q.key, body, opts)
	if err != nil {
		return err
	}
	setSSEHeaders(q.w.Header(), oi.Encryption)
	q.setVersionHeader(q.w.Header(), "X-Amz-Version-Id", oi.VersionID)
	q.emit("s3:ObjectCreated:Copy", oi)
	return q.writeXML(http.StatusOK, copyObjectResult{
		Xmlns: xmlns, LastModified: isoTime(oi.ModTime), ETag: `"` + oi.ETag + `"`, checksumXML: newChecksumXML(oi.Checksums),
	})
}

// sourceReader reads a plaintext range of a copy source, decrypting it
// with the x-amz-copy-source-server-side-encryption-customer-* headers or
// the KMS when it is encrypted.
func (q *request) sourceReader(src storage.Object, bucket, key string, off, length int64) (io.ReadCloser, error) {
	info := src.Info()
	if info.Encryption == nil {
		return src.Reader(off, length)
	}
	dk, base, err := q.openEncryption(info.Encryption, bucket, key, prefixCopySSEC)
	if err != nil {
		return nil, err
	}
	return plainReader(src, dk, base, off, length), nil
}
