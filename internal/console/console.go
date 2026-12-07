// SPDX-License-Identifier: MIT OR Apache-2.0

// Package console serves the Pinion web console. The browser talks to a small
// JSON API; every operation is forwarded in-process to the S3 and admin APIs
// as a request signed with the logged-in user's own key, so IAM policies,
// hooks, notifications and metrics apply exactly as for any other client.
package console

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/paps-jp/pinion/internal/auth"
	"github.com/paps-jp/pinion/internal/client"
	"github.com/paps-jp/pinion/internal/iam"
	"github.com/paps-jp/pinion/internal/lifecycle"
	"github.com/paps-jp/pinion/internal/oidc"
	"github.com/paps-jp/pinion/internal/search"
)

//go:embed ui
var uiFS embed.FS

const (
	cookieName = "pinion_console"
	sessionTTL = 12 * time.Hour
	apiHeader  = "X-Pinion-Console" // required on API calls (CSRF guard)
)

// Handler serves the console.
type Handler struct {
	S3     http.Handler // the S3/admin handler (in-process)
	IAM    *iam.Store
	Region string
	Log    *slog.Logger
	// OIDC enables single sign-on (optional).
	OIDC *oidc.Provider

	mu       sync.Mutex
	sessions map[string]*session
	failures map[string]int
	pending  map[string]*pendingLogin
}

type session struct {
	AccessKey, SecretKey string
	// SessionToken and Name are set for single sign-on sessions.
	SessionToken, Name string
	Admin              bool
	Expires            time.Time
}

func (s *session) user() string {
	if s.Name != "" {
		return s.Name
	}
	return s.AccessKey
}

// New creates a console handler.
func New(s3 http.Handler, store *iam.Store, region string, log *slog.Logger) *Handler {
	return &Handler{S3: s3, IAM: store, Region: region, Log: log, sessions: map[string]*session{}, failures: map[string]int{}, pending: map[string]*pendingLogin{}}
}

// ServeHTTP implements http.Handler.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if strings.HasPrefix(r.URL.Path, "/api/") {
		w.Header().Set("Cache-Control", "no-store")
		h.api(w, r)
		return
	}
	w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; frame-ancestors 'none'")
	w.Header().Set("X-Frame-Options", "DENY")
	// Embedded files have no modification time; make browsers re-fetch them
	// so an upgraded binary never runs with a stale UI.
	w.Header().Set("Cache-Control", "no-cache")
	sub, _ := fs.Sub(uiFS, "ui")
	if r.URL.Path == "/" || !strings.Contains(r.URL.Path[1:], ".") {
		r.URL.Path = "/"
	}
	http.FileServer(http.FS(sub)).ServeHTTP(w, r)
}

// ---------------------------------------------------------------- sessions

