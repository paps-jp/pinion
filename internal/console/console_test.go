// SPDX-License-Identifier: MIT OR Apache-2.0

package console_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"testing"

	"github.com/paps-jp/pinion/internal/console"
	"github.com/paps-jp/pinion/internal/server"
)

const rootUser, rootPass = "console-root", "console-root-secret"

type browser struct {
	t    *testing.T
	base string
	c    *http.Client
}

func setup(t *testing.T) (*browser, *server.Instance) {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	inst, err := server.New(context.Background(), server.Config{
		Drives: []string{t.TempDir()}, RootUser: rootUser, RootPassword: rootPass, Region: "us-east-1", Log: log,
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(console.New(inst.Handler, inst.IAM, "us-east-1", log))
	t.Cleanup(ts.Close)
	return newBrowser(t, ts.URL), inst
}

func newBrowser(t *testing.T, base string) *browser {
	jar, _ := cookiejar.New(nil)
	return &browser{t: t, base: base, c: &http.Client{Jar: jar}}
}

// call sends a console API request and decodes the JSON answer.
func (b *browser) call(method, path string, in any, csrf bool) (int, map[string]any) {
	b.t.Helper()
	var body io.Reader
	if in != nil {
		switch v := in.(type) {
		case []byte:
			body = bytes.NewReader(v)
		default:
			raw, _ := json.Marshal(v)
			body = bytes.NewReader(raw)
		}
	}
	req, _ := http.NewRequest(method, b.base+"/api"+path, body)
	if csrf {
		req.Header.Set("X-Pinion-Console", "1")
	}
	resp, err := b.c.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	raw, _ := io.ReadAll(resp.Body)
	_ = json.Unmarshal(raw, &out)
	if out == nil {
		out = map[string]any{"raw": string(raw)}
	}
	return resp.StatusCode, out
}

func (b *browser) ok(method, path string, in any) map[string]any {
	b.t.Helper()
	st, out := b.call(method, path, in, true)
	if st >= 300 {
		b.t.Fatalf("%s %s: %d %v", method, path, st, out)
	}
	return out
}

func errCode(out map[string]any) string {
	e, _ := out["error"].(map[string]any)
	s, _ := e["code"].(string)
	return s
}

func TestStaticAndSecurityHeaders(t *testing.T) {
	b, _ := setup(t)
	for _, p := range []string{"/", "/app.js", "/style.css", "/buckets/deep/link"} {
		resp, err := http.Get(b.base + p)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || len(body) == 0 {
			t.Fatalf("%s: %d", p, resp.StatusCode)
		}
		if resp.Header.Get("Content-Security-Policy") == "" || resp.Header.Get("X-Frame-Options") != "DENY" {
			t.Fatalf("%s: missing security headers %v", p, resp.Header)
		}
	}
	resp, _ := http.Get(b.base + "/")
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), "Pinion Console") {
		t.Fatal("index.html not served")
	}
}

func TestLoginAndCSRF(t *testing.T) {
	b, _ := setup(t)
	if st, out := b.call("GET", "/buckets", nil, true); st != 401 || errCode(out) != "LoginRequired" {
		t.Fatalf("anonymous: %d %v", st, out)
	}
	if st, out := b.call("POST", "/login", map[string]string{"accessKey": rootUser, "secretKey": rootPass}, false); st != 403 || errCode(out) != "CSRF" {
		t.Fatalf("missing CSRF header: %d %v", st, out)
	}
	if st, out := b.call("POST", "/login", map[string]string{"accessKey": rootUser, "secretKey": "wrong-password"}, true); st != 401 || errCode(out) != "InvalidCredentials" {
		t.Fatalf("wrong password: %d %v", st, out)
	}
	out := b.ok("POST", "/login", map[string]string{"accessKey": rootUser, "secretKey": rootPass})
	if out["admin"] != true || out["user"] != rootUser {
		t.Fatalf("login: %v", out)
	}
	if out := b.ok("GET", "/session", nil); out["user"] != rootUser {
		t.Fatalf("session: %v", out)
	}
	info := b.ok("GET", "/info", nil)
	if srv, _ := info["server"].(map[string]any); srv["protectionLevel"] != float64(0) {
		t.Fatalf("info: %v", info)
	}
	b.ok("POST", "/logout", nil)
	if st, _ := b.call("GET", "/session", nil, true); st != 401 {
		t.Fatalf("after logout: %d", st)
	}
}

