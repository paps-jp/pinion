// SPDX-License-Identifier: MIT OR Apache-2.0

package textindex

import (
	"encoding/json"
	"testing"

	"github.com/paps-jp/pinion/internal/storage"
)

// Bundle settings: a field names one member (a string) or several (a
// list), and keeps that form when stored.
func TestValidateBundles(t *testing.T) {
	var bs []storage.TextBundle
	raw := `[{"match": "pages/*.jsonl", "key": "crawl_id", "group": "site", "time": "fetched_at",
		"fields": {"title": "title", "heading": ["h1", "ld"], "body": "body"}, "attrs": ["image_ids"]}]`
	if err := json.Unmarshal([]byte(raw), &bs); err != nil {
		t.Fatal(err)
	}
	if err := ValidateBundles(bs); err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(bs[0].Fields)
	if string(out) != `{"body":"body","heading":["h1","ld"],"title":"title"}` {
		t.Fatalf("stored: %s", out)
	}
	for _, f := range []storage.TextMembers{{}, {""}, {"h1", ""}} {
		b := bs[0]
		b.Fields = map[string]storage.TextMembers{"heading": f}
		if ValidateBundles([]storage.TextBundle{b}) == nil {
			t.Fatalf("fields %q accepted", f)
		}
	}
	if err := json.Unmarshal([]byte(`[{"fields": {"body": 3}}]`), &bs); err == nil {
		t.Fatal("a number as a member was accepted")
	}
}
