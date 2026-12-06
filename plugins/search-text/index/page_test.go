package index

import (
	"fmt"
	"math/rand"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/paps-jp/pinion/plugins/search-text/extract"
)

// wholeObjects groups a whole search into objects as the server does: the
// documents of a bundle by relevance, at most per of them.
func wholeObjects(ms []Match, per int) []string {
	type obj struct {
		best Match
		docs []Match
	}
	var order []string
	byKey := map[string]*obj{}
	for _, m := range ms {
		o, ok := byKey[m.Key]
		if !ok {
			o = &obj{best: m}
			byKey[m.Key] = o
			order = append(order, m.Key)
		}
		if m.DocKey != "" {
			o.docs = append(o.docs, m)
		}
	}
	var out []string
	for _, k := range order {
		o := byKey[k]
		sort.SliceStable(o.docs, func(i, j int) bool { return better(&o.docs[i], &o.docs[j]) })
		docs := o.docs
		if len(docs) == 0 {
			docs = []Match{o.best}
		}
		out = append(out, describe(k, len(o.docs), docs[:min(per, len(docs))]))
	}
	return out
}

func describe(key string, matched int, docs []Match) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s matched=%d:", key, matched)
	for _, d := range docs {
		fmt.Fprintf(&b, " [%s line=%d %s b=%v v=%v %s %d %s %s]", d.DocKey, d.Line, d.Field, d.Boundary, d.Verified, d.Group, d.Time, d.Attrs, d.ETag)
	}
	return b.String()
}

func pagedObjects(t *testing.T, b *Bucket, term string, o SearchOptions, limit, per int) []string {
	t.Helper()
	return pagedWith(t, b, term, o, limit, per, false)
}

// pagedWith pages through a search; with cursor, in relevance order, each
// page sends the cursor of the last one.
func pagedWith(t *testing.T, b *Bucket, term string, o SearchOptions, limit, per int, cursor bool) []string {
	t.Helper()
	var out []string
	after, offset, cur := "", 0, ""
	for n := 0; ; n++ {
		pg, err := b.SearchPage(term, o, PageOptions{After: after, Offset: offset, Limit: limit, PerObject: per, Cursor: cur})
		if err != nil {
			t.Fatalf("%s page %d: %v", term, n, err)
		}
		if len(pg.Objects) > limit {
			t.Fatalf("%s page %d: %d objects, limit %d", term, n, len(pg.Objects), limit)
		}
		for _, om := range pg.Objects {
			out = append(out, describe(om.Docs[0].Key, om.Matched, om.Docs))
			after = om.Docs[0].Key
		}
		offset += len(pg.Objects)
		if !pg.More {
			if pg.Cursor != "" {
				t.Fatalf("%s page %d: a cursor on the last page", term, n)
			}
			return out
		}
		if o.Relevance != (pg.Cursor != "") {
			t.Fatalf("%s page %d: cursor %q in relevance order %v", term, n, pg.Cursor, o.Relevance)
		}
		if cursor {
			cur = pg.Cursor
		}
		if n > 1000 {
			t.Fatal("pages do not end")
		}
	}
}

