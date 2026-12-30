// SPDX-License-Identifier: MIT OR Apache-2.0

package search

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/paps-jp/pinion/internal/storage"
)

func TestParseText(t *testing.T) {
	for _, c := range []struct {
		q    string
		text bool
		err  string
	}{
		{q: `text:請求書`, text: true},
		{q: `text:"山田 花子" AND modified<30d`, text: true},
		{q: `key^a OR NOT text:invoice`, text: true},
		{q: `TEXT:ab`, text: true},
		{q: `context:x`, err: "unknown field"},
		{q: `key:text`},
		{q: `text`},
		{q: `text=abc`, err: "text supports : only"},
		{q: `text:請`, err: "at least 2"},
		{q: `text:"a !"`, err: "at least 2"},
	} {
		q, err := Parse(c.q)
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%q: want error %q, got %v", c.q, c.err, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%q: %v", c.q, err)
			continue
		}
		if q.HasText() != c.text {
			t.Errorf("%q: HasText %v", c.q, q.HasText())
		}
	}
	// The error never repeats a text term.
	_, err := Parse(`text:請`)
	if strings.Contains(err.Error(), "請") {
		t.Errorf("error holds the term: %v", err)
	}
}

// statLister is a fakeLister that can also stat.
type statLister struct{ fakeLister }

func (s statLister) StatObject(_ context.Context, bucket, key, _ string) (storage.ObjectInfo, error) {
	for _, o := range s.fakeLister[bucket] {
		if o.Key == key {
			return o, nil
		}
	}
	return storage.ObjectInfo{}, storage.ErrObjectNotFound
}

// fakeText answers text terms by substring over contents; etags holds the
// ETag of the indexed version (stale when it differs from the object's).
type fakeText struct {
	enabled  map[string]bool
	contents map[string]string // bucket/key -> text
	etags    map[string]string
	mod      map[string]int64
	calls    int
}

func (f *fakeText) Enabled(b string) bool { return f.enabled[b] }

// fakeRank is the fake relevance of a content: how often the term
// appears (up to 4), and a boundary when it starts the content.
func fakeRank(content, term string) (int, bool) {
	return min(4, strings.Count(content, term)), strings.HasPrefix(content, term)
}