func TestBucketsObjectsAndTrash(t *testing.T) {
	b, _ := setup(t)
	b.ok("POST", "/login", map[string]string{"accessKey": rootUser, "secretKey": rootPass})

	b.ok("POST", "/buckets", map[string]string{"name": "backups", "template": "backup"})
	b.ok("POST", "/buckets", map[string]string{"name": "artifacts", "template": "ci"})
	b.ok("POST", "/buckets", map[string]string{"name": "site", "template": "static"})
	if st, out := b.call("POST", "/buckets", map[string]string{"name": "bad", "template": "nope"}, true); st != 400 {
		t.Fatalf("unknown template: %d %v", st, out)
	}
	if st, out := b.call("POST", "/buckets", map[string]string{"name": "backups"}, true); st != 409 {
		t.Fatalf("duplicate bucket: %d %v", st, out)
	}
	rows := map[string]map[string]any{}
	for _, r := range b.ok("GET", "/buckets", nil)["buckets"].([]any) {
		m := r.(map[string]any)
		rows[m["name"].(string)] = m
	}
	if r := rows["backups"]; r["versioning"] != "Enabled" || r["trashDays"] != float64(30) {
		t.Fatalf("backup template: %v", r)
	}
	if r := rows["site"]; r["public"] != true {
		t.Fatalf("static template: %v", r)
	}
	if r := rows["artifacts"]; r["trashDays"] != float64(0) || r["versioning"] != "" {
		t.Fatalf("ci template: %v", r)
	}

	// Upload two versions and a nested object.
	b.ok("PUT", "/buckets/backups/upload?key=db/dump.sql", []byte("version one"))
	b.ok("PUT", "/buckets/backups/upload?key=db/dump.sql", []byte("version two!"))
	b.ok("PUT", "/buckets/backups/upload?key=readme.txt", []byte("hello"))
	list := b.ok("GET", "/buckets/backups/objects?prefix=", nil)
	if p := list["prefixes"].([]any); len(p) != 1 || p[0] != "db/" {
		t.Fatalf("prefixes: %v", list)
	}
	if o := list["objects"].([]any); len(o) != 1 || o[0].(map[string]any)["key"] != "readme.txt" {
		t.Fatalf("objects: %v", list)
	}
	vs := b.ok("GET", "/buckets/backups/versions?prefix=db/dump.sql", nil)["versions"].([]any)
	if len(vs) != 2 {
		t.Fatalf("versions: %v", vs)
	}
	oldest := vs[1].(map[string]any)["versionId"].(string)

	// Download the latest and an old version.
	get := func(q string) (int, string, string) {
		resp, err := b.c.Get(b.base + "/api/buckets/backups/download?" + q)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body), resp.Header.Get("Content-Disposition")
	}
	if st, body, cd := get("key=db/dump.sql"); st != 200 || body != "version two!" || !strings.Contains(cd, "dump.sql") {
		t.Fatalf("download: %d %q %q", st, body, cd)
	}
	if _, body, _ := get("key=db/dump.sql&versionId=" + oldest); body != "version one" {
		t.Fatalf("download old version: %q", body)
	}

	// Preview: served inline with a type from the extension (not the
	// stored one), sandboxed, and with ranges for the text preview.
	b.ok("PUT", "/buckets/artifacts/upload?key=page.html", []byte("<script>alert(1)</script>"))
	b.ok("PUT", "/buckets/artifacts/upload?key=pic.png", []byte("\x89PNG..."))
	preview := func(path, rng string) *http.Response {
		req, _ := http.NewRequest("GET", b.base+"/api/buckets/"+path, nil)
		if rng != "" {
			req.Header.Set("Range", rng)
		}
		resp, err := b.c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		return resp
	}
	resp := preview("artifacts/download?inline=1&key=page.html", "")
	if body, _ := io.ReadAll(resp.Body); resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/plain; charset=utf-8" ||
		!strings.HasPrefix(resp.Header.Get("Content-Disposition"), "inline") || !strings.HasPrefix(resp.Header.Get("Content-Security-Policy"), "sandbox") ||
		string(body) != "<script>alert(1)</script>" {
		t.Fatalf("html preview: %d %v %q", resp.StatusCode, resp.Header, body)
	}
	if resp := preview("artifacts/download?inline=1&key=pic.png", ""); resp.Header.Get("Content-Type") != "image/png" {
		t.Fatalf("png preview: %v", resp.Header)
	}
	if resp := preview("backups/download?inline=1&key=db/dump.sql", "bytes=0-6"); resp.StatusCode != 206 {
		t.Fatalf("range preview: %d", resp.StatusCode)
	} else if body, _ := io.ReadAll(resp.Body); string(body) != "version" {
		t.Fatalf("range preview: %q", body)
	}
	if resp := preview("artifacts/download?inline=1&key=data.bin", ""); resp.StatusCode != 400 {
		t.Fatalf("unpreviewable: %d", resp.StatusCode)
	}
	for k, want := range map[string]string{"a/B.JPG": "image/jpeg", "x.pdf": "application/pdf", "notes.md": "text/plain; charset=utf-8", "x.exe": "", "Makefile": "text/plain; charset=utf-8"} {
		if got := console.PreviewType(k); got != want {
			t.Errorf("PreviewType(%q) = %q, want %q", k, got, want)
		}
	}

	// Listing pages: after= continues where the previous page stopped.
	for i := 0; i < 1005; i++ {
		b.ok("PUT", fmt.Sprintf("/buckets/artifacts/upload?key=k%05d", i), []byte("x"))
	}
	page := b.ok("GET", "/buckets/artifacts/objects?prefix=", nil)
	n := len(page["objects"].([]any))
	if page["truncated"] != true || n < 1000 || page["next"] == "" {
		t.Fatalf("first page: %d %v %v", n, page["truncated"], page["next"])
	}
	page = b.ok("GET", "/buckets/artifacts/objects?prefix=&after="+url.QueryEscape(page["next"].(string)), nil)
	if n2 := len(page["objects"].([]any)); n+n2 != 1007 || page["truncated"] != false {
		t.Fatalf("second page: %d + %d, truncated %v", n, n2, page["truncated"])
	}

	// limit= sets the page size; walking all pages sees every key once.
	var seen []string
	after := ""
	for pages := 0; ; pages++ {
		q := "/buckets/artifacts/objects?prefix=&limit=100"
		if after != "" {
			q += "&after=" + url.QueryEscape(after)
		}
		page := b.ok("GET", q, nil)
		objs := page["objects"].([]any)
		if len(objs) > 100 {
			t.Fatalf("page of %d", len(objs))
		}
		for _, o := range objs {
			seen = append(seen, o.(map[string]any)["key"].(string))
		}
		if page["truncated"] != true {
			if len(objs) == 0 || pages != 10 {
				t.Fatalf("last page %d with %d keys", pages, len(objs))
			}
			break
		}
		after = page["next"].(string)
	}
	if len(seen) != 1007 || !sort.StringsAreSorted(seen) {
		t.Fatalf("limit pages saw %d keys", len(seen))
	}
	// A page that ends exactly at the last key is not truncated.
	if page := b.ok("GET", "/buckets/artifacts/objects?prefix=&limit=7&after="+url.QueryEscape(seen[999]), nil); page["truncated"] != false || len(page["objects"].([]any)) != 7 {
		t.Fatalf("exact last page: %v", page)
	}
	if n := len(b.ok("GET", "/buckets/artifacts/objects?prefix=&limit=5000", nil)["objects"].([]any)); n != 1000 {
		t.Fatalf("limit not capped: %d", n)
	}
	for _, bad := range []string{"0", "-1", "x"} {
		if code, _ := b.call("GET", "/buckets/artifacts/objects?prefix=&limit="+bad, nil, false); code != 400 {
			t.Errorf("limit=%s: %d", bad, code)
		}
	}

	// Deleting with versioning on leaves a delete marker; the data stays.
	b.ok("DELETE", "/buckets/backups/objects?key=readme.txt", nil)
	if o := b.ok("GET", "/buckets/backups/objects?prefix=", nil)["objects"].([]any); len(o) != 0 {
		t.Fatalf("after delete: %v", o)
	}
	if vs := b.ok("GET", "/buckets/backups/versions?prefix=readme.txt", nil)["versions"].([]any); len(vs) != 2 {
		t.Fatalf("delete marker expected: %v", vs)
	}

	// Trash on a plain bucket, then off again.
	b.ok("POST", "/buckets/artifacts/trash", map[string]int{"days": 7})
	for _, r := range b.ok("GET", "/buckets", nil)["buckets"].([]any) {
		if m := r.(map[string]any); m["name"] == "artifacts" && (m["trashDays"] != float64(7) || m["versioning"] != "Enabled") {
			t.Fatalf("trash enable: %v", m)
		}
	}
	b.ok("POST", "/buckets/artifacts/trash", map[string]int{"days": 0})
	for _, r := range b.ok("GET", "/buckets", nil)["buckets"].([]any) {
		if m := r.(map[string]any); m["name"] == "artifacts" && m["trashDays"] != float64(0) {
			t.Fatalf("trash disable: %v", m)
		}
	}

	// Quota: set, read, refuse a bad size, remove.
	if q := b.ok("POST", "/buckets/artifacts/quota", map[string]string{"size": "2GiB"}); q["size"] != float64(2<<30) {
		t.Fatalf("set quota: %v", q)
	}
	if q := b.ok("GET", "/buckets/artifacts/quota", nil); q["size"] != float64(2<<30) || q["used"] == nil {
		t.Fatalf("get quota: %v", q)
	}
	if st, out := b.call("POST", "/buckets/artifacts/quota", map[string]string{"size": "lots"}, true); st != 400 || errCode(out) != "InvalidQuota" {
		t.Fatalf("bad quota: %d %v", st, out)
	}
	if q := b.ok("POST", "/buckets/artifacts/quota", map[string]string{"size": ""}); q["size"] != float64(0) {
		t.Fatalf("remove quota: %v", q)
	}

	// Non-empty bucket cannot be removed; an empty one can.
	if st, out := b.call("DELETE", "/buckets/backups", nil, true); st != 409 || errCode(out) != "BucketNotEmpty" {
		t.Fatalf("remove non-empty: %d %v", st, out)
	}
	b.ok("DELETE", "/buckets/site", nil)
}

