// SPDX-License-Identifier: MIT OR Apache-2.0

package s3_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/paps-jp/pinion/internal/auth"
	"github.com/paps-jp/pinion/internal/client"
	"github.com/paps-jp/pinion/internal/mcp"
)

func TestSearchPermissions(t *testing.T) {
	ts := startServer(t)
	ctx := context.Background()
	adm := rootAdmin(t, ts.URL)
	for _, b := range []string{"data", "secret"} {
		if err := adm.MakeBucket(ctx, b); err != nil {
			t.Fatal(err)
		}
		for i, k := range []string{"logs/a.log", "logs/b.log", "img/c.png"} {
			body := strings.Repeat("x", 100*(i+1))
			if _, err := adm.PutObject(ctx, b, k, strings.NewReader(body), int64(len(body)), client.PutOptions{
				ContentType: map[bool]string{true: "image/png", false: "text/plain"}[strings.HasSuffix(k, ".png")],
				Tags:        map[string]string{"project": b}, Metadata: map[string]string{"owner": "team-" + b}}); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Tags changed later are searchable too (the index follows metadata updates).
	if err := adm.PutTags(ctx, "data", "img/c.png", map[string]string{"project": "data", "reviewed": "yes"}); err != nil {
		t.Fatal(err)
	}
	res, err := adm.Search(ctx, "", "tag.reviewed=yes", 0, "")
	if err != nil || len(res.Objects) != 1 || res.Objects[0].Key != "img/c.png" || res.Objects[0].Meta["owner"] != "team-data" {
		t.Fatalf("root search: %+v %v", res, err)
	}
	res, _ = adm.Search(ctx, "", "key^logs/ size>=200", 0, "")
	if len(res.Objects) != 2 {
		t.Fatalf("both buckets: %+v", res)
	}
	// A user who may list only "data" never sees "secret".
	pol := `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["s3:ListBucket","s3:GetObject"],"Resource":["arn:aws:s3:::data","arn:aws:s3:::data/*"]}]}`
	if err := adm.Admin(ctx, http.MethodPut, "/policies/data-read", nil, []byte(pol), nil); err != nil {
		t.Fatal(err)
	}
	u := addUser(t, adm, "reader", "data-read")
	uc, _ := client.New(ts.URL, u.AccessKey, u.SecretKey, "")
	res, err = uc.Search(ctx, "", "type=text/plain", 0, "")
	if err != nil || len(res.Objects) != 2 {
		t.Fatalf("reader search: %+v %v", res, err)
	}
	for _, o := range res.Objects {
		if o.Bucket != "data" {
			t.Fatalf("reader saw %s", o.Bucket)
		}
	}
	if _, err := uc.Search(ctx, "secret", "", 0, ""); err == nil {
		t.Fatal("reader searched a bucket it may not list")
	}
	// Paging with a cursor.
	p1, _ := adm.Search(ctx, "data", "", 2, "")
	p2, _ := adm.Search(ctx, "data", "", 2, p1.Next)
	if !p1.Truncated || len(p1.Objects) != 2 || len(p2.Objects) != 1 || p2.Truncated {
		t.Fatalf("paging: %+v / %+v", p1, p2)
	}
	if _, err := adm.Search(ctx, "", "size~1", 0, ""); err == nil || !strings.Contains(err.Error(), "InvalidQuery") {
		t.Fatalf("bad query: %v", err)
	}
}

type mcpClient struct {
	t      *testing.T
	url    string
	bearer string
	n      int
}

func (m *mcpClient) call(method string, params any) (int, map[string]any) {
	m.t.Helper()
	m.n++
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": m.n, "method": method, "params": params})
	req, _ := http.NewRequest(http.MethodPost, m.url, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if m.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+m.bearer)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		m.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	if out == nil {
		out = map[string]any{"raw": string(raw)}
	}
	return resp.StatusCode, out
}

func toolText(t *testing.T, r map[string]any) (string, bool) {
	t.Helper()
	res, ok := r["result"].(map[string]any)
	if !ok {
		t.Fatalf("no result: %v", r)
	}
	return res["content"].([]any)[0].(map[string]any)["text"].(string), res["isError"].(bool)
}

func TestMCPOverHTTP(t *testing.T) {
	ts := startServer(t)
	ctx := context.Background()
	adm := rootAdmin(t, ts.URL)
	adm.MakeBucket(ctx, "notes")
	adm.PutObject(ctx, "notes", "todo.md", strings.NewReader("- ship M10"), 10, client.PutOptions{Tags: map[string]string{"kind": "todo"}})
	agent := addUser(t, adm, "agent", "readwrite")
	ac, _ := client.New(ts.URL, agent.AccessKey, agent.SecretKey, "")
	creds, err := ac.AssumeRole(ctx, time.Hour, nil, "mcp")
	if err != nil {
		t.Fatalf("assume role: %v", err)
	}
	token := mcp.EncodeBearer(creds.AccessKeyID, creds.SecretAccessKey, creds.SessionToken)

	m := &mcpClient{t: t, url: ts.URL + mcp.Path, bearer: token}
	if code, r := m.call("initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{},
		"clientInfo": map[string]any{"name": "test", "version": "1"}}); code != 200 || r["result"] == nil {
		t.Fatalf("initialize: %d %v", code, r)
	}
	_, r := m.call("tools/list", nil)
	names := ""
	for _, tl := range r["result"].(map[string]any)["tools"].([]any) {
		names += tl.(map[string]any)["name"].(string) + ","
	}
	if strings.Contains(names, "put_object_text") || !strings.Contains(names, "search_objects") {
		t.Fatalf("read-only tools: %s", names)
	}
	_, r = m.call("tools/call", map[string]any{"name": "search_objects", "arguments": map[string]any{"query": "tag.kind=todo"}})
	if s, isErr := toolText(t, r); isErr || !strings.Contains(s, "todo.md") {
		t.Fatalf("search over MCP: %s", s)
	}
	_, r = m.call("tools/call", map[string]any{"name": "get_object_text", "arguments": map[string]any{"bucket": "notes", "key": "todo.md"}})
	if s, _ := toolText(t, r); s != "- ship M10" {
		t.Fatalf("read over MCP: %q", s)
	}

	// With ?write=1, writes become approval requests.
	w := &mcpClient{t: t, url: ts.URL + mcp.Path + "?write=1", bearer: token}
	_, r = w.call("tools/call", map[string]any{"name": "put_object_text", "arguments": map[string]any{"bucket": "notes", "key": "done.md", "text": "ok"}})
	s, isErr := toolText(t, r)
	if isErr || !strings.HasPrefix(s, "Approval required") {
		t.Fatalf("write over MCP: %s", s)
	}
	id := r["result"].(map[string]any)["structuredContent"].(map[string]any)["id"].(string)
	if _, err := adm.Stat(ctx, "notes", "done.md"); err == nil {
		t.Fatal("written before approval")
	}
	if a, err := adm.DecideApproval(ctx, id, true); err != nil || a.Status != "done" {
		t.Fatalf("approve: %+v %v", a, err)
	}
	if _, err := adm.Stat(ctx, "notes", "done.md"); err != nil {
		t.Fatalf("approved write missing: %v", err)
	}
	// Approval requests of the session are visible to it, others' are not.
	if list, err := ac.Approvals(ctx, ""); err != nil || len(list) != 0 {
		t.Fatalf("agent's long-term key sees the session's requests: %v %v", list, err)
	}

	// Notifications get 202; GET, foreign origins and bad tokens are refused.
	body := []byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	req, _ := http.NewRequest(http.MethodPost, m.url, bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	if resp, _ := http.DefaultClient.Do(req); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("notification: %d", resp.StatusCode)
	}
	req, _ = http.NewRequest(http.MethodGet, m.url, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	if resp, _ := http.DefaultClient.Do(req); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET: %d", resp.StatusCode)
	}
	req, _ = http.NewRequest(http.MethodPost, m.url, bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Origin", "https://evil.example")
	if resp, _ := http.DefaultClient.Do(req); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("foreign origin: %d", resp.StatusCode)
	}
	for name, bad := range map[string]string{
		"garbage":     "pnmcp_nope",
		"long-term":   mcp.EncodeBearer(agent.AccessKey, agent.SecretKey, "x"),
		"wrong token": mcp.EncodeBearer(creds.AccessKeyID, creds.SecretAccessKey, creds.SessionToken[:20]),
		"wrong key":   mcp.EncodeBearer(creds.AccessKeyID, "not-the-secret", creds.SessionToken),
	} {
		b := &mcpClient{t: t, url: m.url, bearer: bad}
		if code, _ := b.call("tools/list", nil); code != http.StatusUnauthorized {
			t.Errorf("%s bearer: %d", name, code)
		}
	}
	if code, _ := (&mcpClient{t: t, url: m.url}).call("tools/list", nil); code != http.StatusUnauthorized {
		t.Fatalf("anonymous: %d", code)
	}
	// SigV4-signed MCP requests work too.
	req, _ = http.NewRequest(http.MethodPost, ts.URL+mcp.Path, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	auth.SignRequest(req, testAK, testSK, "us-east-1", time.Now(), auth.UnsignedPayload)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(raw), `"result":{}`) {
		t.Fatalf("SigV4 ping: %d %s", resp.StatusCode, raw)
	}
}