func newToken() string {
	b := make([]byte, 32)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func (h *Handler) current(r *http.Request) *session {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	s := h.sessions[c.Value]
	if s == nil || time.Now().After(s.Expires) {
		delete(h.sessions, c.Value)
		return nil
	}
	return s
}

type apiErr struct {
	Status  int    `json:"-"`
	Code    string `json:"code"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
}

func (e *apiErr) Error() string { return e.Message }

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, err error) {
	var e *apiErr
	var ce *client.APIError
	switch {
	case errors.As(err, &e):
	case errors.As(err, &ce):
		status := ce.Status
		if status == 0 {
			status = http.StatusBadRequest
		}
		e = &apiErr{Status: status, Code: ce.Code, Message: ce.Message, Hint: ce.Hint}
	default:
		e = &apiErr{Status: http.StatusInternalServerError, Code: "InternalError", Message: err.Error()}
	}
	writeJSON(w, e.Status, map[string]any{"error": e})
}

// ---------------------------------------------------------------- in-process S3

// transport sends client requests straight into the S3 handler.
type transport struct {
	h  http.Handler
	in *http.Request // the browser request (remote address, TLS)
}

func (t transport) RoundTrip(req *http.Request) (*http.Response, error) {
	req.RemoteAddr = t.in.RemoteAddr
	req.TLS = t.in.TLS
	rec := httptest.NewRecorder()
	t.h.ServeHTTP(rec, req)
	return rec.Result(), nil
}

func (h *Handler) client(s *session, r *http.Request) *client.Client {
	c, _ := client.New("http://pinion.console", s.AccessKey, s.SecretKey, h.Region)
	c.SessionToken = s.SessionToken
	c.HTTP = &http.Client{Transport: transport{h: h.S3, in: r}}
	return c
}

// proxy streams one signed S3 request through the handler (downloads and
// uploads), writing the response directly to w.
func (h *Handler) proxy(w http.ResponseWriter, r *http.Request, s *session, method, bucket, key string, q url.Values, body io.Reader, size int64, hdr http.Header) *httptest.ResponseRecorder {
	u := &url.URL{Scheme: "http", Host: "pinion.console", Path: "/" + bucket + "/" + key, RawQuery: q.Encode()}
	req, _ := http.NewRequestWithContext(r.Context(), method, u.String(), body)
	req.URL.Path = u.Path
	for k, v := range hdr {
		req.Header[k] = v
	}
	if body != nil {
		req.ContentLength = size
	}
	if s.SessionToken != "" {
		req.Header.Set("X-Amz-Security-Token", s.SessionToken)
	}
	auth.SignRequest(req, s.AccessKey, s.SecretKey, h.Region, time.Now(), auth.UnsignedPayload)
	req.RemoteAddr, req.TLS = r.RemoteAddr, r.TLS
	if w != nil {
		h.S3.ServeHTTP(w, req)
		return nil
	}
	rec := httptest.NewRecorder()
	h.S3.ServeHTTP(rec, req)
	return rec
}

func recErr(rec *httptest.ResponseRecorder) error {
	if rec.Code < 300 {
		return nil
	}
	var e struct {
		Code    string `xml:"Code"`
		Message string `xml:"Message"`
		Hint    string `xml:"Hint"`
	}
	xml.Unmarshal(rec.Body.Bytes(), &e)
	return &apiErr{Status: rec.Code, Code: e.Code, Message: e.Message, Hint: e.Hint}
}

// ---------------------------------------------------------------- API

func (h *Handler) api(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api")
	if r.Method != http.MethodGet && r.Header.Get(apiHeader) != "1" {
		fail(w, &apiErr{Status: http.StatusForbidden, Code: "CSRF", Message: "missing " + apiHeader + " header"})
		return
	}
	switch {
	case path == "/login" && r.Method == http.MethodPost:
		h.login(w, r)
		return
	case path == "/oidc" && r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{"enabled": h.OIDC != nil})
		return
	case path == "/oidc/login" && r.Method == http.MethodGet && h.OIDC != nil:
		h.oidcLogin(w, r)
		return
	case path == "/oidc/callback" && r.Method == http.MethodGet && h.OIDC != nil:
		h.oidcCallback(w, r)
		return
	case path == "/logout" && r.Method == http.MethodPost:
		if c, err := r.Cookie(cookieName); err == nil {
			h.mu.Lock()
			delete(h.sessions, c.Value)
			h.mu.Unlock()
		}
		http.SetCookie(w, &http.Cookie{Name: cookieName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteStrictMode})
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	s := h.current(r)
	if s == nil {
		fail(w, &apiErr{Status: http.StatusUnauthorized, Code: "LoginRequired", Message: "please sign in"})
		return
	}
	c := h.client(s, r)
	ctx := r.Context()
	parts := strings.Split(strings.Trim(path, "/"), "/")
	var err error
	switch {
	case path == "/session":
		writeJSON(w, http.StatusOK, map[string]any{"user": s.user(), "admin": s.Admin, "sso": s.SessionToken != ""})
	case path == "/info":
		err = h.info(ctx, w, c, s)
	case path == "/buckets" && r.Method == http.MethodGet:
		err = h.listBuckets(ctx, w, c)
	case path == "/buckets" && r.Method == http.MethodPost:
		err = h.createBucket(ctx, w, r, c)
	case len(parts) == 2 && parts[0] == "buckets" && r.Method == http.MethodDelete:
		err = c.RemoveBucket(ctx, parts[1])
		if err == nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		}
	case len(parts) == 3 && parts[0] == "buckets":
		err = h.bucketOp(ctx, w, r, c, s, parts[1], parts[2])
	case path == "/users" && r.Method == http.MethodGet:
		var out any
		if err = c.Admin(ctx, http.MethodGet, "/users", nil, nil, &out); err == nil {
			writeJSON(w, http.StatusOK, out)
		}
	case path == "/users" && r.Method == http.MethodPost:
		var in struct {
			AccessKey string   `json:"accessKey"`
			Policies  []string `json:"policies"`
		}
		if err = json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&in); err == nil {
			var out any
			if err = c.Admin(ctx, http.MethodPost, "/users", nil, map[string]any{"accessKey": in.AccessKey, "policies": in.Policies}, &out); err == nil {
				writeJSON(w, http.StatusCreated, out)
			}
		}
	case len(parts) == 2 && parts[0] == "users" && (r.Method == http.MethodPatch || r.Method == http.MethodDelete):
		var body any
		if r.Method == http.MethodPatch {
			var in map[string]any
			json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&in)
			body = in
		}
		if err = c.Admin(ctx, r.Method, "/users/"+url.PathEscape(parts[1]), nil, body, nil); err == nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		}
	case path == "/search" && r.Method == http.MethodGet:
		q := r.URL.Query()
		if client.MayHaveTextTerm(q.Get("q")) {
			err = &apiErr{Status: http.StatusBadRequest, Code: "TextSearchNeedsPost", Message: "text: searches are sent with POST"}
			break
		}
		var res client.SearchResult
		if res, err = c.Search(ctx, q.Get("bucket"), q.Get("q"), 200, q.Get("after")); err == nil {
			writeJSON(w, http.StatusOK, res)
		}
	case path == "/search" && r.Method == http.MethodPost:
		// The query is in the body: text: words stay out of URLs.
		var in struct {
			Q, Bucket, After, Sort string
			PerObject, PerGroup    int
		}
		if err = json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&in); err != nil {
			err = &apiErr{Status: http.StatusBadRequest, Code: "InvalidRequest", Message: "invalid JSON"}
			break
		}
		var res client.SearchResult
		so := client.SearchOptions{Sort: in.Sort, PerObject: in.PerObject, PerGroup: in.PerGroup}
		if res, err = c.SearchWith(ctx, in.Bucket, in.Q, 200, in.After, so); err == nil {
			writeJSON(w, http.StatusOK, res)
		}
	case path == "/search/capabilities" && r.Method == http.MethodGet:
		var out any
		if err = c.Admin(ctx, http.MethodGet, "/search/capabilities", nil, nil, &out); err == nil {
			writeJSON(w, http.StatusOK, out)
		}
	case len(parts) >= 2 && parts[0] == "text-index" && len(parts) <= 3:
		// Text search of a bucket (admin API /text-index/BUCKET[/skipped|/reindex]).
		p := "/text-index/" + url.PathEscape(parts[1])
		if len(parts) == 3 {
			p += "/" + url.PathEscape(parts[2])
		}
		if r.URL.RawQuery != "" {
			p += "?" + r.URL.RawQuery
		}
		var out any
		if err = c.Admin(ctx, r.Method, p, nil, nil, &out); err == nil {
			writeJSON(w, http.StatusOK, out)
		}
	case path == "/plugins" && r.Method == http.MethodGet:
		var out any
		if err = c.Admin(ctx, http.MethodGet, "/plugins", nil, nil, &out); err == nil {
			writeJSON(w, http.StatusOK, out)
		}
	case path == "/approvals" && r.Method == http.MethodGet:
		var list []client.Approval
		if list, err = c.Approvals(ctx, r.URL.Query().Get("status")); err == nil {
			writeJSON(w, http.StatusOK, map[string]any{"approvals": list})
		}
	case len(parts) == 3 && parts[0] == "approvals" && (parts[2] == "approve" || parts[2] == "reject") && r.Method == http.MethodPost:
		var a client.Approval
		if a, err = c.DecideApproval(ctx, parts[1], parts[2] == "approve"); err == nil {
			writeJSON(w, http.StatusOK, a)
		}
	case path == "/policies":
		var out any
		if err = c.Admin(ctx, http.MethodGet, "/policies", nil, nil, &out); err == nil {
			writeJSON(w, http.StatusOK, out)
		}
	case len(parts) >= 2 && parts[0] == "admin":
		err = h.admin(w, r, s)
	default:
		err = &apiErr{Status: http.StatusNotFound, Code: "NotFound", Message: "no such console endpoint"}
	}
	if err != nil {
		fail(w, err)
	}
}

// adminResources are the admin API resources the console forwards under
// /api/admin/ (users and permissions, data protection, the cluster).
var adminResources = map[string]bool{
	"info": true, "users": true, "groups": true, "policies": true, "service-accounts": true,
	"heal": true, "verify": true, "cluster": true, "pools": true, "replication": true, "config": true, "backup": true,
	"topology": true,
}

// adminBodyMax bounds a forwarded request body (a configuration backup
// being restored is the largest).
const adminBodyMax = 64 << 20

// admin forwards /api/admin/PATH to the admin API (/pinion/admin/v1/PATH),
// signed with the session's key: the admin API checks the user's own
// permissions, and its JSON answer (or download) goes back unchanged.
func (h *Handler) admin(w http.ResponseWriter, r *http.Request, s *session) error {
	rest := strings.TrimPrefix(r.URL.EscapedPath(), "/api/admin/")
	res, _, _ := strings.Cut(rest, "/")
	if !adminResources[res] || strings.Contains(rest, "..") {
		return &apiErr{Status: http.StatusNotFound, Code: "NotFound", Message: "no such console endpoint"}
	}
	var body io.Reader = http.NoBody
	var size int64
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		raw, err := io.ReadAll(io.LimitReader(r.Body, adminBodyMax+1))
		if err != nil {
			return err
		}
		if len(raw) > adminBodyMax {
			return &apiErr{Status: http.StatusRequestEntityTooLarge, Code: "EntityTooLarge", Message: "the request body is too large"}
		}
		body, size = bytes.NewReader(raw), int64(len(raw))
	}
	u := "http://pinion.console/pinion/admin/v1/" + rest
	if r.URL.RawQuery != "" {
		u += "?" + r.URL.RawQuery
	}
	req, err := http.NewRequestWithContext(r.Context(), r.Method, u, body)
	if err != nil {
		return &apiErr{Status: http.StatusBadRequest, Code: "InvalidRequest", Message: err.Error()}
	}
	req.ContentLength = size
	for _, k := range []string{"Content-Type", "X-Pinion-Passphrase"} {
		if v := r.Header.Get(k); v != "" {
			req.Header.Set(k, v)
		}
	}
	if s.SessionToken != "" {
		req.Header.Set("X-Amz-Security-Token", s.SessionToken)
	}
	auth.SignRequest(req, s.AccessKey, s.SecretKey, h.Region, time.Now(), auth.UnsignedPayload)
	req.RemoteAddr, req.TLS = r.RemoteAddr, r.TLS
	h.S3.ServeHTTP(w, req)
	return nil
}

func (h *Handler) login(w http.ResponseWriter, r *http.Request) {
	var in struct {
		AccessKey string `json:"accessKey"`
		SecretKey string `json:"secretKey"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<14)).Decode(&in); err != nil {
		fail(w, &apiErr{Status: http.StatusBadRequest, Code: "InvalidRequest", Message: "invalid JSON"})
		return
	}
	ip, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		ip = r.RemoteAddr
	}
	h.mu.Lock()
	n := h.failures[ip]
	h.mu.Unlock()
	if n > 0 {
		time.Sleep(time.Duration(min(n, 10)) * 200 * time.Millisecond) // slow down guessing
	}
	creds, ok := h.IAM.Lookup(in.AccessKey)
	if !ok || subtle.ConstantTimeCompare([]byte(creds.SecretKey), []byte(in.SecretKey)) != 1 {
		h.mu.Lock()
		if len(h.failures) > 10000 { // bound memory under a spray of addresses
			clear(h.failures)
		}
		h.failures[ip]++
		h.mu.Unlock()
		fail(w, &apiErr{Status: http.StatusUnauthorized, Code: "InvalidCredentials", Message: "the access key or secret key is wrong"})
		return
	}
	id, _ := h.IAM.Identity(in.AccessKey)
	admin := id.Root || h.IAM.Authorize(id, iam.Request{Action: "admin:ListUsers", Resource: "arn:pinion:admin:::*"}) == iam.Allow
	tok := newToken()
	h.mu.Lock()
	delete(h.failures, ip)
	now := time.Now()
	for k, old := range h.sessions { // prune expired sessions
		if now.After(old.Expires) {
			delete(h.sessions, k)
		}
	}
	h.sessions[tok] = &session{AccessKey: in.AccessKey, SecretKey: in.SecretKey, Admin: admin, Expires: time.Now().Add(sessionTTL)}
	h.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: tok, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode,
		Secure: r.TLS != nil, MaxAge: int(sessionTTL.Seconds())})
	writeJSON(w, http.StatusOK, map[string]any{"user": in.AccessKey, "admin": admin})
}

