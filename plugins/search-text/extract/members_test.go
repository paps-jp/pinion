// SPDX-License-Identifier: MIT OR Apache-2.0

package extract

import (
	"encoding/json"
	"testing"
)

// A field may name several members; their texts follow each other.
func TestBundleMembers(t *testing.T) {
	var b Bundle
	raw := `{"match": "*.jsonl", "key": "id", "fields": {"title": "title", "heading": ["h1", "ld.name"]}}`
	if err := json.Unmarshal([]byte(raw), &b); err != nil {
		t.Fatal(err)
	}
	if err := b.Validate(); err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(b.Fields)
	if string(out) != `{"heading":["h1","ld.name"],"title":"title"}` {
		t.Fatalf("round trip: %s", out)
	}
	docs, _, err := ReadBundle(&b, []byte(`{"id":"1","title":"T","h1":"見出し","ld":{"name":"品番 AB-1"}}
{"id":"2","ld":{"name":"名前だけ"}}
`))
	if err != nil || len(docs) != 2 {
		t.Fatal(docs, err)
	}
	if h := docs[0].Texts[0]; h.Field != Heading || h.S != "見出し\n品番 AB-1" {
		t.Fatalf("heading: %+v", docs[0].Texts)
	}
	if h := docs[1].Texts; len(h) != 1 || h[0].Field != Heading || h[0].S != "名前だけ" {
		t.Fatalf("ld only: %+v", h)
	}
	for _, bad := range []string{`{"heading": []}`, `{"heading": [""]}`, `{"heading": 3}`} {
		var b Bundle
		err := json.Unmarshal([]byte(`{"match": "*", "key": "id", "fields": `+bad+`}`), &b)
		if err == nil {
			err = b.Validate()
		}
		if err == nil {
			t.Fatalf("fields %s accepted", bad)
		}
	}
}
