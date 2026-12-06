// SPDX-License-Identifier: MIT OR Apache-2.0

package ngram

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

func TestNormalize(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"Ｈｅｌｌｏ　Ｗｏｒｌｄ", "hello world"},
		{"ｶﾞｷﾞｸﾞ ﾊﾟﾋﾟ", "がぎぐ ぱぴ"},
		{"カタカナ", "かたかな"},
		{"が", "が"},
		{"ヴ", "ゔ"},
		{"請求書、2026年！", "請求書\x1e2026年\x1e"},
		{"東京・都 / 府", "東京 都 府"},
		{"東京、\n都", "東京\x1f都"},
		{"a\nb", "a\nb"},
		{"a \n b", "a\nb"},
		{"  lead", "lead"},
		{"ラーメン", "らめん"},
		{"ﾗｰﾒﾝ", "らめん"},
		{"コーヒー、ラーメン", "こひ\x1eらめん"},
	} {
		if got := string(Normalize(c.in)); got != c.want {
			t.Errorf("Normalize(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestQueryShort(t *testing.T) {
	for _, term := range []string{"", "東", "a", "!!"} {
		if q := Query(term); len(q) != 0 {
			t.Errorf("Query(%q) = %v, want none", term, q)
		}
	}
	for _, term := range []string{"東京", "ab", "a b", "請求書", "invoice total", "2026年"} {
		if q := Query(term); len(q) == 0 {
			t.Errorf("Query(%q) is empty", term)
		}
	}
	// A separator between CJK characters is crossed, as the check against
	// the text drops it: "東 京" is 東京, and "山田 花子" in a text is found
	// by 山田花子 (and the other way round).
	if fmt.Sprint(Query("東 京")) != fmt.Sprint(Query("東京")) {
		t.Errorf("Query(東 京) = %v, Query(東京) = %v", Query("東 京"), Query("東京"))
	}
	for _, c := range []struct{ text, term string }{
		{"山田 花子の写真", "山田花子"}, {"山田花子の写真", "山田 花子"}, {"品番・AB-1", "品番ab"}, {"東京\n大阪", "京大"},
		{"東京-都庁", "京都"}, {"東京／都庁", "京都"}, {"東京...\n都庁", "京都"},
	} {
		toks := All(c.text)
		for _, tk := range Query(c.term) {
			if !toks[tk] {
				t.Errorf("%q lacks a token of %q", c.text, c.term)
			}
		}
		if len(Analyze(c.text).Find(Squeeze(c.term), 0)) == 0 {
			t.Errorf("the check does not find %q in %q", c.term, c.text)
		}
	}
	// Other punctuation keeps unspaced text apart: the end of one word and
	// the start of the next do not make a term, in the N-grams or the check.
	for _, c := range []struct{ text, term string }{
		{"ゴジラ、メンバー", "ラメン"}, {"東京「都庁」", "京都"}, {"品番、AB-1", "品番ab"}, {"東京\n#都庁", "京都"},
	} {
		toks := All(c.text)
		if has(toks, Query(c.term)) {
			t.Errorf("%q holds the tokens of %q", c.text, c.term)
		}
		if len(Analyze(c.text).Find(Squeeze(c.term), 0)) != 0 {
			t.Errorf("the check finds %q in %q", c.term, c.text)
		}
	}
	// Between two words any separator is one space: "red apple" is in
	// "red, apple".
	if len(Analyze("red, apple").Find(Squeeze("red apple"), 0)) != 1 {
		t.Error(`"red apple" not found in "red, apple"`)
	}
	// Between two words the space stays: "a b" is not "ab".
	if toks := All("invoice total"); toks[Query("invoicetotal")[0]] {
		t.Error(`"invoice total" holds "invoicetotal"`)
	}
}

// The long vowel mark is dropped: a term finds the text written with or
// without it, and the hit covers the original characters.
func TestLongVowel(t *testing.T) {
	if fmt.Sprint(Query("ラーメン")) != fmt.Sprint(Query("ラメン")) {
		t.Errorf("Query(ラーメン) = %v, Query(ラメン) = %v", Query("ラーメン"), Query("ラメン"))
	}
	for _, c := range []struct{ text, term string }{
		{"東京のラーメン店", "ラメン"}, {"東京のラメン店", "ラーメン"}, {"ｺｰﾋｰを飲む", "コーヒー"}, {"コーヒーを飲む", "こひ"},
	} {
		toks := All(c.text)
		for _, tk := range Query(c.term) {
			if !toks[tk] {
				t.Errorf("%q lacks a token of %q", c.text, c.term)
			}
		}
		if len(Analyze(c.text).Find(Squeeze(c.term), 0)) == 0 {
			t.Errorf("the check does not find %q in %q", c.term, c.text)
		}
	}
	a := Analyze("東京のラーメン店")
	if hits := a.Find(Squeeze("ラメン"), 0); len(hits) != 1 || hits[0].Start != 3 || hits[0].End != 7 {
		t.Errorf("hit %+v, want [3, 7) (ラーメン)", hits)
	}
	// A mark alone is nothing.
	if q := Query("ーー"); len(q) != 0 {
		t.Errorf("Query(ーー) = %v", q)
	}
}

func TestQueryReduces(t *testing.T) {
	// A 3-character CJK run needs only its 3-window, a word pair only the
	// pair.
	if n := len(Query("請求書")); n != 1 {
		t.Errorf("請求書: %d tokens, want 1", n)
	}
	if n := len(QueryAll("請求書")); n != 3 {
		t.Errorf("請求書: %d tokens in all, want 3", n)
	}
	if n := len(Query("red apple")); n != 1 {
		t.Errorf("red apple: %d tokens, want 1", n)
	}
	if n := len(Query("東京都庁舎")); n != 3 {
		t.Errorf("東京都庁舎: %d tokens, want 3", n)
	}
}

// has reports whether tokens of a document hold every token of ts.
func has(doc map[Token]bool, ts []Token) bool {
	for _, t := range ts {
		if !doc[t] {
			return false
		}
	}
	return true
}

var alphabet = []string{"東", "京", "都", "庁", "請", "求", "書", "あ", "い", "カ", "ガ", "a", "b", "c", "1", " ", " ", "、", "\n", "Ａ"}

func randText(r *rand.Rand, n int) string {
	var b strings.Builder
	for i := 0; i < n; i++ {
		b.WriteString(alphabet[r.IntN(len(alphabet))])
	}
	return b.String()
}

// The reduced query finds exactly the documents the whole token set finds.
func TestQueryEquivalent(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	docs := make([]map[Token]bool, 300)
	for i := range docs {
		docs[i] = All(randText(r, 40))
	}
	for k := 0; k < 2000; k++ {
		term := randText(r, 2+r.IntN(5))
		q, all := Query(term), QueryAll(term)
		if len(q) == 0 {
			continue
		}
		for _, x := range q {
			if !slices.Contains(all, x) {
				t.Fatalf("Query(%q) has a token QueryAll lacks", term)
			}
		}
		for i, d := range docs {
			if has(d, q) != has(d, all) {
				t.Fatalf("term %q, doc %d: reduced %v, all %v", term, i, has(d, q), has(d, all))
			}
		}
	}
}

// A document that holds a term as it is is always found (no false
// negatives).
func TestNoFalseNegatives(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	for k := 0; k < 3000; k++ {
		doc := randText(r, 30)
		rs := []rune(doc)
		i := r.IntN(len(rs))
		j := min(len(rs), i+2+r.IntN(5))
		term := string(rs[i:j])
		q := Query(term)
		if len(q) == 0 {
			continue
		}
		// The term must stand on its own: whole words at its edges.
		if !wholeWords(rs, i, j) {
			continue
		}
		if !has(All(doc), q) {
			t.Fatalf("doc %q holds %q but is not found", doc, term)
		}
	}
}

// wholeWords reports whether rs[i:j] does not cut a word in two.
func wholeWords(rs []rune, i, j int) bool {
	n := Normalize(string(rs))
	if len(n) != len(rs) {
		return false // normalization merged characters; skip the case
	}
	w := func(k int) bool { return k >= 0 && k < len(n) && isWordRune(n[k]) }
	return !(w(i) && w(i-1)) && !(w(j-1) && w(j))
}

func FuzzQuery(f *testing.F) {
	for _, s := range []string{"請求書", "red apple", "ｶﾞ", "a゙b", "\xff\xfe", "東京 都"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		all := All(s)
		for _, tok := range Query(s) {
			if !all[tok] {
				t.Fatalf("Query(%q) has a token the text does not", s)
			}
		}
	})
}
