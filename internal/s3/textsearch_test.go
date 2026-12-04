// SPDX-License-Identifier: MIT OR Apache-2.0

package s3_test

import (
	"archive/zip"
	"bytes"
	"compress/zlib"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/paps-jp/pinion/internal/client"
	"github.com/paps-jp/pinion/internal/server"
)

// docxFile is a minimal Word document with core properties and body XML.
func docxFile(t *testing.T, core, body string) []byte {
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for name, s := range map[string]string{
		"docProps/core.xml": `<cp:coreProperties xmlns:cp="c" xmlns:dc="d">` + core + `</cp:coreProperties>`,
		"word/document.xml": `<w:document xmlns:w="w"><w:body>` + body + `</w:body></w:document>`,
	} {
		f, _ := w.Create(name)
		f.Write([]byte(s))
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// buildSearchText builds the bundled text search plugin into a plugins
// directory laid out like a release (plugins/search-text/).
func buildSearchText(t *testing.T) string {
	t.Helper()
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not found")
	}
	if testing.Short() {
		t.Skip("builds the text search plugin")
	}
	bundled := filepath.Join(t.TempDir(), "plugins")
	dir := filepath.Join(bundled, "search-text")
	os.MkdirAll(dir, 0o755)
	src := filepath.Join("..", "..", "plugins", "search-text")
	exe := "pinion-search-text"
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	cmd := exec.Command(gobin, "build", "-o", filepath.Join(dir, exe), ".")
	cmd.Dir = src
	// One compile at a time: the build runs while other packages' tests
	// (Raft clusters among them) are timing-sensitive.
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOFLAGS=-p=1", "GOMAXPROCS=1")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build search-text: %v\n%s", err, b)
	}
	man, err := os.ReadFile(filepath.Join(src, "pinion-plugin.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "pinion-plugin.yaml"), man, 0o644)
	return bundled
}

type textHit struct {
	Bucket     string   `json:"bucket"`
	Key        string   `json:"key"`
	TextFields []string `json:"textFields"`
	Snippets   []struct {
		Field string `json:"field"`
		Parts []struct {
			Text string `json:"text"`
			Hit  bool   `json:"hit"`
		} `json:"parts"`
	} `json:"snippets"`
}

type textResult struct {
	Objects   []textHit `json:"objects"`
	Scanned   int       `json:"scanned"`
	Indexing  []string  `json:"indexing"`
	Sort      string    `json:"sort"`
	Truncated bool      `json:"truncated"`
	Next      string    `json:"next"`
}

// inOrder lists the keys of a result in its order.
func inOrder(r textResult) string {
	var ks []string
	for _, o := range r.Objects {
		ks = append(ks, o.Key)
	}
	return strings.Join(ks, ",")
}

func hitKeys(r textResult) string {
	var ks []string
	for _, o := range r.Objects {
		ks = append(ks, o.Key)
	}
	sort.Strings(ks)
	return strings.Join(ks, ",")
}

func TestTextSearch(t *testing.T) {
	bundled := buildSearchText(t)
	logs := &logSink{}
	inst, err := server.New(context.Background(), server.Config{
		Drives: testDrives(t), RootUser: testAK, RootPassword: testSK, Region: "us-east-1",
		Log:               slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		BundledPluginsDir: bundled, NotifyBackoff: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	inst.Start(ctx)
	defer inst.Close()
	ts := httptest.NewServer(inst.Handler)
	defer ts.Close()
	c := awsClient(t, ts.URL)
	adm := rootAdmin(t, ts.URL)
	put := func(bucket, key, ct, body string) {
		t.Helper()
		in := &s3.PutObjectInput{Bucket: aws.String(bucket), Key: aws.String(key), Body: strings.NewReader(body)}
		if ct != "" {
			in.ContentType = aws.String(ct)
		}
		if _, err := c.PutObject(ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	for _, b := range []string{"docs", "plain"} {
		if _, err := c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String(b)}); err != nil {
			t.Fatal(err)
		}
	}
	// Written before text search is enabled: indexed by the backfill.
	put("docs", "public/a.txt", "text/plain", "今月の請求書です。invoice total 2026年")
	put("docs", "secret/b.txt", "text/plain", "社外秘の請求書")
	put("docs", "public/c.html", "text/html", "<html><head><title>見積書</title></head><body><p>請求書は別に送ります</p></body></html>")
	put("docs", "public/d.png", "image/png", "\x89PNG\r\n\x1a\n\x00\x00")
	put("docs", "public/name with space.md", "", "# 議事録\n\n検索の話")
	put("plain", "x.txt", "text/plain", "請求書")
	// An Office document, read by the plugin's extraction worker.
	put("docs", "office/report.docx", "application/vnd.openxmlformats-officedocument.wordprocessingml.document", string(docxFile(t,
		"<dc:title>売上報告書</dc:title>", "<w:p><w:r><w:t>四半期の数字をまとめました</w:t></w:r></w:p>")))
	put("docs", "office/spec.pdf", "application/pdf", "%PDF-1.4\n1 0 obj << /Type /Catalog /Pages 2 0 R >> endobj\n"+
		"2 0 obj << /Type /Pages /Kids [3 0 R] /Count 1 >> endobj\n"+
		"3 0 obj << /Type /Page /Parent 2 0 R /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >> endobj\n"+
		"4 0 obj << /Length 44 >>\nstream\nBT /F1 12 Tf (Specification draft) Tj ET\nendstream endobj\n"+
		"5 0 obj << /Type /Font /Subtype /Type1 /BaseFont /Helvetica >> endobj\ntrailer << /Root 1 0 R >>\n%%EOF\n")

	// Enabling: an estimate first, then the change.
	var en struct {
		Enabled  bool `json:"enabled"`
		DryRun   bool `json:"dryRun"`
		Estimate struct {
			Objects int64 `json:"objects"`
		} `json:"estimate"`
	}
	if err := adm.Admin(ctx, http.MethodPut, "/text-index/docs?dryRun=true", nil, nil, &en); err != nil {
		t.Fatal(err)
	}
	if en.Enabled || !en.DryRun || en.Estimate.Objects != 7 {
		t.Fatalf("dry run: %+v", en)
	}
	if err := adm.Admin(ctx, http.MethodPut, "/text-index/docs", nil, nil, &en); err != nil {
		t.Fatal(err)
	}
	type status struct {
		Bucket       string           `json:"bucket"`
		Enabled      bool             `json:"enabled"`
		Objects      int64            `json:"objects"`
		Skipped      int64            `json:"skipped"`
		SkipReasons  map[string]int64 `json:"skipReasons"`
		BackfillDone bool             `json:"backfillDone"`
		Progress     float64          `json:"progress"`
	}
	waitStatus := func(ok func(status) bool) status {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for {
			var out struct {
				Buckets []status `json:"buckets"`
			}
			if err := adm.Admin(ctx, http.MethodGet, "/text-index/docs", nil, nil, &out); err != nil {
				t.Fatal(err)
			}
			if len(out.Buckets) == 1 && ok(out.Buckets[0]) {
				return out.Buckets[0]
			}
			if time.Now().After(deadline) {
				t.Fatalf("text index status: %+v\n%s", out.Buckets, logs.String())
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	st := waitStatus(func(s status) bool { return s.BackfillDone && s.Objects == 6 })
	if st.SkipReasons["unsupported-format"] != 1 || st.Progress != 1 {
		t.Fatalf("skipped: %+v", st)
	}
	var sk struct {
		Objects []struct{ Key, Reason string } `json:"objects"`
	}
	if err := adm.Admin(ctx, http.MethodGet, "/text-index/docs/skipped", nil, nil, &sk); err != nil || len(sk.Objects) != 1 || sk.Objects[0].Key != "public/d.png" || sk.Objects[0].Reason != "unsupported-format" {
		t.Fatalf("skipped list: %+v %v", sk, err)
	}
	// Rebuilding: a prefix is sent again; the whole index is dropped and
	// rebuilt by the backfill.
	if err := adm.Admin(ctx, http.MethodPost, "/text-index/docs/reindex?prefix=public%2F", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := adm.Admin(ctx, http.MethodPost, "/text-index/docs/reindex", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	waitStatus(func(s status) bool { return s.BackfillDone && s.Objects == 6 && s.Skipped == 1 })
	if err := adm.Admin(ctx, http.MethodPost, "/text-index/plain/reindex", nil, nil, nil); err == nil || !strings.Contains(err.Error(), "TextSearchNotEnabled") {
		t.Fatalf("reindex of a bucket without text search: %v", err)
	}

	search := func(cl *client.Client, body map[string]any) (textResult, error) {
		var out textResult
		err := cl.Admin(ctx, http.MethodPost, "/search", nil, body, &out)
		return out, err
	}
	res, err := search(adm, map[string]any{"q": "text:請求書", "bucket": "docs"})
	if err != nil {
		t.Fatal(err)
	}
	if got := hitKeys(res); got != "public/a.txt,public/c.html,secret/b.txt" {
		t.Fatalf("text:請求書: %s", got)
	}
	// Relevance by default (all in the body, no word boundary: newest
	// first), with snippets; key order on request; pages by cursor.
	if res.Sort != "relevance" || inOrder(res) != "public/c.html,secret/b.txt,public/a.txt" {
		t.Fatalf("relevance: %s %s", res.Sort, inOrder(res))
	}
	if sn := res.Objects[2].Snippets; len(sn) != 1 || sn[0].Field != "body" || len(sn[0].Parts) < 2 || sn[0].Parts[1].Text != "請求書" || !sn[0].Parts[1].Hit {
		t.Fatalf("snippet: %+v", sn)
	}
	byKey, _ := search(adm, map[string]any{"q": "text:請求書", "bucket": "docs", "sort": "key"})
	if byKey.Sort != "key" || inOrder(byKey) != "public/a.txt,public/c.html,secret/b.txt" {
		t.Fatalf("key order: %s %s", byKey.Sort, inOrder(byKey))
	}
	p1, _ := search(adm, map[string]any{"q": "text:請求書", "bucket": "docs", "limit": 2})
	p2, _ := search(adm, map[string]any{"q": "text:請求書", "bucket": "docs", "limit": 2, "after": p1.Next})
	if !p1.Truncated || inOrder(p1)+","+inOrder(p2) != "public/c.html,secret/b.txt,public/a.txt" || p2.Truncated {
		t.Fatalf("pages: %s | %s (%v %v)", inOrder(p1), inOrder(p2), p1.Truncated, p2.Truncated)
	}
	if _, err := search(adm, map[string]any{"q": "text:請求書", "sort": "size"}); err == nil {
		t.Fatal("an unknown sort was accepted")
	}
	res, err = search(adm, map[string]any{"q": `text:売上報告`, "bucket": "docs"})
	if err != nil {
		t.Fatalf("docx search: %v", err)
	}
	if inOrder(res) != "office/report.docx" || strings.Join(res.Objects[0].TextFields, ",") != "title" {
		t.Fatalf("docx: %+v", res)
	}
	res, _ = search(adm, map[string]any{"q": `text:"specification draft"`, "bucket": "docs"})
	if inOrder(res) != "office/spec.pdf" {
		t.Fatalf("pdf: %+v", res)
	}
	res, _ = search(adm, map[string]any{"q": `text:見積書`, "bucket": "docs"})
	if hitKeys(res) != "public/c.html" || strings.Join(res.Objects[0].TextFields, ",") != "title" {
		t.Fatalf("title: %+v", res)
	}
	res, _ = search(adm, map[string]any{"q": `text:請求書 AND key^secret/`})
	if hitKeys(res) != "secret/b.txt" {
		t.Fatalf("with a key condition: %s", hitKeys(res))
	}
	res, _ = search(adm, map[string]any{"q": `key^public/ AND NOT text:請求書`, "bucket": "docs"})
	if hitKeys(res) != "public/d.png,public/name with space.md" {
		t.Fatalf("NOT text: %s", hitKeys(res))
	}
	res, _ = search(adm, map[string]any{"q": `text:"INVOICE  total"`, "bucket": "docs"})
	if hitKeys(res) != "public/a.txt" {
		t.Fatalf("words: %s", hitKeys(res))
	}
	// Without a bucket, only buckets with text search are searched.
	res, _ = search(adm, map[string]any{"q": "text:請求書"})
	if hitKeys(res) != "public/a.txt,public/c.html,secret/b.txt" {
		t.Fatalf("all buckets: %s", hitKeys(res))
	}
	// The CLI's client sends text: queries in a body.
	cr, err := adm.Search(ctx, "docs", "text:議事録", 10, "")
	if err != nil || len(cr.Objects) != 1 || cr.Objects[0].Key != "public/name with space.md" {
		t.Fatalf("client search: %+v %v", cr, err)
	}

	// New objects and removals arrive through the event queue.
	put("docs", "public/e.txt", "text/plain", "追加の請求書")
	if _, err := c.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String("docs"), Key: aws.String("public/a.txt")}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		res, _ = search(adm, map[string]any{"q": "text:請求書", "bucket": "docs"})
		if hitKeys(res) == "public/c.html,public/e.txt,secret/b.txt" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("after put and delete: %s\n%s", hitKeys(res), logs.String())
		}
		time.Sleep(50 * time.Millisecond)
	}

	// Errors.
	expectCode := func(err error, code string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), code) {
			t.Fatalf("want %s, got %v", code, err)
		}
	}
	_, err = search(adm, map[string]any{"q": "text:請求書", "bucket": "plain"})
	expectCode(err, "TextSearchNotEnabled")
	_, err = search(adm, map[string]any{"q": "text:請", "bucket": "docs"})
	expectCode(err, "InvalidQuery")
	// A text: query in a URL is refused, and the URL is not logged.
	err = adm.Admin(ctx, http.MethodGet, "/search?q="+url.QueryEscape("text:機密語")+"&bucket=docs", nil, nil, nil)
	expectCode(err, "TextSearchNeedsPost")
	// Metadata searches still work with GET.
	var mr textResult
	if err := adm.Admin(ctx, http.MethodGet, "/search?q="+url.QueryEscape("key^public/")+"&bucket=docs", nil, nil, &mr); err != nil || len(mr.Objects) != 4 {
		t.Fatalf("GET metadata search: %d %v", len(mr.Objects), err)
	}

	// A user who may list the bucket but read only public/ sees only those.
	pol := `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["s3:ListBucket"],"Resource":["arn:aws:s3:::docs"]},` +
		`{"Effect":"Allow","Action":["s3:GetObject"],"Resource":["arn:aws:s3:::docs/public/*"]}]}`
	if err := adm.Admin(ctx, http.MethodPut, "/policies/docs-public", nil, []byte(pol), nil); err != nil {
		t.Fatal(err)
	}
	u := addUser(t, adm, "alice", "docs-public")
	alice, err := client.New(ts.URL, u.AccessKey, u.SecretKey, "")
	if err != nil {
		t.Fatal(err)
	}
	res, err = search(alice, map[string]any{"q": "text:請求書", "bucket": "docs"})
	if err != nil {
		t.Fatal(err)
	}
	if hitKeys(res) != "public/c.html,public/e.txt" || res.Scanned != 2 {
		t.Fatalf("alice: %s (scanned %d)", hitKeys(res), res.Scanned)
	}
	// Only administrators enable text search.
	expectCode(alice.Admin(ctx, http.MethodPut, "/text-index/docs", nil, nil, nil), "AccessDenied")

	// Counting tells about every object of a bucket: a user who may read
	// the whole bucket counts, one denied a folder of it does not (and
	// still searches).
	all := `{"Effect":"Allow","Action":["s3:ListBucket","s3:GetObject"],"Resource":["arn:aws:s3:::docs","arn:aws:s3:::docs/*"]}`
	for name, statements := range map[string]string{
		"docs-all":         all,
		"docs-but-private": all + `,{"Effect":"Deny","Action":"s3:GetObject","Resource":"arn:aws:s3:::docs/private/*"}`,
	} {
		if err := adm.Admin(ctx, http.MethodPut, "/policies/"+name, nil, []byte(`{"Version":"2012-10-17","Statement":[`+statements+`]}`), nil); err != nil {
			t.Fatal(err)
		}
	}
	countDocs := func(ak, policy string) error {
		u := addUser(t, adm, ak, policy)
		cl, err := client.New(ts.URL, u.AccessKey, u.SecretKey, "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := search(cl, map[string]any{"q": "text:請求書", "bucket": "docs"}); err != nil {
			t.Fatalf("%s searching: %v", ak, err)
		}
		var out struct{ Rows []any }
		return cl.Admin(ctx, http.MethodPost, "/search/count", nil, map[string]any{"bucket": "docs"}, &out)
	}
	if err := countDocs("dave", "docs-all"); err != nil {
		t.Fatalf("dave may read all of docs but not count: %v", err)
	}
	expectCode(countDocs("carol", "docs-but-private"), "AccessDenied")

	// The plugin is replaced while objects are being written: the old
	// process stops before the new one opens the index, and the objects
	// written meanwhile reach the new one.
	for i := 0; i < 20; i++ {
		put("docs", fmt.Sprintf("reload/%02d.txt", i), "text/plain", fmt.Sprintf("再読込試験 %d", i))
		if i == 9 {
			if err := adm.Admin(ctx, http.MethodPost, "/plugins/reload?name=search-text", nil, nil, nil); err != nil {
				t.Fatalf("reload: %v", err)
			}
		}
	}
	for deadline := time.Now().Add(30 * time.Second); ; {
		res, err := search(adm, map[string]any{"q": "text:再読込試験", "bucket": "docs", "limit": 100})
		if err == nil && len(res.Objects) == 20 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("after the reload: %d objects, %v", len(res.Objects), err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	for _, st := range inst.Plugins.Status() {
		if st.Name == "search-text" && st.State != "ready" {
			t.Fatalf("after the reload: %+v", st)
		}
	}

	testBundles(t, ctx, c, adm, alice)

	// Disabling drops the index.
	if err := adm.Admin(ctx, http.MethodDelete, "/text-index/docs", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	_, err = search(adm, map[string]any{"q": "text:請求書", "bucket": "docs"})
	expectCode(err, "TextSearchNotEnabled")

	// No search term reached a log (request log at debug level included).
	l := logs.String()
	for _, w := range []string{"請求書", "機密語", "見積書", "議事録", "INVOICE"} {
		if strings.Contains(l, w) || strings.Contains(l, url.QueryEscape(w)) {
			t.Fatalf("the log holds the search term %q:\n%s", w, l)
		}
	}
	if !strings.Contains(l, "q=REDACTED") {
		t.Fatalf("the refused GET search was not logged with a redacted query:\n%s", l)
	}
}

type docHit struct {
	Key   string          `json:"key"`
	Group string          `json:"group"`
	Time  time.Time       `json:"time"`
	Line  int             `json:"line"`
	Attrs json.RawMessage `json:"attrs"`
}

type bundleHit struct {
	Key              string   `json:"key"`
	Documents        []docHit `json:"documents"`
	DocumentsMatched int      `json:"documentsMatched"`
}

// testBundles: objects holding many documents (JSON Lines) are searched
// document by document, and counted by day and group.
func testBundles(t *testing.T, ctx context.Context, c *s3.Client, adm, alice *client.Client) {
	t.Helper()
	if _, err := c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("crawl")}); err != nil {
		t.Fatal(err)
	}
	put := func(key, body string) {
		t.Helper()
		if _, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("crawl"), Key: aws.String(key), Body: strings.NewReader(body)}); err != nil {
			t.Fatal(err)
		}
	}
	put("pages/1.jsonl", `{"url":"https://a.example/1","site":"a.example","at":"2026-11-30T20:00:00Z","title":"請求書の書き方","text":"本文","lang":"ja"}
{"url":"https://a.example/2","site":"a.example","at":"2026-12-01T02:00:00Z","title":"t","text":"古い請求書の話","lang":"ja"}
{"url":"https://b.example/1","site":"b.example","at":"2026-12-01T03:00:00Z","title":"t","text":"見積もりの話","lang":"en"}
`)
	put("pages/2.jsonl", `{"url":"https://a.example/2","site":"a.example","at":"2026-12-02T02:00:00Z","title":"t","text":"新しい請求書の話","lang":"ja"}
{"url":"https://b.example/2","site":"b.example","at":"2026-12-02T03:00:00Z","title":"t","text":"請求書を送る","lang":"en"}
`)
	bundle := map[string]any{"match": "pages/*.jsonl", "key": "url", "group": "site", "time": "at",
		"fields": map[string]string{"title": "title", "body": "text"}, "attrs": []string{"lang"}}
	err := adm.Admin(ctx, http.MethodPut, "/text-index/crawl", nil, map[string]any{"bundles": []any{map[string]any{"match": "x"}}}, nil)
	if err == nil || !strings.Contains(err.Error(), "InvalidRequest") {
		t.Fatalf("an invalid bundle: %v", err)
	}
	if err := adm.Admin(ctx, http.MethodPut, "/text-index/crawl", nil, map[string]any{"bundles": []any{bundle}}, nil); err != nil {
		t.Fatal(err)
	}
	waitFor := func(objects, documents int64) {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for {
			var out struct {
				Buckets []struct {
					BackfillDone bool  `json:"backfillDone"`
					Objects      int64 `json:"objects"`
					Documents    int64 `json:"documents"`
					Bundles      []any `json:"bundles"`
				} `json:"buckets"`
			}
			if err := adm.Admin(ctx, http.MethodGet, "/text-index/crawl", nil, nil, &out); err != nil {
				t.Fatal(err)
			}
			if b := out.Buckets; len(b) == 1 && b[0].BackfillDone && b[0].Objects == objects && b[0].Documents == documents && len(b[0].Bundles) == 1 {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("crawl status: %+v", out.Buckets)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	wait := func(documents int64) { t.Helper(); waitFor(2, documents) }
	wait(5)
	search := func(body map[string]any) []bundleHit {
		t.Helper()
		var out struct {
			Objects []bundleHit `json:"objects"`
		}
		body["bucket"] = "crawl"
		if err := adm.Admin(ctx, http.MethodPost, "/search", nil, body, &out); err != nil {
			t.Fatal(err)
		}
		return out.Objects
	}
	docKeys := func(h bundleHit) string {
		var ks []string
		for _, d := range h.Documents {
			ks = append(ks, d.Key)
		}
		return strings.Join(ks, " ")
	}
	// Documents under their objects, best first; of the same document key
	// only the newest (a.example/2 of pages/2).
	hs := search(map[string]any{"q": "text:請求書"})
	if len(hs) != 2 || hs[0].Key != "pages/1.jsonl" || docKeys(hs[0]) != "https://a.example/1" || hs[0].DocumentsMatched != 1 ||
		hs[1].Key != "pages/2.jsonl" || docKeys(hs[1]) != "https://b.example/2 https://a.example/2" {
		t.Fatalf("bundles: %+v", hs)
	}
	if d := hs[0].Documents[0]; d.Group != "a.example" || d.Line != 1 || string(d.Attrs) != `{"lang":"ja"}` || !d.Time.Equal(time.Date(2026, 11, 30, 20, 0, 0, 0, time.UTC)) {
		t.Fatalf("document: %+v", d)
	}
	if hs := search(map[string]any{"q": "text:請求書", "dedupe": false}); hs[0].DocumentsMatched != 2 {
		t.Fatalf("without dedupe: %+v", hs)
	}
	if hs := search(map[string]any{"q": "text:請求書", "perGroup": 1}); len(hs) != 2 || docKeys(hs[1]) != "https://b.example/2" {
		t.Fatalf("perGroup: %+v", hs)
	}
	if hs := search(map[string]any{"q": "text:請求書", "perObject": 1}); docKeys(hs[1]) != "https://b.example/2" || hs[1].DocumentsMatched != 2 {
		t.Fatalf("perObject: %+v", hs)
	}

	type row struct {
		Day   string `json:"day"`
		Group string `json:"group"`
		Count int64  `json:"count"`
	}
	count := func(cl *client.Client, body map[string]any) ([]row, error) {
		var out struct {
			Rows []row `json:"rows"`
		}
		err := cl.Admin(ctx, http.MethodPost, "/search/count", nil, body, &out)
		return out.Rows, err
	}
	rows, err := count(adm, map[string]any{"bucket": "crawl", "by": []string{"day", "group"}, "tz": "Asia/Tokyo"})
	if err != nil || fmt.Sprint(rows) != "[{2026-12-01 a.example 2} {2026-12-01 b.example 1} {2026-12-02 a.example 1} {2026-12-02 b.example 1}]" {
		t.Fatalf("count by day (Tokyo) and group: %v %v", rows, err)
	}
	if rows, _ := count(adm, map[string]any{"bucket": "crawl", "by": []string{"day"}}); fmt.Sprint(rows) != "[{2026-12-01  2} {2026-12-02  2} {2026-11-30  1}]" {
		t.Fatalf("count by day (UTC): %v", rows)
	}
	rows, _ = count(adm, map[string]any{"bucket": "crawl", "q": "text:請求書", "verify": true, "by": []string{"group"}})
	if fmt.Sprint(rows) != "[{ a.example 3} { b.example 1}]" {
		t.Fatalf("count text: %v", rows)
	}
	// Everything after text: is the term, spaces too.
	for _, q := range []string{"text:請求 書", `text:"請求 書"`} {
		rows, _ = count(adm, map[string]any{"bucket": "crawl", "q": q, "verify": true, "by": []string{"group"}})
		if fmt.Sprint(rows) != "[{ a.example 3} { b.example 1}]" {
			t.Fatalf("count %s: %v", q, rows)
		}
	}
	rows, _ = count(adm, map[string]any{"bucket": "crawl", "from": "2026-12-02T00:00:00Z"})
	if fmt.Sprint(rows) != "[{  2}]" {
		t.Fatalf("count from: %v", rows)
	}
	// dedupe: a document key once in each row.
	rows, _ = count(adm, map[string]any{"bucket": "crawl", "by": []string{"group"}})
	dd, _ := count(adm, map[string]any{"bucket": "crawl", "by": []string{"group"}, "dedupe": true})
	if fmt.Sprint(rows, dd) != "[{ a.example 3} { b.example 2}] [{ a.example 2} { b.example 2}]" {
		t.Fatalf("count by group, without and with dedupe: %v %v", rows, dd)
	}
	for _, bad := range []map[string]any{
		{"bucket": "crawl", "q": "text:請求書 AND size>1"},
		{"bucket": "crawl", "by": []string{"week"}},
		{"bucket": "crawl", "tz": "Mars/Olympus"},
		{"bucket": "plain"},
	} {
		if _, err := count(adm, bad); err == nil {
			t.Fatalf("count %v was accepted", bad)
		}
	}
	// Counting needs s3:GetObject on the whole bucket.
	if _, err := count(alice, map[string]any{"bucket": "docs"}); err == nil || !strings.Contains(err.Error(), "AccessDenied") {
		t.Fatalf("alice counted docs: %v", err)
	}

	// New bundle settings rebuild the index.
	delete(bundle, "group")
	if err := adm.Admin(ctx, http.MethodPut, "/text-index/crawl", nil, map[string]any{"bundles": []any{bundle}}, nil); err != nil {
		t.Fatal(err)
	}
	wait(5)
	if rows, _ := count(adm, map[string]any{"bucket": "crawl", "by": []string{"group"}}); fmt.Sprint(rows) != "[{  5}]" {
		t.Fatalf("count after new settings: %v", rows)
	}
	// Enabling again without a body keeps the bundles.
	if err := adm.Admin(ctx, http.MethodPut, "/text-index/crawl", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	wait(5)

	// Imported N-grams (.ngt): documents tokenized elsewhere, found with the
	// others. One document holding the window 請求書 in its body.
	var raw []byte
	for _, s := range []string{"https://c.example/1", "c.example"} {
		raw = append(binary.AppendUvarint(raw, uint64(len(s))), s...)
	}
	raw = binary.AppendVarint(raw, time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC).Unix())
	raw = append(raw, 0, 1) // no attributes, one token
	raw = binary.AppendUvarint(raw, uint64('請')<<42|uint64('求')<<21|uint64('書'))
	raw = append(raw, 0, 1) // body, once
	var ngt bytes.Buffer
	ngt.WriteString("PNGT")
	zw := zlib.NewWriter(&ngt)
	zw.Write(raw)
	zw.Close()
	put("ngram/2026-11-24/1.ngt", ngt.String())
	waitFor(3, 6)
	hs = search(map[string]any{"q": "text:請求書"})
	if len(hs) != 3 || hs[2].Key != "ngram/2026-11-24/1.ngt" || docKeys(hs[2]) != "https://c.example/1" || hs[2].Documents[0].Group != "c.example" {
		t.Fatalf("imported N-grams: %+v", hs)
	}
	if rows, _ := count(adm, map[string]any{"bucket": "crawl", "q": "text:請求書", "verify": true, "by": []string{"day"}}); fmt.Sprint(rows) != "[{2026-12-02  2} {2026-11-24  1} {2026-11-30  1} {2026-12-01  1}]" {
		t.Fatalf("count with imported N-grams: %v", rows)
	}
}