// A search in pages finds what the whole search finds, page after page and
// for given keys: the same objects, documents, order and counts, with and
// without checks and deduplication, across bundles, imported documents and
// plain objects in several segments.
func TestSearchPageMatchesWhole(t *testing.T) {
	s := newStore(t, t.TempDir(), &clock{t: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)})
	defer s.Close()
	b, err := s.Bucket("bk", true)
	if err != nil {
		t.Fatal(err)
	}
	rnd := rand.New(rand.NewSource(1))
	texts := []string{"請求書の束", "請求書と求書類", "今月の請求書類", "請求書類の書き方", "地図の請求書", "関係のない文", "New York 請求書"}
	titles := []string{"", "請求書", "請求書類", "便り"}
	day := int64(1764633600)
	for batch := 0; batch < 4; batch++ {
		var items []Item
		for o := 0; o < 6; o++ {
			var lines []string
			for p := 0; p < 1+rnd.Intn(7); p++ {
				lines = append(lines, fmt.Sprintf(`{"url":"u%d","site":"s%d","at":%d,"title":%q,"text":%q,"lang":"ja"}`,
					rnd.Intn(30), rnd.Intn(3), day+int64(rnd.Intn(4))*3600, titles[rnd.Intn(len(titles))], texts[rnd.Intn(len(texts))]))
			}
			items = append(items, Item{Key: fmt.Sprintf("crawl/%d-%d.jsonl", o, batch), ContentType: "application/x-ndjson",
				Body: []byte(strings.Join(lines, "\n")), Modified: day * 1e9})
			items = append(items, Item{Key: fmt.Sprintf("docs/%d-%d.txt", o, batch), ContentType: "text/plain",
				Body: []byte(texts[rnd.Intn(len(texts))]), Modified: (day + int64(o)) * 1e9})
		}
		var ps []ngtPage
		for p := 0; p < 5; p++ {
			ps = append(ps, ngtPage{key: fmt.Sprintf("u%d", rnd.Intn(30)), group: "s9", time: day + int64(rnd.Intn(4))*3600,
				attrs: `{"image_ids":[1]}`, fields: map[extract.Field]string{extract.Body: texts[rnd.Intn(len(texts))]}})
		}
		items = append(items, Item{Key: fmt.Sprintf("ngram/%d.ngt", batch), ContentType: "application/octet-stream", Body: encodeNGT(ps)})
		if err := b.ApplyWith(items, nil, ApplyOptions{Bundles: []extract.Bundle{pages}}); err != nil {
			t.Fatal(err)
		}
	}
	if len(b.segs) < 2 {
		t.Fatalf("%d segments; the test wants several", len(b.segs))
	}
	for _, term := range []string{"請求書", "請求書類", "york 請求書", "地図"} {
		for _, o := range []SearchOptions{{}, {Verify: true}, {Dedupe: true}, {Verify: true, Dedupe: true},
			{Relevance: true}, {Relevance: true, Verify: true}, {Relevance: true, Dedupe: true}, {Relevance: true, Verify: true, Dedupe: true}} {
			ms, err := b.SearchWith(term, o)
			if err != nil {
				t.Fatal(err)
			}
			want := wholeObjects(ms, 3)
			if len(want) < 4 {
				t.Fatalf("%s %+v: %d objects; the test wants more", term, o, len(want))
			}
			for _, limit := range []int{1, 3, 1000} {
				for _, cursor := range []bool{false, true} {
					got := pagedWith(t, b, term, o, limit, 3, cursor)
					if strings.Join(got, "\n") != strings.Join(want, "\n") {
						t.Fatalf("%s %+v limit %d cursor %v:\ngot\n%s\nwant\n%s", term, o, limit, cursor, strings.Join(got, "\n"), strings.Join(want, "\n"))
					}
				}
			}
			// Given keys: those of them that hold the term, in key order.
			var keys []string
			var wantKeys []string
			for i, w := range want {
				if i%2 == 0 {
					keys = append(keys, strings.Fields(w)[0])
					wantKeys = append(wantKeys, w)
				}
			}
			sort.Strings(wantKeys) // given keys come in key order
			keys = append(keys, "missing", keys[0])
			pg, err := b.SearchPage(term, o, PageOptions{Keys: keys, Limit: 1, PerObject: 3})
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, om := range pg.Objects {
				got = append(got, describe(om.Docs[0].Key, om.Matched, om.Docs))
			}
			if strings.Join(got, "\n") != strings.Join(wantKeys, "\n") || pg.More {
				t.Fatalf("%s %+v keys:\ngot\n%s\nwant\n%s", term, o, strings.Join(got, "\n"), strings.Join(wantKeys, "\n"))
			}
		}
	}
}

// A page past its soft end returns the objects found so far and goes on
// from the last one; past the deadline with none found, it is too slow.
func TestSearchPageBudget(t *testing.T) {
	s := newStore(t, t.TempDir(), &clock{t: time.Now()})
	defer s.Close()
	b, _ := s.Bucket("bk", true)
	var items []Item
	for i := 0; i < 5; i++ {
		items = append(items, Item{Key: fmt.Sprintf("d%d.txt", i), ContentType: "text/plain", Body: []byte("請求書")})
	}
	if err := b.Apply(items, nil); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Second)
	pg, err := b.SearchPage("請求書", SearchOptions{Verify: true}, PageOptions{Soft: past})
	if err != nil || len(pg.Objects) != 1 || !pg.More || pg.Objects[0].Docs[0].Key != "d0.txt" {
		t.Fatalf("soft end: %+v %v", pg, err)
	}
	pg, err = b.SearchPage("請求書", SearchOptions{Verify: true}, PageOptions{After: "d0.txt", Soft: past})
	if err != nil || len(pg.Objects) != 1 || pg.Objects[0].Docs[0].Key != "d1.txt" {
		t.Fatalf("next page: %+v %v", pg, err)
	}
	// In relevance order too (all rank alike here: newer first, then key).
	rel := SearchOptions{Verify: true, Relevance: true}
	var seen []string
	for off := 0; off < 10; off++ {
		pg, err := b.SearchPage("請求書", rel, PageOptions{Offset: off, Soft: past})
		if err != nil || len(pg.Objects) > 1 {
			t.Fatalf("relevance soft end at %d: %+v %v", off, pg, err)
		}
		if len(pg.Objects) == 0 {
			break
		}
		seen = append(seen, pg.Objects[0].Docs[0].Key)
	}
	if strings.Join(seen, ",") != "d0.txt,d1.txt,d2.txt,d3.txt,d4.txt" {
		t.Fatalf("relevance pages: %v", seen)
	}
	// Given keys are answered whole.
	pg, err = b.SearchPage("請求書", SearchOptions{Verify: true}, PageOptions{Keys: []string{"d4.txt", "d2.txt"}, Soft: past})
	if err != nil || len(pg.Objects) != 2 || pg.More {
		t.Fatalf("keys: %+v %v", pg, err)
	}
	// Nothing holds the term, and the deadline has passed.
	if err := b.Apply([]Item{{Key: "x.txt", ContentType: "text/plain", Body: []byte("請求書類と求書類書類")}}, nil); err != nil {
		t.Fatal(err)
	}
	var many []Item
	for i := 0; i < 40; i++ {
		many = append(many, Item{Key: fmt.Sprintf("e%02d.txt", i), ContentType: "text/plain", Body: []byte("請求書と求書類")})
	}
	if err := b.Apply(many, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := b.SearchPage("請求書類", SearchOptions{Verify: true, Deadline: past}, PageOptions{After: "d9"}); err != ErrTooSlow {
		t.Fatalf("past the deadline: %v", err)
	}
}
