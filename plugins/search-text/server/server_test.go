// SPDX-License-Identifier: MIT OR Apache-2.0

package server

import (
	"fmt"
	"testing"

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
	if fmt.Sprint(keys(r)) != "[title.html new-body.txt]" || !r.Truncated || r.Candidates[0].Rank != 4 || !r.Candidates[1].Boundary {
		t.Fatalf("page 1: %v %+v", keys(r), r.Candidates)
	}
	if sn := r.Candidates[1].Snippets; len(sn) != 1 || sn[0].Field != "body" || len(sn[0].Parts) != 3 || sn[0].Parts[1].Text != "請求書" || !sn[0].Parts[1].Hit {
		t.Fatalf("snippet: %+v", sn)
	}
	r, _ = h.SearchText(&plugin.SearchTextRequest{Bucket: "bk", Term: "請求書", Sort: "relevance", Verify: true, Limit: 2, Offset: 2})
	if fmt.Sprint(keys(r)) != "[old-body.txt glued.txt]" || r.Truncated || r.Candidates[1].Boundary {
		t.Fatalf("page 2: %v", keys(r))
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
