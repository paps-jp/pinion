// SPDX-License-Identifier: MIT OR Apache-2.0

package index

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/paps-jp/pinion/plugins/search-text/extract"
	"github.com/paps-jp/pinion/plugins/search-text/ngram"
)

// page is a document to import: its fields' texts, cut line by line with
// the importer's rules.
type ngtPage struct {
	key, group, attrs string
	time              int64 // Unix seconds
	fields            map[extract.Field]string
}

// encodeNGT makes a .ngt object, as an importer would: a token is counted
// over all fields and kept with the heaviest field it appears in.
func encodeNGT(pages []ngtPage) []byte {
	var raw []byte
	str := func(s string) {
		raw = binary.AppendUvarint(raw, uint64(len(s)))
		raw = append(raw, s...)
	}
	for _, p := range pages {
		str(p.key)
		str(p.group)
		raw = binary.AppendVarint(raw, p.time)
		str(p.attrs)
		toks := map[ngram.Token]tf{}
		for f, text := range p.fields {
			for _, line := range strings.Split(text, "\n") {
				ngram.ImportedTokens(line, func(t ngram.Token) {
					e := toks[t]
					if e.count == 0 || uint8(f) > e.field {
						e.field = uint8(f)
					}
					e.count++
					toks[t] = e
				})
			}
		}
		keys := make([]ngram.Token, 0, len(toks))
		for t := range toks {
			keys = append(keys, t)
		}
		slices.Sort(keys)
		raw = binary.AppendUvarint(raw, uint64(len(keys)))
		var prev uint64
		for _, t := range keys {
			raw = binary.AppendUvarint(raw, uint64(t)-prev)
			prev = uint64(t)
			raw = append(raw, toks[t].field)
			raw = binary.AppendUvarint(raw, uint64(toks[t].count))
		}
	}
	var buf bytes.Buffer
	buf.WriteString("PNGT\x01")
	zw := zlib.NewWriter(&buf)
	zw.Write(raw)
	zw.Close()
	return buf.Bytes()
}

// Imported documents are found with their own tokens, Pinion's with
// Pinion's, side by side in one index, through merges and a restart.
func TestImportNGT(t *testing.T) {
	dir := t.TempDir()
	c := &clock{t: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
	s := newStore(t, dir, c)
	defer func() { s.Close() }()
	b, err := s.Bucket("pages", true)
	if err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC).Unix()
	ngt := encodeNGT([]ngtPage{
		{key: "101", group: "a.example", time: day, attrs: `{"image_ids":[1,2]}`, fields: map[extract.Field]string{
			extract.Title: "請求書の書き方", extract.Body: "I love New York City\n今月の請求書"}},
		{key: "102", group: "b.example", time: day, fields: map[extract.Field]string{
			extract.Body: "new\nyork are on two lines\n東京都の地図"}},
		{key: "103", group: "a.example", time: day + 3600, fields: map[extract.Field]string{
			extract.Alt: "covid-19 対策まとめ"}},
		{key: "shared", group: "a.example", time: day, fields: map[extract.Field]string{
			extract.Body: "古いページの請求書"}},
	})
	rules := []extract.Bundle{{Match: "pages/*.jsonl", Key: "id", Group: "site", Time: "at", Fields: map[string]extract.Members{"body": {"text"}, "title": {"title"}}}}
	jsonl := strings.Join([]string{
		`{"id":"201","site":"a.example","at":1764633600,"title":"New York 便り","text":"請求書の束"}`,
		`{"id":"shared","site":"a.example","at":1764633600,"text":"新しいページの請求書"}`,
	}, "\n")
	items := []Item{
		{Key: "ngram/2026-11-24/0001.ngt", ContentType: "application/octet-stream", Body: ngt},
		{Key: "ngram/2026-11-24/bad.ngt", ContentType: "application/octet-stream", Body: append([]byte("PNGT\x01"), "not zlib"...)},
		{Key: "pages/1.jsonl", ContentType: "application/x-ndjson", Body: []byte(jsonl)},
	}
	if err := b.ApplyWith(items, &Backfill{Done: true}, ApplyOptions{Bundles: rules}); err != nil {
		t.Fatal(err)
	}
	keys := func(term string, o SearchOptions) string {
		t.Helper()
		ms, err := b.SearchWith(term, o)
		if err != nil {
			t.Fatalf("%s: %v", term, err)
		}
		var ks []string
		for _, m := range ms {
			ks = append(ks, m.DocKey)
		}
		slices.Sort(ks)
		return strings.Join(ks, ",")
	}
	check := func(when string) {
		t.Helper()
		for term, want := range map[string]string{
			"請求書":         "101,201,shared",
			"new york":    "101,201", // not 102: the words are on two lines
			"york":        "101,102,201",
			"東京都":         "102",
			"covid-19 対策": "103",
			"地図":          "102",
		} {
			if got := keys(term, SearchOptions{Dedupe: true}); got != want {
				t.Errorf("%s: %s: %s, want %s", when, term, got, want)
			}
		}
		// Without dedupe both documents of the shared key are found; with a
		// check against the text the imported ones (no text) stay.
		if got := keys("請求書", SearchOptions{Verify: true, Relevance: true}); got != "101,201,shared,shared" {
			t.Errorf("%s: verified: %s", when, got)
		}
		ms, _ := b.SearchWith("請求書", SearchOptions{Relevance: true})
		for _, m := range ms {
			if m.DocKey == "101" && (m.Field != extract.Title || m.Group != "a.example" || m.Attrs != `{"image_ids":[1,2]}` || m.Time != day*1e9 || m.Line != 1) {
				t.Errorf("%s: imported match %+v", when, m)
			}
		}
		rows, _, err := b.Count(CountOptions{ByGroup: true})
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]int64{}
		for _, r := range rows {
			got[r.Group] += r.Count
		}
		if got["a.example"] != 5 || got["b.example"] != 1 {
			t.Errorf("%s: count %v", when, rows)
		}
		rows, _, _ = b.Count(CountOptions{Term: "york"})
		if len(rows) != 1 || rows[0].Count != 3 {
			t.Errorf("%s: count of york %v", when, rows)
		}
		sn, err := b.Snippets([]DocRef{{Key: "ngram/2026-11-24/0001.ngt", Line: 1}, {Key: "pages/1.jsonl", Line: 1}}, "請求書", 5)
		if err != nil || len(sn) != 1 {
			t.Errorf("%s: snippets %v %v", when, sn, err)
		}
		if st := b.Status(); st.Skipped[ReasonExtractFailed] != 1 || st.Documents != 6 {
			t.Errorf("%s: status %+v", when, st)
		}
	}
	check("written")
	// Another segment of the day, then the day's merge, then a restart.
	if err := b.Apply([]Item{{Key: "one.txt", ContentType: "text/plain", Body: []byte("別の物")}}, nil); err != nil {
		t.Fatal(err)
	}
	c.add(24 * time.Hour)
	if err := b.MergeNow(); err != nil {
		t.Fatal(err)
	}
	if st := b.Status(); st.Segments != 1 {
		t.Fatalf("not merged: %+v", st)
	}
	check("merged")
	s.Close()
	s = newStore(t, dir, c)
	b, _ = s.Bucket("pages", false)
	check("reopened")
}

