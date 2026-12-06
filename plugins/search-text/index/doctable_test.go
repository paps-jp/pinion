// SPDX-License-Identifier: MIT OR Apache-2.0

package index

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/paps-jp/pinion/plugins/search-text/extract"
)

// The document table is read from disk in chunks of DocChunk documents:
// documents on both sides of a chunk boundary are found, counted, cut into
// snippets and merged.
func TestDocTableChunks(t *testing.T) {
	c := &clock{t: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
	s := newStore(t, t.TempDir(), c)
	defer s.Close()
	b, err := s.Bucket("b", true)
	if err != nil {
		t.Fatal(err)
	}
	// One bundle of 3 chunks and some objects that are one document.
	const n = 2*DocChunk + 100
	var lines []string
	for i := 0; i < n; i++ {
		body := "ふつうの文"
		if i%DocChunk == DocChunk-1 || i%DocChunk == 0 || i == n-1 {
			body = "境目の請求書"
		}
		lines = append(lines, fmt.Sprintf(`{"id":"d%05d","site":"s%d","at":%d,"text":"%s"}`, i, i%3, 1764547200+i, body))
	}
	rules := []extract.Bundle{{Match: "pages/*.jsonl", Key: "id", Group: "site", Time: "at", Fields: map[string]extract.Members{"body": {"text"}}}}
	items := []Item{{Key: "pages/1.jsonl", ContentType: "application/x-ndjson", Body: []byte(strings.Join(lines, "\n"))}}
	for i := 0; i < 10; i++ {
		items = append(items, Item{Key: fmt.Sprintf("one/%d.txt", i), ContentType: "text/plain", Body: []byte("境目の請求書 one")})
	}
	if err := b.ApplyWith(items, &Backfill{Done: true}, ApplyOptions{Bundles: rules}); err != nil {
		t.Fatal(err)
	}
	check := func(when string) {
		t.Helper()
		ms, err := b.SearchWith("境目の請求書", SearchOptions{Verify: true, Relevance: true})
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]bool{"d04095": true, "d04096": true, "d08191": true, "d08192": true, "d00000": true, fmt.Sprintf("d%05d", n-1): true}
		docs := 0
		for _, m := range ms {
			if m.DocKey != "" {
				docs++
				if !want[m.DocKey] {
					t.Fatalf("%s: unexpected %s", when, m.DocKey)
				}
				if m.Group == "" || m.Time == 0 || m.Line == 0 {
					t.Fatalf("%s: %+v", when, m)
				}
			}
		}
		if docs != len(want) || len(ms) != len(want)+10 {
			t.Fatalf("%s: %d documents, %d matches", when, docs, len(ms))
		}
		rows, _, err := b.Count(CountOptions{ByGroup: true})
		if err != nil || len(rows) != 4 {
			t.Fatalf("%s: count %v %v", when, rows, err)
		}
		var total int64
		for _, r := range rows {
			total += r.Count
		}
		if total != n+10 {
			t.Fatalf("%s: counted %d", when, total)
		}
		rows, _, _ = b.Count(CountOptions{Term: "境目の請求書"})
		if len(rows) != 1 || rows[0].Count != int64(len(want)+10) {
			t.Fatalf("%s: count of the term %v", when, rows)
		}
		sn, err := b.Snippets([]DocRef{{Key: "pages/1.jsonl", Line: n}}, "境目の請求書", 5)
		if err != nil || len(sn) != 1 {
			t.Fatalf("%s: snippet of the last line: %v %v", when, sn, err)
		}
	}
	check("one segment")
	// A second segment of the same day, then a merge of both.
	if err := b.Apply([]Item{{Key: "one/0.txt", Removed: true}, {Key: "one/new.txt", ContentType: "text/plain", Body: []byte("境目の請求書")}}, nil); err != nil {
		t.Fatal(err)
	}
	c.add(24 * time.Hour) // the day is over: its segments merge
	if err := b.MergeNow(); err != nil {
		t.Fatal(err)
	}
	if st := b.Status(); st.Segments != 1 || st.Objects != 11 || st.Documents != n {
		t.Fatalf("after the merge: %+v", st)
	}
	check("merged")
}

// The memory a document takes once its segment is open (logged, for the
// record; the table itself stays on disk).
func TestDocTableMemory(t *testing.T) {
	if testing.Short() {
		t.Skip("writes 100,000 documents")
	}
	dir := t.TempDir()
	s, _ := Open(dir, nil)
	b, _ := s.Bucket("b", true)
	const n = 100_000
	var sb strings.Builder
	for i := 0; i < n; i++ {
		fmt.Fprintf(&sb, `{"id":"https://site%d.example/page/%d","site":"site%d.example","at":%d,"text":"本文 %d","img":[%d,%d]}`+"\n", i%500, i, i%500, 1764547200+i, i, i, i+1)
	}
	rules := []extract.Bundle{{Match: "*.jsonl", Key: "id", Group: "site", Time: "at", Fields: map[string]extract.Members{"body": {"text"}}, Attrs: []string{"img"}}}
	if err := b.ApplyWith([]Item{{Key: "p.jsonl", ContentType: "application/x-ndjson", Body: []byte(sb.String())}}, nil, ApplyOptions{Bundles: rules}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	sb = strings.Builder{}
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	s, _ = Open(dir, nil)
	defer s.Close()
	b, _ = s.Bucket("b", false)
	runtime.GC()
	runtime.ReadMemStats(&after)
	if b.Status().Documents != n {
		t.Fatalf("documents %d", b.Status().Documents)
	}
	per := float64(after.HeapAlloc-before.HeapAlloc) / n
	t.Logf("%.1f bytes of heap per document", per)
	if per > 64 {
		t.Errorf("%.1f bytes per document, want at most 64", per)
	}
}