func (f *fakeText) all(bucket, term string) []TextMatch {
	var out []TextMatch
	for bk, c := range f.contents {
		b, k, _ := strings.Cut(bk, "/")
		if b == bucket && strings.Contains(c, term) {
			rank, boundary := fakeRank(c, term)
			out = append(out, TextMatch{Key: k, ETag: f.etags[bk], Fields: []string{"body"}, Rank: rank, Boundary: boundary, Modified: f.mod[bk]})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

func relLess(x, y TextMatch, xb, yb string) bool {
	if x.Rank != y.Rank {
		return x.Rank > y.Rank
	}
	if x.Boundary != y.Boundary {
		return x.Boundary
	}
	if x.Modified != y.Modified {
		return x.Modified > y.Modified
	}
	if xb != yb {
		return xb < yb
	}
	return x.Key < y.Key
}

func (f *fakeText) Candidates(_ context.Context, q TextQuery) ([]TextMatch, bool, error) {
	f.calls++
	all := f.all(q.Bucket, q.Term)
	i := 0
	if q.Relevance {
		sort.Slice(all, func(i, j int) bool { return relLess(all[i], all[j], q.Bucket, q.Bucket) })
		i = min(q.Offset, len(all))
	} else {
		i = sort.Search(len(all), func(i int) bool { return all[i].Key > q.After })
	}
	end := min(len(all), i+q.Limit)
	return all[i:end], end < len(all), nil
}

func (f *fakeText) Contains(_ context.Context, q TextQuery) (map[string]TextMatch, error) {
	f.calls++
	out := map[string]TextMatch{}
	for _, m := range f.all(q.Bucket, q.Term) {
		if slices.Contains(q.Keys, m.Key) {
			if q.Snippets {
				m.Snippets = []Snippet{{Field: "body", Parts: []SnippetPart{{Text: q.Term, Hit: true}}}}
			}
			out[m.Key] = m
		}
	}
	return out, nil
}

// TestRunTextMatchesNaive compares text searches, paged, with evaluating
// every object.
func TestRunTextMatchesNaive(t *testing.T) {
	r := rand.New(rand.NewPCG(5, 6))
	words := []string{"invoice", "請求書", "見積", "total", "red"}
	l := statLister{fakeLister{}}
	ft := &fakeText{enabled: map[string]bool{"a": true, "b": true}, contents: map[string]string{}, etags: map[string]string{}, mod: map[string]int64{}}
	for _, b := range []string{"a", "b", "c"} {
		for i := 0; i < 1500; i++ {
			o := storage.ObjectInfo{Bucket: b, Key: fmt.Sprintf("%s/%04d", []string{"x", "y"}[i%2], i), Size: int64(i), ETag: fmt.Sprint(i)}
			l.fakeLister[b] = append(l.fakeLister[b], o)
			var c strings.Builder
			for k := 0; k < 3; k++ {
				c.WriteString(words[r.IntN(len(words))] + " ")
			}
			ft.contents[b+"/"+o.Key] = c.String()
			ft.mod[b+"/"+o.Key] = int64(r.IntN(50))
			ft.etags[b+"/"+o.Key] = o.ETag
			if i%97 == 0 {
				ft.etags[b+"/"+o.Key] = "stale"
			}
		}
		sort.Slice(l.fakeLister[b], func(i, j int) bool { return l.fakeLister[b][i].Key < l.fakeLister[b][j].Key })
	}
	readable := func(b, k string) bool { return !strings.HasSuffix(k, "7") }
	queries := []string{
		"text:invoice",
		"text:invoice AND size<700",
		"text:請求書 text:見積 key^x/",
		"text:red OR size<10",
		"NOT text:total",
		"key^y/ AND NOT text:invoice",
		"(text:invoice OR text:red) AND size>1000",
		"size>=1400 text:請求書",
	}
	for _, src := range queries {
		q, err := Parse(src)
		if err != nil {
			t.Fatal(err)
		}
		type hit struct {
			b string
			m TextMatch
		}
		var want []hit
		for _, b := range []string{"a", "b"} {
			for _, o := range l.fakeLister[b] {
				if !readable(b, o.Key) {
					continue
				}
				e := &env{now: now, text: func(c *cond) bool {
					bk := b + "/" + o.Key
					return strings.Contains(ft.contents[bk], c.val) && ft.etags[bk] == o.ETag
				}}
				if q.root.match(o, e) {
					m := TextMatch{Key: o.Key, Modified: ft.mod[b+"/"+o.Key]}
					if d := q.driver(); d != nil {
						m.Rank, m.Boundary = fakeRank(ft.contents[b+"/"+o.Key], d.val)
					}
					want = append(want, hit{b, m})
				}
			}
		}
		for _, sortBy := range []string{"key", ""} {
			ws := append([]hit(nil), want...)
			if sortBy == "" && q.driver() != nil {
				sort.SliceStable(ws, func(i, j int) bool { return relLess(ws[i].m, ws[j].m, ws[i].b, ws[j].b) })
			}
			var wantKeys []string
			for _, w := range ws {
				wantKeys = append(wantKeys, w.b+"/"+w.m.Key)
			}
			runPaged(t, src, l, q, ft, readable, sortBy, wantKeys)
		}
	}
}

func runPaged(t *testing.T, src string, l Lister, q *Query, ft *fakeText, readable func(b, k string) bool, sortBy string, want []string) {
	t.Helper()
	{
		var got []string
		after := ""
		for pages := 0; ; pages++ {
			res, err := Run(context.Background(), l, q, Options{Buckets: []string{"a", "b", "c"}, Limit: 137, After: after, Now: now, Text: ft, Readable: readable, Sort: sortBy, Snippets: true})
			if err != nil {
				t.Fatal(err)
			}
			for _, o := range res.Objects {
				got = append(got, o.Bucket+"/"+o.Key)
				if q.driver() != nil && len(res.TextFields[o.Bucket+"/"+o.Key]) == 0 {
					t.Fatalf("%s: %s has no text fields", src, o.Key)
				}
				if q.driver() != nil && len(res.Snippets[o.Bucket+"/"+o.Key]) != 1 {
					t.Fatalf("%s: %s has no snippet", src, o.Key)
				}
			}
			if res.Relevance != (sortBy == "" && q.driver() != nil) {
				t.Fatalf("%s sort %q: relevance %v", src, sortBy, res.Relevance)
			}
			if !res.Truncated {
				break
			}
			after = res.Next
			if pages > 100 {
				t.Fatal("too many pages")
			}
		}
		if !slices.Equal(got, want) {
			t.Fatalf("%s sort %q: got %d matches, want %d\n got %v\nwant %v", src, sortBy, len(got), len(want), got[:min(8, len(got))], want[:min(8, len(want))])
		}
	}
}

func TestRunTextErrors(t *testing.T) {
	l := statLister{fakeLister{"a": nil}}
	q, _ := Parse("text:invoice")
	if _, err := Run(context.Background(), l, q, Options{Buckets: []string{"a"}}); !errors.Is(err, ErrNoTextSearch) {
		t.Fatalf("no source: %v", err)
	}
	ft := &fakeText{enabled: map[string]bool{}}
	if _, err := Run(context.Background(), l, q, Options{Buckets: []string{"a"}, Text: ft}); !errors.Is(err, ErrTextNotEnabled) {
		t.Fatalf("not enabled: %v", err)
	}
	// Queries without text: terms never ask the source.
	q, _ = Parse("size>1")
	if _, err := Run(context.Background(), l, q, Options{Buckets: []string{"a"}, Text: ft}); err != nil || ft.calls != 0 {
		t.Fatalf("metadata query: %v, %d calls", err, ft.calls)
	}
}

// errLister fails to stat some keys (a drive or quorum failure) unless
// onlyMissing, and reports x/0004 as removed.
type errLister struct {
	statLister
	onlyMissing bool
}

func (e errLister) StatObject(ctx context.Context, bucket, key, v string) (storage.ObjectInfo, error) {
	if key == "x/0002" && !e.onlyMissing {
		return storage.ObjectInfo{}, errors.New("read quorum not reached")
	}
	if key == "x/0004" {
		return storage.ObjectInfo{}, storage.ErrObjectNotFound
	}
	return e.statLister.StatObject(ctx, bucket, key, v)
}

// A storage failure while looking a candidate up fails the search instead
// of returning a result that looks complete; a missing object is skipped.
func TestRunTextStatErrors(t *testing.T) {
	l := statLister{fakeLister{}}
	ft := &fakeText{enabled: map[string]bool{"a": true}, contents: map[string]string{}, etags: map[string]string{}}
	for i := 0; i < 6; i++ {
		o := storage.ObjectInfo{Bucket: "a", Key: fmt.Sprintf("x/%04d", i), ETag: "e"}
		l.fakeLister["a"] = append(l.fakeLister["a"], o)
		ft.contents["a/"+o.Key], ft.etags["a/"+o.Key] = "invoice", "e"
	}
	q, _ := Parse("text:invoice")
	if _, err := Run(context.Background(), errLister{l, false}, q, Options{Buckets: []string{"a"}, Text: ft}); err == nil || !strings.Contains(err.Error(), "quorum") {
		t.Fatalf("stat failure: %v", err)
	}
	res, err := Run(context.Background(), errLister{l, true}, q, Options{Buckets: []string{"a"}, Text: ft})
	if err != nil || len(res.Objects) != 5 {
		t.Fatalf("a removed candidate: %d %v", len(res.Objects), err)
	}
}

// A search in relevance order stops at MaxScan also when no candidate
// matches the other conditions, and its cursor goes on from there.
func TestRunTextRelevanceMaxScan(t *testing.T) {
	l := statLister{fakeLister{}}
	ft := &fakeText{enabled: map[string]bool{"a": true, "b": true}, contents: map[string]string{}, etags: map[string]string{}}
	var want []string
	for _, b := range []string{"a", "b"} {
		for i := 0; i < 300; i++ {
			o := storage.ObjectInfo{Bucket: b, Key: fmt.Sprintf("x/%04d", i), ETag: "e", Size: 1}
			if i%140 == 139 {
				o.Size = 100
				want = append(want, b+"/"+o.Key)
			}
			l.fakeLister[b] = append(l.fakeLister[b], o)
			ft.contents[b+"/"+o.Key], ft.etags[b+"/"+o.Key] = "invoice", "e"
		}
	}
	for _, maxScan := range []int{1, 50, 299, 600, 1000} {
		q, _ := Parse("text:invoice size>10")
		var got []string
		after, scanned, pages := "", 0, 0
		for {
			res, err := Run(context.Background(), l, q, Options{Buckets: []string{"a", "b"}, Text: ft, MaxScan: maxScan, After: after, Now: now})
			if err != nil {
				t.Fatal(err)
			}
			if !res.Relevance || res.Scanned > maxScan {
				t.Fatalf("MaxScan %d: scanned %d, relevance %v", maxScan, res.Scanned, res.Relevance)
			}
			for _, o := range res.Objects {
				got = append(got, o.Bucket+"/"+o.Key)
			}
			scanned += res.Scanned
			if pages++; pages > 700 {
				t.Fatalf("MaxScan %d: no end", maxScan)
			}
			if !res.Truncated {
				break
			}
			if after = res.Next; after == "" {
				t.Fatalf("MaxScan %d: truncated without a cursor", maxScan)
			}
		}
		slices.Sort(got)
		if !slices.Equal(got, want) || scanned != 600 {
			t.Fatalf("MaxScan %d: %v after scanning %d", maxScan, got, scanned)
		}
	}
}