func TestUsersAndPermissions(t *testing.T) {
	b, _ := setup(t)
	b.ok("POST", "/login", map[string]string{"accessKey": rootUser, "secretKey": rootPass})
	b.ok("POST", "/buckets", map[string]string{"name": "shared"})
	b.ok("PUT", "/buckets/shared/upload?key=a.txt", []byte("a"))

	created := b.ok("POST", "/users", map[string]any{"accessKey": "reader", "policies": []string{"readonly"}})
	secret, _ := created["secretKey"].(string)
	if len(secret) < 8 {
		t.Fatalf("created user: %v", created)
	}
	users := b.ok("GET", "/users", nil)["users"].([]any)
	if len(users) != 1 || users[0].(map[string]any)["secretKey"] != nil {
		t.Fatalf("users must not expose secrets: %v", users)
	}
	if pols := b.ok("GET", "/policies", nil)["policies"].([]any); len(pols) < 5 {
		t.Fatalf("policies: %v", pols)
	}

	// The reader signs in with its own key and keeps its own rights.
	r := newBrowser(t, b.base)
	out := r.ok("POST", "/login", map[string]string{"accessKey": "reader", "secretKey": secret})
	if out["admin"] != false {
		t.Fatalf("reader must not be admin: %v", out)
	}
	if o := r.ok("GET", "/buckets/shared/objects?prefix=", nil)["objects"].([]any); len(o) != 1 {
		t.Fatalf("reader list: %v", o)
	}
	if st, out := r.call("PUT", "/buckets/shared/upload?key=b.txt", []byte("b"), true); st != 403 || errCode(out) != "AccessDenied" {
		t.Fatalf("reader upload: %d %v", st, out)
	}
	if st, out := r.call("POST", "/buckets", map[string]string{"name": "mine"}, true); st != 403 {
		t.Fatalf("reader create bucket: %d %v", st, out)
	}
	if st, out := r.call("GET", "/users", nil, true); st != 403 || errCode(out) != "AccessDenied" {
		t.Fatalf("reader list users: %d %v", st, out)
	}

	// Disabling the user takes effect on its existing session.
	b.ok("PATCH", "/users/reader", map[string]string{"status": "disabled"})
	if st, _ := r.call("GET", "/buckets/shared/objects?prefix=", nil, true); st != 403 {
		t.Fatalf("disabled user still works: %d", st)
	}
	b.ok("DELETE", "/users/reader", nil)
	if users := b.ok("GET", "/users", nil)["users"].([]any); len(users) != 0 {
		t.Fatalf("after delete: %v", users)
	}
}

