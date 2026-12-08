// SPDX-License-Identifier: MIT OR Apache-2.0

package plugin

import "testing"

// The cursor of a search in relevance order goes both ways, and a message
// without it reads as before.
func TestSearchTextCursorRoundTrip(t *testing.T) {
	var r SearchTextRequest
	in := SearchTextRequest{Bucket: "b", Term: "請求書", Sort: "relevance", Offset: 7, IndexKey: []byte("k"), Cursor: "c1"}
	if err := r.Unmarshal(in.Marshal()); err != nil || r.Cursor != "c1" || r.Offset != 7 || string(r.IndexKey) != "k" {
		t.Fatalf("request: %+v %v", r, err)
	}
	var res SearchTextResponse
	out := SearchTextResponse{Candidates: []TextCandidate{{Key: "a"}}, Truncated: true, Cursor: "c2"}
	if err := res.Unmarshal(out.Marshal()); err != nil || res.Cursor != "c2" || !res.Truncated || len(res.Candidates) != 1 {
		t.Fatalf("response: %+v %v", res, err)
	}
	var old SearchTextResponse
	if err := old.Unmarshal((&SearchTextResponse{Truncated: true}).Marshal()); err != nil || old.Cursor != "" || !old.Truncated {
		t.Fatalf("without a cursor: %+v %v", old, err)
	}
}
