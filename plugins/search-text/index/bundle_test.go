// SPDX-License-Identifier: MIT OR Apache-2.0

package index

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/paps-jp/pinion/plugins/search-text/extract"
	"github.com/paps-jp/pinion/plugins/search-text/ngram"
)

var pages = extract.Bundle{Match: "crawl/*.jsonl", Key: "url", Group: "site", Time: "at",
	Fields: map[string]extract.Members{"title": {"title"}, "body": {"text"}}, Attrs: []string{"lang"}}

type page struct {
	URL   string `json:"url"`
	Site  string `json:"site"`
	At    int64  `json:"at"`
	Title string `json:"title"`
	Text  string `json:"text"`
	Lang  string `json:"lang"`
}

// naiveBundles keeps the documents of the live bundle objects.
type naiveBundles struct {
	objs map[string][]page // object key -> its documents
	mod  map[string]int64
}

func (n *naiveBundles) search(term string, dd bool) []Match {
	sq := ngram.Squeeze(term)
	need := ngram.Query(term)
	var out []Match
	for key, ps := range n.objs {
		for i, p := range ps {
			texts := []extract.Text{{Field: extract.Title, S: p.Title}, {Field: extract.Body, S: p.Text}}
			toks := tokensOf(texts)
			all := true
			for _, tk := range need {
				if _, ok := toks[tk]; !ok {
					all = false
				}
			}
			if !all {
				continue // not an N-gram candidate
			}
			m := Match{Key: key, DocKey: p.URL, Group: p.Site, Time: p.At * 1e9, Line: uint32(i + 1), Modified: n.mod[key],
				Attrs: fmt.Sprintf(`{"lang":%q}`, p.Lang), ETag: key}
			found := false
			for _, t := range texts {
				hits := ngram.Analyze(t.S).Find(sq, maxHits)
				if len(hits) == 0 {
					continue
				}
				if !found || t.Field > m.Field {
					m.Field = t.Field
				}
				found = true
				for _, h := range hits {
					m.Boundary = m.Boundary || h.Boundary
				}
			}
			if found {
				m.Verified = true
				out = append(out, m)
			}
		}
	}
	if dd {
		out = dedupe(out)
	}
	sort.Slice(out, func(i, j int) bool { return better(&out[i], &out[j]) })
	return out
}

func (n *naiveBundles) count(term string, byDay, byGroup bool, loc *time.Location) []CountRow {
	type key struct{ day, group string }
	counts := map[key]int64{}
	add := func(t int64, g string) {
		var k key
		if byDay {
			k.day = time.Unix(0, t).In(loc).Format(time.DateOnly)
		}
		if byGroup {
			k.group = g
		}
		counts[k]++
	}
	if term != "" {
		for _, m := range n.search(term, false) {
			add(m.when(), m.Group)
		}
	} else {
		for _, ps := range n.objs {
			for _, p := range ps {
				add(p.At*1e9, p.Site)
			}
		}
	}
	var rows []CountRow
	for k, c := range counts {
		rows = append(rows, CountRow{k.day, k.group, c})
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Count != rows[j].Count {
			return rows[i].Count > rows[j].Count
		}
		if rows[i].Day != rows[j].Day {
			return rows[i].Day < rows[j].Day
		}
		return rows[i].Group < rows[j].Group
	})
	return rows
}

