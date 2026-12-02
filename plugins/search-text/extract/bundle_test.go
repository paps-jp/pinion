// SPDX-License-Identifier: MIT OR Apache-2.0

package extract

import (
	"errors"
	"testing"
	"time"
)

var crawl = Bundle{Match: "crawl/*.jsonl", Key: "url", Group: "site", Time: "fetched_at",
	Fields: map[string]Members{"title": {"title"}, "body": {"page.text"}, "alt": {"alts"}}, Attrs: []string{"lang", "status"}}

func TestReadBundle(t *testing.T) {
	body := `{"url": "https://a.example/1", "site": "a.example", "fetched_at": "2026-12-01T09:00:00+09:00", "title": "請求書の書き方", "page": {"text": "本文です"}, "alts": ["図1", "図2"], "lang": "ja", "status": 200}
not json
{"site": "b.example", "title": "no key"}

{"url": "https://b.example/2", "site": "b.example", "fetched_at": 1764547200, "title": "Invoice", "page": {"text": "total"}, "lang": "en"}
{"url": 42, "fetched_at": 1764547200123, "page": {"text": "numeric key, milliseconds"}}`
	docs, bad, err := ReadBundle(&crawl, []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if bad != 2 || len(docs) != 3 {
		t.Fatalf("%d documents, %d bad", len(docs), bad)
	}
	d := docs[0]
	want := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).UnixNano()
	if d.Line != 1 || d.Key != "https://a.example/1" || d.Group != "a.example" || d.Time != want || d.Attrs != `{"lang":"ja","status":200}` {
		t.Fatalf("doc 0: %+v", d)
	}
	f := fields(d.Texts)
	if f[Title] != "請求書の書き方|" || f[Body] != "本文です|" || f[Alt] != "図1\n図2|" {
		t.Fatalf("doc 0 texts: %q", f)
	}
	if docs[1].Line != 5 || docs[1].Time != time.Unix(1764547200, 0).UnixNano() {
		t.Fatalf("doc 1: %+v", docs[1])
	}
	if docs[2].Key != "42" || docs[2].Time != time.UnixMilli(1764547200123).UnixNano() {
		t.Fatalf("doc 2: %+v", docs[2])
	}
	if _, _, err := ReadBundle(&crawl, []byte("x\ny\n")); !errors.As(err, new(*SkipError)) {
		t.Fatalf("no documents: %v", err)
	}
}

func TestBundleConfig(t *testing.T) {
	if err := crawl.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, b := range []Bundle{{Key: "k", Fields: map[string]Members{"body": {"x"}}}, {Match: "*", Fields: map[string]Members{"body": {"x"}}},
		{Match: "*", Key: "k"}, {Match: "*", Key: "k", Fields: map[string]Members{"text": {"x"}}}} {
		if b.Validate() == nil {
			t.Errorf("%+v accepted", b)
		}
	}
	bs := []Bundle{crawl, {Match: "logs/2026-??.jsonl", Key: "id", Fields: map[string]Members{"body": {"msg"}}}}
	for key, want := range map[string]string{"crawl/2026/12/01.jsonl": "url", "logs/2026-12.jsonl": "id", "logs/2026-1.jsonl": "", "other.jsonl": ""} {
		got := ""
		if b := MatchBundle(bs, key); b != nil {
			got = b.Key
		}
		if got != want {
			t.Errorf("%s: %q, want %q", key, got, want)
		}
	}
}

func FuzzReadBundle(f *testing.F) {
	f.Add([]byte(`{"url":"x","site":"s","fetched_at":"2026-01-01","title":"t","page":{"text":"b"},"alts":["a"],"lang":"ja"}`))
	f.Add([]byte("{\"url\":1e400}\n{\"url\":\"\\ud800\"}"))
	f.Fuzz(func(t *testing.T, b []byte) {
		docs, _, err := ReadBundle(&crawl, b)
		if err == nil && len(docs) == 0 {
			t.Fatal("no documents and no error")
		}
	})
}