// Damaged .ngt objects are refused, not half read.
func TestReadNGTDamaged(t *testing.T) {
	good := encodeNGT([]ngtPage{{key: "1", fields: map[extract.Field]string{extract.Body: "請求書"}}})
	if docs, err := readNGT(good); err != nil || len(docs) != 1 || len(docs[0].toks) == 0 {
		t.Fatalf("good: %v %v", docs, err)
	}
	z := func(raw []byte) []byte {
		var buf bytes.Buffer
		buf.WriteString("PNGT\x01")
		zw := zlib.NewWriter(&buf)
		zw.Write(raw)
		zw.Close()
		return buf.Bytes()
	}
	doc := func(toks ...uint64) []byte {
		raw := []byte{1, '1', 0, 0, 0}
		raw = binary.AppendUvarint(raw, uint64(len(toks)/3))
		for i := 0; i+2 < len(toks); i += 3 {
			raw = binary.AppendUvarint(raw, toks[i])
			raw = append(raw, byte(toks[i+1]))
			raw = binary.AppendUvarint(raw, toks[i+2])
		}
		return raw
	}
	for name, body := range map[string][]byte{
		"version":    append([]byte("PNGT\x02"), good[5:]...),
		"zlib":       append([]byte("PNGT\x01"), "garbage"...),
		"truncated":  good[:len(good)-6],
		"checksum":   append(append([]byte(nil), good[:len(good)-1]...), good[len(good)-1]^1),
		"cut doc":    z(doc(5, 0, 1, 1, 0, 1)[:9]),
		"order":      z(doc(5, 0, 1, 0, 0, 1)),
		"field":      z(doc(5, 9, 1)),
		"not utf-8":  z([]byte{1, 0xff, 0, 0, 0, 0}),
		"long key":   z(binary.AppendUvarint(nil, ngtMaxString+1)),
		"many toks":  z(binary.AppendUvarint([]byte{1, '1', 0, 0, 0}, ngtMaxTokens+1)),
		"short head": []byte("PNGT"),
	} {
		if _, err := readNGT(body); !errors.Is(err, errNGT) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Overflow of the token numbers.
	if _, err := readNGT(z(doc(1<<63, 0, 1, 1<<63, 0, 1))); !errors.Is(err, errNGT) {
		t.Errorf("overflow: %v", err)
	}
	// A .ngt key without the magic is an ordinary (unsupported) object.
	if isNGT(Item{Key: "x.ngt", Body: []byte("hello")}) || !isNGT(Item{Key: "X.NGT", Body: good}) || isNGT(Item{Key: "x.bin", Body: good}) {
		t.Error("isNGT")
	}
}

func FuzzReadNGT(f *testing.F) {
	f.Add(encodeNGT([]ngtPage{{key: "1", group: "g", time: 5, fields: map[extract.Field]string{extract.Body: "請求書 new york"}}}))
	f.Add([]byte("PNGT\x01"))
	f.Fuzz(func(t *testing.T, body []byte) {
		docs, err := readNGT(body)
		if err != nil {
			return
		}
		for _, d := range docs {
			for i := 1; i < len(d.toks); i++ {
				if d.toks[i] <= d.toks[i-1] {
					t.Fatal(fmt.Sprint("order ", d.toks))
				}
			}
		}
	})
}
