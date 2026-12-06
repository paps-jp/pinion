// SPDX-License-Identifier: MIT OR Apache-2.0

package index

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/paps-jp/pinion/plugins/search-text/extract"
	"github.com/paps-jp/pinion/plugins/search-text/ngram"
)

// naive is the reference: it keeps every object and, for a search, reads
// them all.
type naive struct {
	objs map[string]Item
}

func (n *naive) apply(items []Item) {
	for _, it := range items {
		if it.Removed {
			delete(n.objs, it.Key)
			continue
		}
		n.objs[it.Key] = it
	}
}

// search finds the objects whose extracted text holds every token of the
// term, and the lightest of the heaviest fields of those tokens.
func (n *naive) search(term string, toks []ngram.Token) []Match {
	var out []Match
	for k, it := range n.objs {
		if it.Skipped != "" {
			continue
		}
		texts, err := extract.Extract(it.ContentType, it.Key, it.Body)
		if err != nil {
			continue
		}
		best := map[ngram.Token]uint8{}
		seen := map[ngram.Token]bool{}
		for _, t := range texts {
			ngram.Tokens(t.S, func(tok ngram.Token) {
				seen[tok] = true
				best[tok] = max(best[tok], uint8(t.Field))
			})
		}
		field, ok := uint8(255), true
		for _, t := range toks {
			if !seen[t] {
				ok = false
				break
			}
			field = min(field, best[t])
		}
		if ok {
			out = append(out, Match{Key: k, VersionID: it.VersionID, ETag: it.ETag, Field: extract.Field(field), Modified: it.Modified})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// verified keeps the N-gram matches whose text holds the term, with the
// heaviest such field and the boundary flag, ordered by relevance.
func (n *naive) verified(term string, ms []Match) []Match {
	sq := ngram.Squeeze(term)
	var out []Match
	for _, m := range ms {
		it := n.objs[m.Key]
		texts, _ := extract.Extract(it.ContentType, it.Key, it.Body)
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
			m.Verified, m.Modified = true, it.Modified
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return better(&out[i], &out[j]) })
	return out
}

var words = []string{"請求書", "見積書", "東京都", "大阪", "山田花子", "invoice", "total", "red", "apple", "2026年", "カタカナ", "ｶﾀｶﾅ", "データ", "検索", "pinion"}

func randDoc(r *rand.Rand) (string, string) {
	var b strings.Builder
	n := 1 + r.IntN(12)
	for i := 0; i < n; i++ {
		b.WriteString(words[r.IntN(len(words))])
		switch r.IntN(4) {
		case 0:
			b.WriteString(" ")
		case 1:
			b.WriteString("、")
		case 2:
			b.WriteString("\n")
		}
	}
	text := b.String()
	switch r.IntN(4) {
	case 0:
		return "text/html", "<html><head><title>" + words[r.IntN(len(words))] + "</title></head><body><h1>" + words[r.IntN(len(words))] + "</h1><p>" + text + "</p><img alt=\"" + words[r.IntN(len(words))] + "\"></body></html>"
	case 1:
		return "text/markdown", "# " + words[r.IntN(len(words))] + "\n\n" + text
	case 2:
		return "application/json", fmt.Sprintf(`{"title": %q, "body": %q}`, words[r.IntN(len(words))], text)
	}
	return "text/plain", text
}

func randTerm(r *rand.Rand) string {
	w := words[r.IntN(len(words))]
	rs := []rune(w)
	switch r.IntN(4) {
	case 0: // a piece of a word
		if len(rs) > 2 {
			i := r.IntN(len(rs) - 1)
			j := i + 2 + r.IntN(len(rs)-i-1)
			return string(rs[i:min(j, len(rs))])
		}
	case 1: // two words
		return w + " " + words[r.IntN(len(words))]
	case 2: // two words run together
		return w + words[r.IntN(len(words))]
	}
	return w
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func newStore(t testing.TB, dir string, c *clock) *Store {
	s, err := Open(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.Now = c.now
	return s
}

// TestMatchesNaive runs random writes, removals, merges, day changes and
// reopenings, and compares every search with the naive implementation.
func TestMatchesNaive(t *testing.T) {
	old := mergeAt
	mergeAt = 4
	defer func() { mergeAt = old }()
	for seed := uint64(1); seed <= 4; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			r := rand.New(rand.NewPCG(seed, 99))
			dir := t.TempDir()
			c := &clock{t: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}
			s := newStore(t, dir, c)
			defer func() { s.Close() }()
			ref := &naive{objs: map[string]Item{}}
			version := 0
			for step := 0; step < 120; step++ {
				var items []Item
				for k := 0; k < 1+r.IntN(20); k++ {
					key := fmt.Sprintf("doc/%03d.txt", r.IntN(80))
					version++
					it := Item{Key: key, VersionID: fmt.Sprint(version), ETag: fmt.Sprintf("e%d", version), Modified: int64(version), Size: 1}
					switch r.IntN(10) {
					case 0, 1:
						it.Removed = true
					case 2:
						it.Skipped = "too-large"
					default:
						it.ContentType, it.Body = randDocBody(r)
					}
					items = append(items, it)
				}
				b, err := s.Bucket("bk", true)
				if err != nil {
					t.Fatal(err)
				}
				if err := b.Apply(items, nil); err != nil {
					t.Fatal(err)
				}
				ref.apply(items)
				switch r.IntN(10) {
				case 0:
					c.add(24 * time.Hour)
				case 1:
					if err := b.MergeNow(); err != nil {
						t.Fatal(err)
					}
				case 2: // reopen, as after a restart
					s.Close()
					s = newStore(t, dir, c)
				}
				b, _ = s.Bucket("bk", true)
				for q := 0; q < 6; q++ {
					term := randTerm(r)
					toks := ngram.Query(term)
					if len(toks) == 0 {
						continue
					}
					got, err := b.Search(term)
					if err != nil {
						t.Fatal(err)
					}
					want := ref.search(term, toks)
					if !slices.Equal(got, want) {
						t.Fatalf("step %d, term %q:\n got %v\nwant %v", step, term, got, want)
					}
					// Every token of the term finds the same objects and fields.
					all, err := b.search(query{own: ngram.QueryAll(term), same: true}, ngram.Squeeze(term), SearchOptions{})
					if err != nil {
						t.Fatal(err)
					}
					if !slices.Equal(all, got) {
						t.Fatalf("term %q: reduced tokens %v, all tokens %v", term, got, all)
					}
					// Checked against the text, by relevance.
					vgot, err := b.SearchWith(term, SearchOptions{Verify: true, Relevance: true})
					if err != nil {
						t.Fatal(err)
					}
					if vwant := ref.verified(term, want); !slices.Equal(vgot, vwant) {
						t.Fatalf("step %d, term %q, verified:\n got %v\nwant %v", step, term, vgot, vwant)
					}
				}
				st := b.Status()
				var docs, skipped int64
				for _, it := range ref.objs {
					if it.Skipped != "" {
						skipped++
					} else if _, err := extract.Extract(it.ContentType, it.Key, it.Body); err == nil {
						docs++
					}
				}
				if st.Objects != docs || st.Skipped["too-large"] != skipped {
					t.Fatalf("step %d: status %+v, want %d objects and %d skipped", step, st, docs, skipped)
				}
			}
			b, _ := s.Bucket("bk", true)
			if n := b.Status().Segments; n > 40 {
				t.Fatalf("%d segments after 120 writes: merges did not run", n)
			}
		})
	}
}

func randDocBody(r *rand.Rand) (string, []byte) {
	ct, body := randDoc(r)
	return ct, []byte(body)
}

// Big segments span several blocks and token groups.
func TestLargeSegment(t *testing.T) {
	r := rand.New(rand.NewPCG(7, 7))
	c := &clock{t: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
	s := newStore(t, t.TempDir(), c)
	defer s.Close()
	ref := &naive{objs: map[string]Item{}}
	var items []Item
	for i := 0; i < 3000; i++ {
		var b strings.Builder
		for k := 0; k < 60; k++ {
			b.WriteRune(rune(0x4E00 + r.IntN(400)))
			if r.IntN(8) == 0 {
				b.WriteString(fmt.Sprintf(" w%d ", r.IntN(5000)))
			}
		}
		items = append(items, Item{Key: fmt.Sprintf("k%05d", i), ETag: fmt.Sprint(i), ContentType: "text/plain", Body: []byte(b.String())})
	}
	b, _ := s.Bucket("big", true)
	if err := b.Apply(items, nil); err != nil {
		t.Fatal(err)
	}
	ref.apply(items)
	seg := b.segs[0]
	if len(seg.blocks) < 3 || len(seg.groups) < 3 {
		t.Fatalf("want several blocks and groups, got %d and %d", len(seg.blocks), len(seg.groups))
	}
	for q := 0; q < 300; q++ {
		var term string
		if q%3 == 0 {
			term = fmt.Sprintf("w%d", r.IntN(5000))
		} else {
			term = string([]rune{rune(0x4E00 + r.IntN(400)), rune(0x4E00 + r.IntN(400))})
		}
		got, err := b.Search(term)
		if err != nil {
			t.Fatal(err)
		}
		if want := ref.search(term, ngram.Query(term)); !slices.Equal(got, want) {
			t.Fatalf("term %q: got %d, want %d matches", term, len(got), len(want))
		}
	}
}

func TestBackfillAndRestart(t *testing.T) {
	dir := t.TempDir()
	c := &clock{t: time.Now()}
	s := newStore(t, dir, c)
	b, _ := s.Bucket("bk", true)
	if err := b.Apply([]Item{{Key: "a.txt", ContentType: "text/plain", Body: []byte("請求書")}}, &Backfill{After: "a.txt"}); err != nil {
		t.Fatal(err)
	}
	if err := b.Apply(nil, &Backfill{After: "z.txt", Done: true}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	// Leftovers of a crash: a half-written segment and a manifest draft.
	os.WriteFile(filepath.Join(dir, "b-bk", "seg-00000000000000ff.ngp.tmp"), []byte("partial"), 0o600)
	os.WriteFile(filepath.Join(dir, "b-bk", "seg-00000000000000fe.ngp"), []byte("unlisted"), 0o600)
	s = newStore(t, dir, c)
	defer s.Close()
	b, _ = s.Bucket("bk", false)
	st := b.Status()
	if !st.BackfillDone || st.BackfillAfter != "z.txt" || st.Objects != 1 {
		t.Fatalf("status after restart: %+v", st)
	}
	ents, _ := os.ReadDir(filepath.Join(dir, "b-bk"))
	if len(ents) != 2 { // manifest.json and one segment
		t.Fatalf("leftovers not removed: %v", ents)
	}
	if ms, _ := b.Search("請求書"); len(ms) != 1 {
		t.Fatalf("search after restart: %v", ms)
	}
}

// A damaged segment makes the bucket start over, so Pinion sends the
// objects again.
func TestDamagedSegment(t *testing.T) {
	dir := t.TempDir()
	c := &clock{t: time.Now()}
	s := newStore(t, dir, c)
	b, _ := s.Bucket("bk", true)
	var items []Item
	for i := 0; i < 50; i++ {
		items = append(items, Item{Key: fmt.Sprintf("k%d", i), ContentType: "text/plain", Body: []byte(strings.Repeat("請求書と見積書 ", 50))})
	}
	if err := b.Apply(items, &Backfill{After: "k9", Done: true}); err != nil {
		t.Fatal(err)
	}
	path := b.segs[0].path
	s.Close()
	raw, _ := os.ReadFile(path)
	raw[len(raw)/2] ^= 0xFF
	os.WriteFile(path, raw, 0o600)
	s = newStore(t, dir, c)
	defer s.Close()
	b, _ = s.Bucket("bk", false)
	ms, err := b.Search("請求書")
	if err == nil && len(ms) > 0 {
		t.Fatalf("a damaged segment answered: %d matches", len(ms))
	}
	// Opening or searching resets the bucket.
	deadline := time.Now().Add(5 * time.Second)
	for {
		st := b.Status()
		if !st.BackfillDone && st.Objects == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("not reset: %+v", st)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestDrop(t *testing.T) {
	dir := t.TempDir()
	s := newStore(t, dir, &clock{t: time.Now()})
	defer s.Close()
	b, _ := s.Bucket("bk", true)
	b.Apply([]Item{{Key: "a", ContentType: "text/plain", Body: []byte("abc def")}}, nil)
	if got := s.Names(); !slices.Equal(got, []string{"bk"}) {
		t.Fatalf("names %v", got)
	}
	if err := s.Drop("bk"); err != nil {
		t.Fatal(err)
	}
	if got := s.Names(); len(got) != 0 {
		t.Fatalf("names after drop %v", got)
	}
	if b, _ := s.Bucket("bk", false); b != nil {
		t.Fatal("dropped bucket still there")
	}
}

func FuzzSegment(f *testing.F) {
	dir := f.TempDir()
	path := filepath.Join(dir, "seed.ngp")
	docs, rows := build([]Item{{Key: "a", ContentType: "text/plain", Body: []byte("請求書 invoice total")}, {Key: "b", Removed: true}}, ApplyOptions{})
	key := bytes.Repeat([]byte{7}, KeySize)
	for _, k := range [][]byte{nil, key} {
		if err := writeSegment(path, docs, rows, k); err != nil {
			f.Fatal(err)
		}
		seed, _ := os.ReadFile(path)
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		for _, k := range [][]byte{nil, key} {
			s, err := readSegment("fuzz", bytes.NewReader(data), int64(len(data)), k)
			if err != nil {
				continue
			}
			for _, term := range []string{"請求書", "invoice total", "zz"} {
				s.match(ngram.Query(term))
			}
			it := newRowIter(s)
			for n := 0; it.valid && n < 1<<20; n++ {
				it.next()
			}
			s.close()
			forgetCaches(s)
		}
	})
}
