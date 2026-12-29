// SPDX-License-Identifier: MIT OR Apache-2.0

package server

import (
	"fmt"
	"testing"
	"time"

	"github.com/paps-jp/pinion/plugins/search-text/index"
	"github.com/paps-jp/pinion/sdk/go/plugin"
)

func keys(r *plugin.SearchTextResponse) []string {
	var out []string
	for _, c := range r.Candidates {
		out = append(out, c.Key)
	}
	return out
}

func TestHandler(t *testing.T) {
	s, err := index.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	h := &Handler{Store: s}
	req := &plugin.IndexRequest{BackfillBucket: "bk", BackfillAfter: "k9", BackfillDone: true}
	for i := 0; i < 10; i++ {
		req.Items = append(req.Items, plugin.IndexItem{Bucket: "bk", Key: fmt.Sprintf("k%d", i), ETag: fmt.Sprint(i), ContentType: "text/plain", Body: []byte("請求書 " + fmt.Sprint(i))})
	}
	req.Items = append(req.Items, plugin.IndexItem{Bucket: "bk", Key: "big", Skipped: "too-large"}, plugin.IndexItem{Bucket: "bk", Key: "k3", Removed: true})
	if r := h.IndexObjects(req); r.Error != "" {
		t.Fatal(r.Error)
	}
	st := h.IndexStatus(&plugin.IndexStatusRequest{})
	if len(st.Buckets) != 1 || st.Buckets[0].Objects != 9 || st.Buckets[0].Skipped != 1 || !st.Buckets[0].BackfillDone {
		t.Fatalf("status %+v", st)
	}
	r, err := h.SearchText(&plugin.SearchTextRequest{Bucket: "bk", Term: "請求書", Limit: 4})
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(keys(r)) != "[k0 k1 k2 k4]" || !r.Truncated || r.Candidates[0].Fields[0] != "body" {
		t.Fatalf("page 1: %v %v", keys(r), r.Truncated)
	}
	r, _ = h.SearchText(&plugin.SearchTextRequest{Bucket: "bk", Term: "請求書", Limit: 4, After: "k7"})
	if fmt.Sprint(keys(r)) != "[k8 k9]" || r.Truncated {
		t.Fatalf("page 3: %v %v", keys(r), r.Truncated)
	}
	r, _ = h.SearchText(&plugin.SearchTextRequest{Bucket: "bk", Term: "請求書", Keys: []string{"k9", "k3", "nope", "k1"}})
	if fmt.Sprint(keys(r)) != "[k1 k9]" {
		t.Fatalf("keys: %v", keys(r))
	}
	r, _ = h.SearchText(&plugin.SearchTextRequest{Bucket: "bk", Term: "請"})
	if r.Error == "" || r.Hint == "" {
		t.Fatalf("one character: %+v", r)
	}
	r, _ = h.SearchText(&plugin.SearchTextRequest{Bucket: "other", Term: "請求書"})
	if len(r.Candidates) != 0 || r.Error != "" {
		t.Fatalf("no index: %+v", r)
	}
	if d := h.DropIndex(&plugin.DropIndexRequest{Bucket: "bk"}); d.Error != "" {
		t.Fatal(d.Error)
	}
	if st := h.IndexStatus(&plugin.IndexStatusRequest{}); len(st.Buckets) != 0 {
		t.Fatalf("after drop: %+v", st)
	}
}

