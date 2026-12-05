// SPDX-License-Identifier: MIT OR Apache-2.0

package s3

import (
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/paps-jp/pinion/internal/iam"
	"github.com/paps-jp/pinion/internal/lifecycle"
	"github.com/paps-jp/pinion/internal/notify"
	"github.com/paps-jp/pinion/internal/s3err"
	"github.com/paps-jp/pinion/internal/storage"
)

// ---------------------------------------------------------------- lifecycle

func (q *request) getBucketLifecycle() error {
	cfg, err := q.s.Layer.GetBucketConfig(q.ctx(), q.bucket)
	if err != nil {
		return err
	}
	if len(cfg.Lifecycle) == 0 {
		return s3err.NoSuchLifecycleConfiguration
	}
	return q.writeRaw(http.StatusOK, string(cfg.Lifecycle))
}

func (q *request) putBucketLifecycle() error {
	raw, err := readLimited(q, 256<<10)
	if err != nil {
		return err
	}
	lc, err := lifecycle.Parse(raw)
	if err != nil {
		if lifecycle.IsNotImplemented(err) {
			return s3err.NotImplemented.WithMessage("%v", err)
		}
		if strings.HasPrefix(err.Error(), "malformed XML") {
			return s3err.MalformedXML.WithMessage("%v", err)
		}
		return s3err.InvalidArgument.WithMessage("%v", err)
	}
	for _, c := range lc.StorageClasses() {
		if !q.s.Layer.HasClass(c) {
			return s3err.InvalidStorageClass.WithMessage("No pool has the storage class %s of a Transition.", c)
		}
	}
	canon := lc.Marshal()
	if err := q.s.Layer.UpdateBucketConfig(q.ctx(), q.bucket, func(c *storage.BucketConfig) error {
		c.Lifecycle = canon
		return nil
	}); err != nil {
		return err
	}
	q.w.WriteHeader(http.StatusOK)
	return nil
}

func (q *request) deleteBucketLifecycle() error {
	if err := q.s.Layer.UpdateBucketConfig(q.ctx(), q.bucket, func(c *storage.BucketConfig) error {
		c.Lifecycle = nil
		return nil
	}); err != nil {
		return err
	}
	q.w.WriteHeader(http.StatusNoContent)
	return nil
}

func readLimited(q *request, max int64) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(q.auth.Body, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > max {
		return nil, s3err.InvalidRequest.WithMessage("The request body is too large.")
	}
	return raw, nil
}

// applyTrashDefault turns versioning and the trash preset on for a new
// bucket when the server runs with --trash-default.
func (q *request) applyTrashDefault() error {
	days := q.s.TrashDefaultDays
	if days <= 0 {
		return nil
	}
	lc := &lifecycle.Configuration{Rules: lifecycle.TrashRules(days)}
	return q.s.Layer.UpdateBucketConfig(q.ctx(), q.bucket, func(c *storage.BucketConfig) error {
		c.Versioning = storage.VersioningEnabled
		c.Lifecycle = lc.Marshal()
		return nil
	})
}

// ---------------------------------------------------------------- CORS

type corsConfiguration struct {
	XMLName xml.Name   `xml:"CORSConfiguration"`
	Xmlns   string     `xml:"xmlns,attr,omitempty"`
	Rules   []corsRule `xml:"CORSRule"`
}

type corsRule struct {
	ID             string   `xml:"ID,omitempty"`
	AllowedOrigins []string `xml:"AllowedOrigin"`
	AllowedMethods []string `xml:"AllowedMethod"`
	AllowedHeaders []string `xml:"AllowedHeader,omitempty"`
	ExposeHeaders  []string `xml:"ExposeHeader,omitempty"`
	MaxAgeSeconds  *int     `xml:"MaxAgeSeconds,omitempty"`
}

var corsMethods = map[string]bool{"GET": true, "PUT": true, "POST": true, "DELETE": true, "HEAD": true}

func parseCORS(raw []byte) (*corsConfiguration, error) {
	var c corsConfiguration
	if err := xml.Unmarshal(raw, &c); err != nil {
		return nil, s3err.MalformedXML
	}
	if len(c.Rules) == 0 || len(c.Rules) > 100 {
		return nil, s3err.MalformedXML.WithMessage("A CORS configuration must have between 1 and 100 rules.")
	}
	for _, r := range c.Rules {
		if len(r.AllowedOrigins) == 0 || len(r.AllowedMethods) == 0 {
			return nil, s3err.MalformedXML.WithMessage("Every CORSRule needs AllowedOrigin and AllowedMethod.")
		}
		for _, m := range r.AllowedMethods {
			if !corsMethods[m] {
				return nil, s3err.InvalidRequest.WithMessage("Found unsupported HTTP method in CORS config. Unsupported method is %s", m)
			}
		}
		for _, o := range r.AllowedOrigins {
			if strings.Count(o, "*") > 1 {
				return nil, s3err.InvalidRequest.WithMessage("AllowedOrigin %q can not have more than one wildcard.", o)
			}
		}
	}
	return &c, nil
}

