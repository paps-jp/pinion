// SPDX-License-Identifier: MIT OR Apache-2.0

package extract

import (
	"bytes"
	"compress/gzip"
	"errors"
	"reflect"
	"strings"
	"testing"
)

// gz compresses parts, each a gzip member of its own.
func gz(t *testing.T, parts ...string) []byte {
	t.Helper()
	var out bytes.Buffer
	for _, p := range parts {
		w := gzip.NewWriter(&out)
		if _, err := w.Write([]byte(p)); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return out.Bytes()
}

// A gzip bundle reads as the same bundle uncompressed: one member, a
// member a line, or members cut anywhere; lines longer than the read
// buffer too.
func TestReadGzipBundle(t *testing.T) {
	long := strings.Repeat("請求書", 100_000) // 900 KB, more than a buffer
	body := `{"url": "https://a.example/1", "site": "a.example", "fetched_at": "2026-12-01T09:00:00+09:00", "title": "請求書", "page": {"text": "本文"}, "lang": "ja"}
not json

{"url": "https://b.example/2", "page": {"text": "` + long + `"}}
` + "{\"url\": \"https://c.example/\xff\", \"page\": {\"text\": \"壊れた\xfe文字\"}}\r\n" +
		`{"url": "https://d.example/4", "page": {"text": "最後の行"}}`
	want, wantBad, err := ReadBundle(&crawl, []byte(body))
	if err != nil || len(want) != 4 || wantBad != 1 {
		t.Fatalf("plain: %d documents, %d bad, %v", len(want), wantBad, err)
	}
	lines := strings.SplitAfter(body, "\n")
	for name, z := range map[string][]byte{
		"one member":        gz(t, body),
		"a member a line":   gz(t, lines...),
		"cut anywhere":      gz(t, body[:7], body[7:200], body[200:]),
		"trailing new line": gz(t, body+"\n"),
	} {
		docs, bad, err := ReadBundle(&crawl, z)
		if err != nil || bad != wantBad || !reflect.DeepEqual(docs, want) {
			t.Fatalf("%s: %d documents, %d bad, %v", name, len(docs), bad, err)
		}
	}
}

// Limits: a line too long is a bad line; a bundle too large once inflated,
// or damaged, is not read.
func TestGzipBundleLimits(t *testing.T) {
	defer func(i, l int64) { maxInflated, maxLine = i, l }(maxInflated, maxLine)
	maxInflated, maxLine = 1<<20, 100<<10
	ok := `{"url": "u1", "page": {"text": "短い"}}` + "\n"
	tooLong := `{"url": "u2", "page": {"text": "` + strings.Repeat("x", 200<<10) + `"}}` + "\n"
	// Too long however it ends (here a document after much white space).
	padded := strings.Repeat(" ", 150<<10) + `{"url": "u3", "page": {"text": "後ろ"}}` + "\n"
	docs, bad, err := ReadBundle(&crawl, gz(t, ok, tooLong, padded, ok))
	if err != nil || len(docs) != 2 || bad != 2 || docs[1].Line != 4 {
		t.Fatalf("a line too long: %+v, %d bad, %v", docs, bad, err)
	}
	// The last line, without a new line, too long.
	docs, bad, err = ReadBundle(&crawl, gz(t, ok, strings.TrimSuffix(tooLong, "\n")))
	if err != nil || len(docs) != 1 || bad != 1 {
		t.Fatalf("the last line too long: %d documents, %d bad, %v", len(docs), bad, err)
	}
	// Exactly the limit once inflated is read; one byte more is not.
	fill := func(n int) string {
		var b strings.Builder
		for b.Len()+len(ok) <= n {
			b.WriteString(ok)
		}
		b.WriteString(strings.Repeat(" ", n-b.Len()))
		return b.String()
	}
	if _, _, err := ReadBundle(&crawl, gz(t, fill(1<<20))); err != nil {
		t.Fatalf("at the limit: %v", err)
	}
	var se *SkipError
	if _, _, err := ReadBundle(&crawl, gz(t, fill(1<<20+1))); !errors.As(err, &se) || se.Reason != "too-large-inflated" {
		t.Fatalf("past the limit: %v", err)
	}
	// Damaged: cut short, a wrong checksum, not gzip after the first member.
	z := gz(t, ok, ok)
	bad1 := append([]byte(nil), z[:len(z)-5]...)
	bad2 := append([]byte(nil), z...)
	bad2[len(bad2)-6] ^= 1 // in the CRC-32 of the last member
	bad3 := append(gz(t, ok), "junk"...)
	for name, z := range map[string][]byte{"cut short": bad1, "checksum": bad2, "junk after": bad3, "header only": {0x1f, 0x8b}} {
		if _, _, err := ReadBundle(&crawl, z); err == nil || errors.As(err, &se) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	// Gzip holding no JSON Lines.
	if _, _, err := ReadBundle(&crawl, gz(t, "%PDF-1.7 binary\x00\x01")); !errors.As(err, &se) || se.Reason != ReasonEmpty {
		t.Fatalf("no JSON Lines: %v", err)
	}
}