func (h *Handler) info(ctx context.Context, w http.ResponseWriter, c *client.Client, s *session) error {
	out := map[string]any{"user": s.user(), "admin": s.Admin}
	var info map[string]any
	if err := c.Admin(ctx, http.MethodGet, "/info", nil, nil, &info); err == nil {
		out["server"] = info
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

type bucketRow struct {
	Name       string `json:"name"`
	Created    string `json:"created"`
	Versioning string `json:"versioning"`
	TrashDays  int    `json:"trashDays"`
	Public     bool   `json:"public"`
}

func (h *Handler) listBuckets(ctx context.Context, w http.ResponseWriter, c *client.Client) error {
	bs, err := c.ListBuckets(ctx)
	if err != nil {
		return err
	}
	rows := []bucketRow{}
	for _, b := range bs {
		row := bucketRow{Name: b.Name, Created: b.CreationDate}
		row.Versioning, _ = c.Versioning(ctx, b.Name)
		if raw, err := c.GetLifecycle(ctx, b.Name); err == nil && raw != nil {
			if lc, err := lifecycle.Parse(raw); err == nil {
				row.TrashDays = lc.TrashDays()
			}
		}
		if body, found, err := c.BucketSubresource(ctx, b.Name, "policyStatus"); err == nil && found {
			row.Public = bytes.Contains(body, []byte("<IsPublic>true</IsPublic>"))
		}
		rows = append(rows, row)
	}
	writeJSON(w, http.StatusOK, map[string]any{"buckets": rows})
	return nil
}

// Templates offered by the setup wizard (docs/design-study.md §5.2).
var templates = map[string]string{
	"ci":       "CI artifacts: objects expire after 30 days, stale uploads are cleaned after 7 days",
	"backup":   "Backups: versioning, a 30-day trash and Object Lock (governance, 30 days) against ransomware",
	"static":   "Static website: anyone can read objects",
	"datalake": "Data lake: versioning with a 7-day trash",
	"plain":    "Plain bucket",
}

func (h *Handler) createBucket(ctx context.Context, w http.ResponseWriter, r *http.Request, c *client.Client) error {
	var in struct {
		Name     string `json:"name"`
		Template string `json:"template"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<14)).Decode(&in); err != nil {
		return &apiErr{Status: http.StatusBadRequest, Code: "InvalidRequest", Message: "invalid JSON"}
	}
	if in.Template == "" {
		in.Template = "plain"
	}
	if _, ok := templates[in.Template]; !ok {
		return &apiErr{Status: http.StatusBadRequest, Code: "InvalidRequest", Message: "unknown template " + in.Template}
	}
	if err := c.MakeBucket(ctx, in.Name); err != nil {
		return err
	}
	var rules []lifecycle.Rule
	empty := ""
	switch in.Template {
	case "ci":
		d, a := 30, 7
		rules = []lifecycle.Rule{{ID: "ci-expire", Status: "Enabled", Filter: &lifecycle.Filter{Prefix: &empty},
			Expiration: &lifecycle.Expiration{Days: &d}, AbortIncompleteMultipartUpload: &lifecycle.AbortIncompleteMultipartUpload{DaysAfterInitiation: a}}}
	case "backup", "datalake":
		days := 30
		if in.Template == "datalake" {
			days = 7
		}
		if err := c.SetVersioning(ctx, in.Name, "Enabled"); err != nil {
			return err
		}
		if in.Template == "backup" {
			// Versions cannot be deleted for 30 days (administrators with
			// s3:BypassGovernanceRetention can still remove them).
			if err := c.PutLockConfig(ctx, in.Name, client.LockConfig{Enabled: true, Mode: "GOVERNANCE", Days: 30}); err != nil {
				return err
			}
		}
		rules = lifecycle.TrashRules(days)
	case "static":
		pol := fmt.Sprintf(`{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":"*","Action":["s3:GetObject"],"Resource":["arn:aws:s3:::%s/*"]}]}`, in.Name)
		if err := c.PutBucketPolicy(ctx, in.Name, []byte(pol)); err != nil {
			return err
		}
	}
	if len(rules) > 0 {
		if err := c.PutLifecycle(ctx, in.Name, (&lifecycle.Configuration{Rules: rules}).Marshal()); err != nil {
			return err
		}
	}
	writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "name": in.Name, "template": in.Template, "description": templates[in.Template]})
	return nil
}

func (h *Handler) bucketOp(ctx context.Context, w http.ResponseWriter, r *http.Request, c *client.Client, s *session, bucket, op string) error {
	q := r.URL.Query()
	switch {
	case op == "objects" && r.Method == http.MethodGet:
		// One page at a time: the UI asks for the next one with after=next.
		// limit is the page size (default and maximum listPage): a large
		// folder below a MinIO takeover costs a read per entry, so the UI
		// asks for small pages.
		limit := listPage
		if v := q.Get("limit"); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 {
				return &apiErr{Status: http.StatusBadRequest, Code: "InvalidArgument", Message: "limit must be a positive number"}
			}
			limit = min(n, listPage)
		}
		var objs []client.Object
		var prefixes []string
		next, more := "", false
		err := c.ListFromN(ctx, bucket, q.Get("prefix"), "/", q.Get("after"), limit, func(p client.ListPage) error {
			objs = append(objs, p.Objects...)
			prefixes = append(prefixes, p.Prefixes...)
			for _, o := range p.Objects {
				next = max(next, o.Key)
			}
			for _, cp := range p.Prefixes {
				next = max(next, cp)
			}
			more = p.Truncated
			if len(objs)+len(prefixes) >= limit {
				return io.EOF
			}
			return nil
		})
		if err != nil && err != io.EOF {
			return err
		}
		if !more {
			next = ""
		}
		writeJSON(w, http.StatusOK, map[string]any{"objects": nonNil(objs), "prefixes": nonNil(prefixes), "truncated": more, "next": next})
	case op == "versions" && r.Method == http.MethodGet:
		var vs []client.Version
		err := c.ListVersions(ctx, bucket, q.Get("prefix"), func(v client.Version) error {
			if len(vs) >= 2000 {
				return io.EOF
			}
			vs = append(vs, v)
			return nil
		})
		if err != nil && err != io.EOF {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"versions": nonNil(vs)})
	case op == "objects" && r.Method == http.MethodDelete:
		qq := url.Values{}
		if v := q.Get("versionId"); v != "" {
			qq.Set("versionId", v)
		}
		if rec := h.proxy(nil, r, s, http.MethodDelete, bucket, q.Get("key"), qq, nil, 0, nil); recErr(rec) != nil {
			return recErr(rec)
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	case op == "upload" && r.Method == http.MethodPut:
		key := q.Get("key")
		if key == "" || r.ContentLength < 0 {
			return &apiErr{Status: http.StatusBadRequest, Code: "InvalidRequest", Message: "key and Content-Length are required"}
		}
		hdr := http.Header{}
		if ct := r.Header.Get("Content-Type"); ct != "" {
			hdr.Set("Content-Type", ct)
		}
		var body io.Reader = r.Body
		if r.ContentLength == 0 {
			body = http.NoBody
		}
		if rec := h.proxy(nil, r, s, http.MethodPut, bucket, key, nil, body, r.ContentLength, hdr); recErr(rec) != nil {
			return recErr(rec)
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "key": key})
	case op == "download" && r.Method == http.MethodGet:
		key := q.Get("key")
		qq := url.Values{}
		if v := q.Get("versionId"); v != "" {
			qq.Set("versionId", v)
		}
		name := key
		if i := strings.LastIndex(name, "/"); i >= 0 {
			name = name[i+1:]
		}
		if q.Get("inline") != "1" {
			w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename*=UTF-8''%s", url.PathEscape(name)))
			h.proxy(w, r, s, http.MethodGet, bucket, key, qq, nil, 0, nil)
			return nil
		}
		// Preview: shown in the console, so the type comes from a fixed
		// list by extension (never the stored type, which could be HTML),
		// and the response is sandboxed in case it is opened on its own.
		ct := PreviewType(key)
		if ct == "" {
			return &apiErr{Status: http.StatusBadRequest, Code: "NotPreviewable", Message: "this file type cannot be previewed"}
		}
		qq.Set("response-content-type", ct)
		qq.Set("response-content-disposition", fmt.Sprintf("inline; filename*=UTF-8''%s", url.PathEscape(name)))
		if ct != "application/pdf" { // the PDF viewer does not run in a sandbox
			w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'; img-src 'self' data:; media-src 'self'; style-src 'unsafe-inline'")
		}
		hdr := http.Header{}
		if rg := r.Header.Get("Range"); rg != "" {
			hdr.Set("Range", rg)
		}
		h.proxy(w, r, s, http.MethodGet, bucket, key, qq, nil, 0, hdr)
	case op == "quota" && (r.Method == http.MethodGet || r.Method == http.MethodPost):
		path := "/buckets/" + url.PathEscape(bucket) + "/quota"
		if r.Method == http.MethodPost {
			var in struct {
				Size string `json:"size"` // "500GiB"; "" removes the quota
			}
			json.NewDecoder(io.LimitReader(r.Body, 1<<12)).Decode(&in)
			if strings.TrimSpace(in.Size) == "" {
				if err := c.Admin(ctx, http.MethodDelete, path, nil, nil, nil); err != nil {
					return err
				}
			} else {
				n, err := search.ParseSize(strings.TrimSpace(in.Size))
				if err != nil || n < 1 {
					return &apiErr{Status: http.StatusBadRequest, Code: "InvalidQuota", Message: "give a size such as 500GiB or 2TB"}
				}
				if err := c.Admin(ctx, http.MethodPut, path, nil, map[string]int64{"size": int64(n)}, nil); err != nil {
					return err
				}
			}
		}
		var q map[string]any
		if err := c.Admin(ctx, http.MethodGet, path, nil, nil, &q); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, q)
	case op == "trash" && r.Method == http.MethodPost:
		var in struct {
			Days int `json:"days"`
		}
		json.NewDecoder(io.LimitReader(r.Body, 1<<12)).Decode(&in)
		var rules []lifecycle.Rule
		if raw, err := c.GetLifecycle(ctx, bucket); err == nil && raw != nil {
			if lc, err := lifecycle.Parse(raw); err == nil {
				for _, rr := range lc.Rules {
					if rr.ID != lifecycle.TrashRuleID && rr.ID != lifecycle.TrashMarkerRuleID {
						rules = append(rules, rr)
					}
				}
			}
		}
		if in.Days > 0 {
			if err := c.SetVersioning(ctx, bucket, "Enabled"); err != nil {
				return err
			}
			rules = append(rules, lifecycle.TrashRules(in.Days)...)
		}
		var err error
		if len(rules) == 0 {
			err = c.DeleteLifecycle(ctx, bucket)
		} else {
			err = c.PutLifecycle(ctx, bucket, (&lifecycle.Configuration{Rules: rules}).Marshal())
		}
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "trashDays": in.Days})
	default:
		if ok, err := h.bucketSettings(ctx, w, r, c, bucket, op); ok {
			return err
		}
		return &apiErr{Status: http.StatusNotFound, Code: "NotFound", Message: "no such bucket operation"}
	}
	return nil
}

// listPage is the number of entries the console lists per page.
const listPage = 1000

// previewTypes maps the extensions the console previews to the type they
// are served with.
var previewTypes = map[string]string{
	"jpg": "image/jpeg", "jpeg": "image/jpeg", "png": "image/png", "gif": "image/gif", "webp": "image/webp",
	"avif": "image/avif", "bmp": "image/bmp", "ico": "image/x-icon", "svg": "image/svg+xml",
	"mp4": "video/mp4", "m4v": "video/mp4", "webm": "video/webm", "ogv": "video/ogg", "mov": "video/mp4",
	"mp3": "audio/mpeg", "m4a": "audio/mp4", "aac": "audio/aac", "wav": "audio/wav", "ogg": "audio/ogg",
	"oga": "audio/ogg", "opus": "audio/ogg", "flac": "audio/flac",
	"pdf": "application/pdf",
}

// textExts are previewed as plain text.
var textExts = strings.Fields(`txt text log md markdown csv tsv json jsonl ndjson xml yaml yml toml ini conf cfg env
	html htm css js mjs ts tsx jsx go py rb rs java kt c h cc cpp hpp cs php sh bash zsh ps1 bat sql graphql proto
	tf hcl dockerfile makefile gitignore properties srt vtt`)

// PreviewType returns the type the console serves a key with for preview,
// or "" when its extension is not previewed.
func PreviewType(key string) string {
	name := strings.ToLower(key[strings.LastIndex(key, "/")+1:])
	ext := name
	if i := strings.LastIndex(name, "."); i >= 0 {
		ext = name[i+1:]
	}
	if ct, ok := previewTypes[ext]; ok {
		return ct
	}
	for _, e := range textExts {
		if e == ext {
			return "text/plain; charset=utf-8"
		}
	}
	return ""
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// Templates returns the bucket templates (for the UI and docs).
func Templates() map[string]string { return templates }