func (q *request) getBucketCORS() error {
	cfg, err := q.s.Layer.GetBucketConfig(q.ctx(), q.bucket)
	if err != nil {
		return err
	}
	if len(cfg.CORS) == 0 {
		return s3err.NoSuchCORSConfiguration
	}
	return q.writeRaw(http.StatusOK, string(cfg.CORS))
}

func (q *request) putBucketCORS() error {
	raw, err := readLimited(q, 64<<10)
	if err != nil {
		return err
	}
	c, err := parseCORS(raw)
	if err != nil {
		return err
	}
	c.Xmlns = xmlns
	canon, _ := xml.Marshal(c)
	if err := q.s.Layer.UpdateBucketConfig(q.ctx(), q.bucket, func(bc *storage.BucketConfig) error {
		bc.CORS = canon
		return nil
	}); err != nil {
		return err
	}
	q.w.WriteHeader(http.StatusOK)
	return nil
}

func (q *request) deleteBucketCORS() error {
	if err := q.s.Layer.UpdateBucketConfig(q.ctx(), q.bucket, func(bc *storage.BucketConfig) error {
		bc.CORS = nil
		return nil
	}); err != nil {
		return err
	}
	q.w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) bucketCORS(q *request) *corsConfiguration {
	if q.bucket == "" {
		return nil
	}
	cfg, err := s.Layer.GetBucketConfig(q.ctx(), q.bucket)
	if err != nil || len(cfg.CORS) == 0 {
		return nil
	}
	c, err := parseCORS(cfg.CORS)
	if err != nil {
		return nil
	}
	return c
}

func matchFold(pattern, v string) bool {
	return iam.Wildcard(strings.ToLower(pattern), strings.ToLower(v))
}

// match returns the first rule allowing origin, method and headers.
func (c *corsConfiguration) match(origin, method string, headers []string) *corsRule {
	for i := range c.Rules {
		r := &c.Rules[i]
		okOrigin := false
		for _, o := range r.AllowedOrigins {
			if o == "*" || matchFold(o, origin) {
				okOrigin = true
				break
			}
		}
		okMethod := false
		for _, m := range r.AllowedMethods {
			if m == method {
				okMethod = true
				break
			}
		}
		if !okOrigin || !okMethod {
			continue
		}
		okHeaders := true
		for _, h := range headers {
			found := false
			for _, ah := range r.AllowedHeaders {
				if ah == "*" || matchFold(ah, h) {
					found = true
					break
				}
			}
			if !found {
				okHeaders = false
				break
			}
		}
		if okHeaders {
			return r
		}
	}
	return nil
}

func allowOriginValue(r *corsRule, origin string) string {
	for _, o := range r.AllowedOrigins {
		if o == "*" {
			return "*"
		}
	}
	return origin
}

var corsForbidden = &s3err.Error{Code: "AccessForbidden", StatusCode: http.StatusForbidden,
	Message: "CORSResponse: This CORS request is not allowed. This is usually because the evalution of Origin, request method / Access-Control-Request-Method or Access-Control-Request-Headers are not whitelisted by the resource's CORS spec.",
	Hint:    "Configure CORS on the bucket (PutBucketCors), or start the server with PINION_CORS_ALLOW_ALL=1 for development."}