// The console forwards /api/admin/... to the admin API with the user's own
// key: groups, policies and service accounts work for an administrator, a
// user keeps only its own rights, and other admin resources are not reached.
func TestAdminForwarding(t *testing.T) {
	b, _ := setup(t)
	b.ok("POST", "/login", map[string]string{"accessKey": rootUser, "secretKey": rootPass})

	doc := []byte(`{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["s3:GetObject"],"Resource":["arn:aws:s3:::logs/*"]}]}`)
	if p := b.ok("PUT", "/admin/policies/logs-read", doc); p["name"] != "logs-read" {
		t.Fatalf("put policy: %v", p)
	}
	if st, out := b.call("PUT", "/admin/policies/broken", []byte(`{"Statement":`), true); st != 400 || errCode(out) == "" {
		t.Fatalf("invalid policy: %d %v", st, out)
	}
	created := b.ok("POST", "/admin/users", map[string]any{"accessKey": "dev", "policies": []string{"readonly"}})
	secret, _ := created["secretKey"].(string)
	b.ok("PATCH", "/admin/users/dev", map[string]any{"policies": []string{"readonly", "logs-read"}})
	if u := b.ok("GET", "/admin/users/dev", nil); fmt.Sprint(u["policies"]) != "[readonly logs-read]" {
		t.Fatalf("user policies: %v", u)
	}
	b.ok("POST", "/admin/groups", map[string]any{"name": "devs", "members": []string{"dev"}, "policies": []string{"logs-read"}})
	b.ok("PATCH", "/admin/groups/devs", map[string]any{"status": "disabled"})
	if g := b.ok("GET", "/admin/groups/devs", nil); g["status"] != "disabled" || fmt.Sprint(g["members"]) != "[dev]" {
		t.Fatalf("group: %v", g)
	}
	sa := b.ok("POST", "/admin/service-accounts", map[string]any{"parent": "dev", "name": "ci"})
	if sa["secretKey"] == nil || sa["parent"] != "dev" {
		t.Fatalf("service account: %v", sa)
	}
	if list := b.ok("GET", "/admin/service-accounts?parent=dev", nil)["serviceAccounts"].([]any); len(list) != 1 {
		t.Fatalf("service accounts: %v", list)
	}
	// The cluster page: a verify job, and the answers of a single node
	// with one pool.
	if j := b.ok("POST", "/admin/verify", nil); j["kind"] != "verify" {
		t.Fatalf("verify: %v", j)
	}
	if j := b.ok("GET", "/admin/heal", nil); j["kind"] != "verify" {
		t.Fatalf("heal status: %v", j)
	}
	if st, out := b.call("GET", "/admin/cluster", nil, true); st != 404 || errCode(out) != "NotClustered" {
		t.Fatalf("cluster on one node: %d %v", st, out)
	}
	if st, out := b.call("GET", "/admin/pools", nil, true); st != 404 || errCode(out) != "OnePool" {
		t.Fatalf("pools with one pool: %d %v", st, out)
	}
	// The topology page: this server, no peers, the checklist.
	if tp := b.ok("GET", "/admin/topology", nil); tp["self"] == nil || fmt.Sprint(tp["peers"]) != "[]" || len(tp["checks"].([]any)) != 7 {
		t.Fatalf("topology: %v", tp)
	}

	// Resources outside the list, and paths that climb, are not forwarded.
	for _, p := range []string{"/admin/chaos", "/admin/kms", "/admin/../users", "/admin/users/../chaos"} {
		if st, _ := b.call("GET", p, nil, true); st != 404 {
			t.Fatalf("GET %s: %d", p, st)
		}
	}
	if st, out := b.call("POST", "/admin/groups", map[string]any{"name": "x"}, false); st != 403 || errCode(out) != "CSRF" {
		t.Fatalf("missing CSRF header: %d %v", st, out)
	}

	// The user keeps its own rights: no groups, but its own service accounts.
	r := newBrowser(t, b.base)
	r.ok("POST", "/login", map[string]string{"accessKey": "dev", "secretKey": secret})
	if st, out := r.call("GET", "/admin/groups", nil, true); st != 403 || errCode(out) != "AccessDenied" {
		t.Fatalf("user lists groups: %d %v", st, out)
	}
	if st, out := r.call("GET", "/admin/topology", nil, true); st != 403 || errCode(out) != "AccessDenied" {
		t.Fatalf("user reads the topology: %d %v", st, out)
	}
	own := r.ok("POST", "/admin/service-accounts", map[string]any{"name": "laptop"})
	if own["parent"] != "dev" {
		t.Fatalf("own service account: %v", own)
	}
	if list := r.ok("GET", "/admin/service-accounts?parent=dev", nil)["serviceAccounts"].([]any); len(list) != 2 {
		t.Fatalf("own service accounts: %v", list)
	}
	r.ok("DELETE", "/admin/service-accounts/"+own["accessKey"].(string), nil)

	// A policy still attached is refused with a hint, then removed.
	if st, out := b.call("DELETE", "/admin/policies/logs-read", nil, true); st != 409 || errCode(out) != "PolicyInUse" {
		t.Fatalf("delete attached policy: %d %v", st, out)
	}
	b.ok("DELETE", "/admin/groups/devs", nil)
	b.ok("DELETE", "/admin/users/dev", nil)
	b.ok("DELETE", "/admin/policies/logs-read", nil)
}

