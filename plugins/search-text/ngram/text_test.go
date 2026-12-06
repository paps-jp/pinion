// SPDX-License-Identifier: MIT OR Apache-2.0

package ngram

import (
	"math/rand/v2"
	"strings"
	"testing"
)

func TestFind(t *testing.T) {
	for _, c := range []struct {
		text, term string
		n          int
		boundary   bool
	}{
		{"今月の請求書です", "請求書", 1, false},
		{"請求書、見積書", "請求書", 1, true},
		{"山田花子さん", "山田 花子", 1, false},
		{"red, apple pie", "red apple", 1, true},
		{"redapple", "red apple", 0, false},
		{"Invoice TOTAL: 3", "invoice total", 1, true},
		{"invoices", "invoice", 1, false},
		{"ｾｲｷｭｳ ｼｮ", "せいきゅう", 1, true},
		{"カタカナとｶﾀｶﾅ", "かたかな", 2, false},
		{"東京 都", "東京都", 1, true}, // the separator between CJK characters is dropped
		{"no match here", "請求", 0, false},
	} {
		a := Analyze(c.text)
		hits := a.Find(Squeeze(c.term), 0)
		if len(hits) != c.n || c.n > 0 && hits[0].Boundary != c.boundary {
			t.Errorf("Find(%q in %q) = %+v, want %d hits, boundary %v", c.term, c.text, hits, c.n, c.boundary)
		}
	}
}

func TestSnippet(t *testing.T) {
	text := strings.Repeat("あ", 50) + "請求書" + strings.Repeat("い", 10) + "\n\n請求書" + strings.Repeat("う", 60)
	a := Analyze(text)
	hits := a.Find(Squeeze("請求書"), 0)
	parts := a.Snippet(hits, 0, 20)
	var b strings.Builder
	nHit := 0
	for _, p := range parts {
		if p.Hit {
			b.WriteString("[" + p.Text + "]")
			nHit++
		} else {
			b.WriteString(p.Text)
		}
	}
	want := "…" + strings.Repeat("あ", 20) + "[請求書]" + strings.Repeat("い", 10) + " [請求書]" + strings.Repeat("う", 5) + "…"
	if b.String() != want || nHit != 2 {
		t.Fatalf("snippet\n got %q\nwant %q", b.String(), want)
	}
	// Half-width katakana: the hit covers the original characters.
	a = Analyze("xx ｾｲｷｭｳ yy")
	hits = a.Find(Squeeze("せいきゅう"), 0)
	parts = a.Snippet(hits, 0, 10)
	if len(parts) != 3 || parts[1].Text != "ｾｲｷｭｳ" || !parts[1].Hit {
		t.Fatalf("half-width: %+v", parts)
	}
}

// A term cut from a text (whole words) is always found in it.
func TestFindNoFalseNegatives(t *testing.T) {
	r := rand.New(rand.NewPCG(8, 9))
	for k := 0; k < 3000; k++ {
		doc := randText(r, 40)
		rs := []rune(doc)
		i := r.IntN(len(rs))
		j := min(len(rs), i+2+r.IntN(6))
		term := string(rs[i:j])
		if Squeeze(term) == "" || !wholeWords(rs, i, j) {
			continue
		}
		if len(Analyze(doc).Find(Squeeze(term), 1)) == 0 {
			t.Fatalf("%q holds %q but Find misses it", doc, term)
		}
	}
}

func FuzzAnalyze(f *testing.F) {
	for _, s := range []string{"請求書 red, apple", "ｶﾞｷﾞ゙", "áb", "\n\n x \n"} {
		f.Add(s, "a b")
	}
	f.Fuzz(func(t *testing.T, text, term string) {
		a := Analyze(text)
		n := len([]rune(text))
		hits := a.Find(Squeeze(term), 0)
		for i, h := range hits {
			if h.Start < 0 || h.End > n || h.Start >= h.End {
				t.Fatalf("hit %+v out of %d characters", h, n)
			}
			a.Snippet(hits, i, 5)
		}
	})
}