// preflight answers OPTIONS requests from browsers.
func (s *Server) preflightBucket(q *request) {
	w, r := q.w, q.r
	origin := r.Header.Get("Origin")
	method := r.Header.Get("Access-Control-Request-Method")
	h := w.Header()
	if s.CORSAllowAll {
		h.Set("Access-Control-Allow-Origin", "*")
		h.Set("Access-Control-Allow-Methods", "GET, PUT, POST, DELETE, HEAD")
		if v := r.Header.Get("Access-Control-Request-Headers"); v != "" {
			h.Set("Access-Control-Allow-Headers", v)
		}
		h.Set("Access-Control-Max-Age", "3600")
		w.WriteHeader(http.StatusOK)
		return
	}
	if origin == "" || method == "" {
		q.writeError(s3err.InvalidRequest.WithMessage("Insufficient information. Origin request header needed."))
		return
	}
	c := s.bucketCORS(q)
	var hdrs []string
	for _, v := range strings.Split(r.Header.Get("Access-Control-Request-Headers"), ",") {
		if v = strings.TrimSpace(v); v != "" {
			hdrs = append(hdrs, v)
		}
	}
	var rule *corsRule
	if c != nil {
		rule = c.match(origin, method, hdrs)
	}
	if rule == nil {
		q.writeError(corsForbidden)
		return
	}
	h.Set("Access-Control-Allow-Origin", allowOriginValue(rule, origin))
	h.Set("Access-Control-Allow-Methods", strings.Join(rule.AllowedMethods, ", "))
	if len(hdrs) > 0 {
		h.Set("Access-Control-Allow-Headers", strings.Join(hdrs, ", "))
	}
	if len(rule.ExposeHeaders) > 0 {
		h.Set("Access-Control-Expose-Headers", strings.Join(rule.ExposeHeaders, ", "))
	}
	if rule.MaxAgeSeconds != nil {
		h.Set("Access-Control-Max-Age", strconv.Itoa(*rule.MaxAgeSeconds))
	}
	if allowOriginValue(rule, origin) != "*" {
		h.Set("Access-Control-Allow-Credentials", "true")
	}
	h.Add("Vary", "Origin, Access-Control-Request-Headers, Access-Control-Request-Method")
	w.WriteHeader(http.StatusOK)
}

// corsHeaders decorates an actual (non-preflight) cross-origin request.
func (s *Server) corsHeaders(q *request) {
	origin := q.r.Header.Get("Origin")
	if origin == "" {
		return
	}
	h := q.w.Header()
	if s.CORSAllowAll {
		h.Set("Access-Control-Allow-Origin", "*")
		h.Set("Access-Control-Expose-Headers", "ETag, x-amz-request-id, x-amz-version-id")
		return
	}
	c := s.bucketCORS(q)
	if c == nil {
		return
	}
	method := q.r.Method
	rule := c.match(origin, method, nil)
	if rule == nil {
		return
	}
	h.Set("Access-Control-Allow-Origin", allowOriginValue(rule, origin))
	h.Set("Access-Control-Allow-Methods", strings.Join(rule.AllowedMethods, ", "))
	if len(rule.ExposeHeaders) > 0 {
		h.Set("Access-Control-Expose-Headers", strings.Join(rule.ExposeHeaders, ", "))
	}
	if allowOriginValue(rule, origin) != "*" {
		h.Set("Access-Control-Allow-Credentials", "true")
	}
	h.Add("Vary", "Origin")
}

// ---------------------------------------------------------------- notifications

func (q *request) getBucketNotification() error {
	cfg, err := q.s.Layer.GetBucketConfig(q.ctx(), q.bucket)
	if err != nil {
		return err
	}
	if len(cfg.Notification) == 0 {
		return q.writeRaw(http.StatusOK, `<NotificationConfiguration xmlns="`+xmlns+`"></NotificationConfiguration>`)
	}
	return q.writeRaw(http.StatusOK, string(cfg.Notification))
}

func (q *request) putBucketNotification() error {
	raw, err := readLimited(q, 256<<10)
	if err != nil {
		return err
	}
	known := map[string]bool{}
	if q.s.NotifyTargets != nil {
		known = q.s.NotifyTargets()
	}
	c, err := notify.Parse(raw, known)
	if err != nil {
		var ae *notify.ARNError
		if errors.As(err, &ae) {
			return s3err.InvalidArgument.WithMessage("A specified destination ARN does not exist or is not well-formed: %s", ae.ARN).
				WithHint("Configure the target on the server (PINION_NOTIFY_WEBHOOK_ENABLE_<ID>=on, ..._ENDPOINT_<ID>) and use arn:pinion:sqs::<ID>:webhook.")
		}
		return s3err.MalformedXML.WithMessage("%v", err)
	}
	var canon []byte
	if len(c.Rules()) > 0 {
		c.Xmlns = xmlns
		canon, _ = xml.Marshal(c)
	}
	if err := q.s.Layer.UpdateBucketConfig(q.ctx(), q.bucket, func(bc *storage.BucketConfig) error {
		bc.Notification = canon
		return nil
	}); err != nil {
		return err
	}
	q.w.WriteHeader(http.StatusOK)
	return nil
}
