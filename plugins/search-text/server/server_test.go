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