// Bundles of pages: searches (checked, by relevance, without and with
// deduplication) and counts match the naive implementation through
// writes, removals, merges and restarts.
func TestBundlesMatchNaive(t *testing.T) {
	old := mergeAt
	mergeAt = 3
	defer func() { mergeAt = old }()
	r := rand.New(rand.NewPCG(11, 12))
	dir := t.TempDir()
	c := &clock{t: time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)}
	s := newStore(t, dir, c)
	defer func() { s.Close() }()
	ref := &naiveBundles{objs: map[string][]page{}, mod: map[string]int64{}}
	tokyo, _ := time.LoadLocation("Asia/Tokyo")
	if tokyo == nil {
		tokyo = time.FixedZone("JST", 9*3600)
	}
	o := ApplyOptions{Bundles: []extract.Bundle{pages}}
	for step := 0; step < 60; step++ {
		var items []Item
		for k := 0; k < 1+r.IntN(4); k++ {
			key := fmt.Sprintf("crawl/%02d.jsonl", r.IntN(12))
			mod := int64(step*10 + k)
			if r.IntN(8) == 0 {
				items = append(items, Item{Key: key, Removed: true})
				delete(ref.objs, key)
				continue
			}
			var b strings.Builder
			var ps []page
			for i := 0; i < 1+r.IntN(6); i++ {
				p := page{URL: fmt.Sprintf("https://s%d.example/p%d", r.IntN(3), r.IntN(15)), Site: fmt.Sprintf("s%d.example", r.IntN(3)),
					At: 1764460800 + int64(r.IntN(5*86400)), Title: words[r.IntN(len(words))], Text: randText(r), Lang: []string{"ja", "en"}[r.IntN(2)]}
				raw, _ := json.Marshal(p)
				b.Write(raw)
				b.WriteByte('\n')
				ps = append(ps, p)
			}
			items = append(items, Item{Key: key, ETag: key, Modified: mod, ContentType: "application/x-ndjson", Body: []byte(b.String())})
			ref.objs[key], ref.mod[key] = ps, mod
		}
		b, _ := s.Bucket("bk", true)
		if err := b.ApplyWith(items, nil, o); err != nil {
			t.Fatal(err)
		}
		switch r.IntN(6) {
		case 0:
			c.add(24 * time.Hour)
		case 1:
			if err := b.MergeNow(); err != nil {
				t.Fatal(err)
			}
		case 2:
			s.Close()
			s = newStore(t, dir, c)
		}
		b, _ = s.Bucket("bk", true)
		for q := 0; q < 4; q++ {
			term := words[r.IntN(len(words))]
			for _, dd := range []bool{false, true} {
				got, err := b.SearchWith(term, SearchOptions{Verify: true, Relevance: true, Dedupe: dd})
				if err != nil {
					t.Fatal(err)
				}
				want := ref.search(term, dd)
				for i := range got {
					got[i].VersionID = ""
				}
				if !slices.Equal(got, want) {
					t.Fatalf("step %d, %q dedupe %v:\n got %+v\nwant %+v", step, term, dd, got, want)
				}
			}
			for _, cs := range []struct {
				term          string
				byDay, byGrop bool
			}{{"", true, true}, {term, true, false}, {"", false, true}} {
				got, _, err := b.Count(CountOptions{Term: cs.term, Verify: true, ByDay: cs.byDay, ByGroup: cs.byGrop, Loc: tokyo})
				if err != nil {
					t.Fatal(err)
				}
				if want := ref.count(cs.term, cs.byDay, cs.byGrop, tokyo); !slices.Equal(got, want) {
					t.Fatalf("step %d, count %+v:\n got %v\nwant %v", step, cs, got, want)
				}
			}
		}
		var docs int64
		for _, ps := range ref.objs {
			docs += int64(len(ps))
		}
		if st := b.Status(); st.Documents != docs || st.Objects != int64(len(ref.objs)) {
			t.Fatalf("step %d: status %+v, want %d objects and %d documents", step, st, len(ref.objs), docs)
		}
	}
}

func randText(r *rand.Rand) string {
	var b strings.Builder
	for i := 0; i < 1+r.IntN(5); i++ {
		b.WriteString(words[r.IntN(len(words))])
		b.WriteString([]string{" ", "、", "。", ""}[r.IntN(4)])
	}
	return b.String()
}

func TestCountRange(t *testing.T) {
	s := newStore(t, t.TempDir(), &clock{t: time.Now()})
	defer s.Close()
	b, _ := s.Bucket("bk", true)
	body := `{"url":"a","site":"x","at":"2026-11-30T23:30:00Z","text":"請求書"}
{"url":"b","site":"x","at":"2026-12-01T00:30:00Z","text":"請求書"}
{"url":"c","site":"y","at":"2026-12-01T10:00:00Z","text":"見積書"}`
	bd := pages
	bd.Fields = map[string]extract.Members{"body": {"text"}}
	if err := b.ApplyWith([]Item{{Key: "crawl/1.jsonl", ContentType: "application/x-ndjson", Body: []byte(body)}}, nil, ApplyOptions{Bundles: []extract.Bundle{bd}}); err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).UnixNano()
	rows, _, _ := b.Count(CountOptions{From: from, ByDay: true, ByGroup: true})
	if fmt.Sprint(rows) != "[{2026-12-01 x 1} {2026-12-01 y 1}]" {
		t.Fatalf("UTC from 12-01: %v", rows)
	}
	jst := time.FixedZone("JST", 9*3600)
	rows, _, _ = b.Count(CountOptions{Term: "請求書", ByDay: true, Loc: jst})
	if fmt.Sprint(rows) != "[{2026-12-01  2}]" {
		t.Fatalf("JST: %v", rows)
	}
	rows, more, _ := b.Count(CountOptions{ByGroup: true, Limit: 1})
	if fmt.Sprint(rows) != "[{ x 2}]" || !more {
		t.Fatalf("limit: %v %v", rows, more)
	}
}