// Relevance order (heavier field, boundary, newer), offsets, checks against
// the text and snippets.
func TestHandlerRelevance(t *testing.T) {
	s, err := index.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	h := &Handler{Store: s}
	items := []plugin.IndexItem{
		{Bucket: "bk", Key: "old-body.txt", ModifiedUnixNano: 1, ContentType: "text/plain", Body: []byte("本文に「請求書」とあります")},
		{Bucket: "bk", Key: "new-body.txt", ModifiedUnixNano: 2, ContentType: "text/plain", Body: []byte("本文に「請求書」とあります")},
		{Bucket: "bk", Key: "glued.txt", ModifiedUnixNano: 3, ContentType: "text/plain", Body: []byte("本文に請求書類とあります")},
		{Bucket: "bk", Key: "title.html", ModifiedUnixNano: 0, ContentType: "text/html", Body: []byte("<title>請求書</title><p>x</p>")},
		{Bucket: "bk", Key: "apart.txt", ModifiedUnixNano: 9, ContentType: "text/plain", Body: []byte("東京都と京都庁と都庁舎")},
	}
	if r := h.IndexObjects(&plugin.IndexRequest{Items: items}); r.Error != "" {
		t.Fatal(r.Error)
	}
	r, err := h.SearchText(&plugin.SearchTextRequest{Bucket: "bk", Term: "請求書", Sort: "relevance", Verify: true, Snippets: true, Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(keys(r)) != "[title.html new-body.txt]" || !r.Truncated || r.Candidates[0].Rank != 4 || !r.Candidates[1].Boundary || r.Cursor == "" {
		t.Fatalf("page 1: %v %+v cursor %q", keys(r), r.Candidates, r.Cursor)
	}
	cursor := r.Cursor
	if sn := r.Candidates[1].Snippets; len(sn) != 1 || sn[0].Field != "body" || len(sn[0].Parts) != 3 || sn[0].Parts[1].Text != "請求書" || !sn[0].Parts[1].Hit {
		t.Fatalf("snippet: %+v", sn)
	}
	// The next page, with the cursor of the first and without.
	for _, cur := range []string{cursor, ""} {
		r, _ = h.SearchText(&plugin.SearchTextRequest{Bucket: "bk", Term: "請求書", Sort: "relevance", Verify: true, Limit: 2, Offset: 2, Cursor: cur})
		if fmt.Sprint(keys(r)) != "[old-body.txt glued.txt]" || r.Truncated || r.Candidates[1].Boundary || r.Cursor == "" || cur != "" && r.Cursor != cur {
			t.Fatalf("page 2 (cursor %q): %v, cursor %q", cur, keys(r), r.Cursor)
		}
	}
	// Checked against the text, a document holding only the N-grams drops.
	r, _ = h.SearchText(&plugin.SearchTextRequest{Bucket: "bk", Term: "東京都庁舎"})
	if len(r.Candidates) != 1 || r.Candidates[0].Verified {
		t.Fatalf("N-grams only: %+v", r.Candidates)
	}
	r, _ = h.SearchText(&plugin.SearchTextRequest{Bucket: "bk", Term: "東京都庁舎", Verify: true})
	if len(r.Candidates) != 0 {
		t.Fatalf("verified: %+v", r.Candidates)
	}
	// store_text=false keeps no text: the candidate is not dropped.
	h.IndexObjects(&plugin.IndexRequest{Config: map[string]string{"store_text": "false"}, Items: []plugin.IndexItem{
		{Bucket: "bk", Key: "apart.txt", ContentType: "text/plain", Body: []byte("東京都と京都庁と都庁舎")}}})
	r, _ = h.SearchText(&plugin.SearchTextRequest{Bucket: "bk", Term: "東京都庁舎", Verify: true})
	if len(r.Candidates) != 1 || r.Candidates[0].Verified {
		t.Fatalf("without text: %+v", r.Candidates)
	}
}

// Bundles: documents gather under their object, best first, with
// snippets and attributes; Count splits by day and group.
func TestHandlerBundles(t *testing.T) {
	s, err := index.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	h := &Handler{Store: s}
	settings := `{"bundles":[{"match":"crawl/*.jsonl","key":"url","group":"site","time":"at","fields":{"title":"title","body":"text"},"attrs":["lang"]}]}`
	day1 := `{"url":"u1","site":"a.example","at":"2026-12-01T01:00:00Z","title":"請求書の例","text":"x","lang":"ja"}
{"url":"u2","site":"a.example","at":"2026-12-01T02:00:00Z","title":"t","text":"本文に「請求書」","lang":"ja"}
{"url":"u3","site":"b.example","at":"2026-12-01T03:00:00Z","title":"t","text":"なし","lang":"en"}`
	day2 := `{"url":"u2","site":"a.example","at":"2026-12-02T02:00:00Z","title":"t","text":"改訂した請求書","lang":"ja"}`
	r := h.IndexObjects(&plugin.IndexRequest{Settings: settings, Items: []plugin.IndexItem{
		{Bucket: "bk", Key: "crawl/1.jsonl", ETag: "1", Body: []byte(day1)},
		{Bucket: "bk", Key: "crawl/2.jsonl", ETag: "2", Body: []byte(day2)},
		{Bucket: "bk", Key: "plain.txt", ETag: "3", ContentType: "text/plain", Body: []byte("請求書"),
			ModifiedUnixNano: time.Date(2026, 11, 30, 20, 0, 0, 0, time.UTC).UnixNano()},
	}})
	if r.Error != "" {
		t.Fatal(r.Error)
	}
	res, err := h.SearchText(&plugin.SearchTextRequest{Bucket: "bk", Term: "請求書", Sort: "relevance", Verify: true, Snippets: true, Dedupe: true})
	if err != nil {
		t.Fatal(err)
	}
	// crawl/1: u1 (title); u2 there is older than u2 in crawl/2 (deduped).
	// plain.txt (a whole word) ranks above crawl/2 (inside a sentence).
	if fmt.Sprint(keys(res)) != "[crawl/1.jsonl plain.txt crawl/2.jsonl]" {
		t.Fatalf("objects: %v", keys(res))
	}
	c1 := res.Candidates[0]
	if c1.DocumentsMatched != 1 || c1.Documents[0].Key != "u1" || c1.Documents[0].Attrs != `{"lang":"ja"}` || c1.Documents[0].Fields[0] != "title" ||
		len(c1.Documents[0].Snippets) != 1 || c1.Rank != 4 {
		t.Fatalf("crawl/1: %+v", c1)
	}
	if res.Candidates[1].Documents != nil || len(res.Candidates[1].Snippets) != 1 {
		t.Fatalf("plain: %+v", res.Candidates[2])
	}
	// Without deduplication u2 appears twice.
	res, _ = h.SearchText(&plugin.SearchTextRequest{Bucket: "bk", Term: "請求書", Verify: true})
	if res.Candidates[0].DocumentsMatched != 2 {
		t.Fatalf("crawl/1 without dedupe: %+v", res.Candidates[0])
	}
	cr := h.Count(&plugin.CountRequest{Bucket: "bk", By: []string{"day", "group"}, TZ: "Asia/Tokyo"})
	if cr.Error != "" || fmt.Sprint(cr.Rows) != "[{2026-12-01 a.example 2} {2026-12-01  1} {2026-12-01 b.example 1} {2026-12-02 a.example 1}]" {
		t.Fatalf("count: %+v", cr)
	}
	cr = h.Count(&plugin.CountRequest{Bucket: "bk", Term: "請求書", Verify: true, By: []string{"group"}})
	if fmt.Sprint(cr.Rows) != "[{ a.example 3} {  1}]" {
		t.Fatalf("count text: %+v", cr)
	}
	if cr := h.Count(&plugin.CountRequest{Bucket: "bk", TZ: "Mars/Olympus"}); cr.Error == "" {
		t.Fatal("bad time zone accepted")
	}
	if st := h.IndexStatus(&plugin.IndexStatusRequest{Bucket: "bk"}); st.Buckets[0].Documents != 4 || st.Buckets[0].Objects != 3 {
		t.Fatalf("status: %+v", st.Buckets[0])
	}
}

func TestPerGroup(t *testing.T) {
	ms := []index.Match{
		{Key: "a", DocKey: "1", Group: "g", Field: 1},
		{Key: "a", DocKey: "2", Group: "g", Field: 4},
		{Key: "b", DocKey: "3", Group: "g", Field: 2},
		{Key: "b", DocKey: "4", Group: "h", Field: 1},
		{Key: "c"},
	}
	var got []string
	for _, m := range perGroup(ms, 2) {
		got = append(got, m.DocKey+m.Key)
	}
	if fmt.Sprint(got) != "[2a 3b 4b c]" {
		t.Fatal(got)
	}
}