// The bucket settings page: versioning, Object Lock, lifecycle rules (the
// trash rules stay), replication to a registered target and the policy.
func TestBucketSettings(t *testing.T) {
	b, inst := setup(t)
	b.ok("POST", "/login", map[string]string{"accessKey": rootUser, "secretKey": rootPass})
	b.ok("POST", "/buckets", map[string]string{"name": "src"})
	b.ok("POST", "/buckets", map[string]string{"name": "dr-site"})

	settings := func() map[string]any { return b.ok("GET", "/buckets/src/settings", nil) }
	if s := settings(); s["versioning"] != "" || s["lock"].(map[string]any)["enabled"] != false || len(s["lifecycle"].([]any)) != 0 || s["policy"] != "" {
		t.Fatalf("new bucket: %v", s)
	}
	b.ok("POST", "/buckets/src/versioning", map[string]string{"status": "Suspended"})
	if s := settings(); s["versioning"] != "Suspended" {
		t.Fatalf("suspended: %v", s)
	}
	if st, _ := b.call("POST", "/buckets/src/versioning", map[string]string{"status": "Off"}, true); st != 400 {
		t.Fatalf("bad versioning status: %d", st)
	}

	// The trash and a rule of the user's own live side by side.
	b.ok("POST", "/buckets/src/trash", map[string]int{"days": 7})
	b.ok("POST", "/buckets/src/lifecycle", map[string]any{"id": "logs", "prefix": "logs/", "expireDays": 30, "abortDays": 3})
	b.ok("POST", "/buckets/src/lifecycle", map[string]any{"id": "logs", "prefix": "logs/", "expireDays": 60})
	lc := settings()["lifecycle"].([]any)
	if len(lc) != 3 {
		t.Fatalf("lifecycle: %v", lc)
	}
	var own map[string]any
	for _, x := range lc {
		if r := x.(map[string]any); r["id"] == "logs" {
			own = r
		} else if r["trash"] != true {
			t.Fatalf("trash rule: %v", r)
		}
	}
	if own == nil || own["expireDays"] != float64(60) || own["abortDays"] != nil || own["prefix"] != "logs/" {
		t.Fatalf("own rule: %v", own)
	}
	for _, bad := range []map[string]any{{"id": "x"}, {"id": "pinion-trash", "expireDays": 1}, {"id": "x", "keepVersions": 2}} {
		if st, _ := b.call("POST", "/buckets/src/lifecycle", bad, true); st != 400 {
			t.Fatalf("bad rule %v: %d", bad, st)
		}
	}
	b.ok("DELETE", "/buckets/src/lifecycle?id=logs", nil)
	if lc := settings()["lifecycle"].([]any); len(lc) != 2 {
		t.Fatalf("after delete: %v", lc)
	}

	// Object Lock: enabling it turns versioning on; the default can go.
	b.ok("POST", "/buckets/src/lock", map[string]any{"mode": "governance", "days": 30})
	if s := settings(); s["versioning"] != "Enabled" || fmt.Sprint(s["lock"]) != "map[days:30 enabled:true mode:GOVERNANCE years:0]" {
		t.Fatalf("lock: %v", s)
	}
	b.ok("POST", "/buckets/src/lock", map[string]any{})
	if s := settings(); fmt.Sprint(s["lock"]) != "map[days:0 enabled:true mode: years:0]" {
		t.Fatalf("lock cleared: %v", s)
	}
	if st, _ := b.call("POST", "/buckets/src/lock", map[string]any{"mode": "GOVERNANCE"}, true); st != 400 {
		t.Fatalf("lock without days: %d", st)
	}

	// Replication to a target registered through the admin API.
	dst := httptest.NewServer(inst.Handler)
	t.Cleanup(dst.Close)
	if st, out := b.call("POST", "/buckets/src/replication", map[string]any{"target": "dr"}, true); st != 400 {
		t.Fatalf("unknown target: %d %v", st, out)
	}
	b.ok("POST", "/admin/replication/targets", map[string]any{"id": "dr", "endpoint": dst.URL, "bucket": "dr-site", "accessKey": rootUser, "secretKey": rootPass})
	b.ok("POST", "/buckets/src/replication", map[string]any{"target": "dr", "prefix": "docs/", "deleteMarkers": true})
	reps := settings()["replication"].([]any)
	if len(reps) != 1 || fmt.Sprint(reps[0]) != "map[deleteMarkers:true destBucket:dr-site id:to-dr prefix:docs/ status:Enabled target:dr]" {
		t.Fatalf("replication: %v", reps)
	}
	b.ok("DELETE", "/buckets/src/replication?rule=to-dr", nil)
	if reps := settings()["replication"].([]any); len(reps) != 0 {
		t.Fatalf("replication removed: %v", reps)
	}

	// The bucket policy.
	pol := []byte(`{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":"*","Action":["s3:GetObject"],"Resource":["arn:aws:s3:::src/*"]}]}`)
	b.ok("PUT", "/buckets/src/policy", pol)
	if s := settings(); !strings.Contains(s["policy"].(string), "s3:GetObject") {
		t.Fatalf("policy: %v", s)
	}
	if st, _ := b.call("PUT", "/buckets/src/policy", []byte(`{"Statement":`), true); st != 400 {
		t.Fatalf("broken policy: %d", st)
	}
	b.ok("DELETE", "/buckets/src/policy", nil)
	if s := settings(); s["policy"] != "" {
		t.Fatalf("policy removed: %v", s)
	}
}
