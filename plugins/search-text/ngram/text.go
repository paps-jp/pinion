// SPDX-License-Identifier: MIT OR Apache-2.0

package ngram

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Checking a match against the text (stage 2): the N-grams of a document
// can all be present while the term is not, because N-grams do not keep
// positions. A term is in a text when its squeezed form is a substring of
// the text's squeezed form. Squeezing normalizes (as Normalize) and then
// drops separators, except one space between two word characters: the
// term "山田 花子" is in "山田花子", "red apple" is in "red, apple" but not
// in "redapple".

// Analyzed is a normalized and squeezed text with the positions needed to
// find terms and cut snippets from the original.
type Analyzed struct {
	orig  []rune // the original text
	norm  []rune // Normalize(orig)
	nOrig []int  // norm index -> orig index of its first character
	sq    string // the squeezed text
	sqPos []int  // byte offset in sq -> norm index (only at rune starts)
}

// normalize is Normalize; with withPos it also returns, for every output
// character, the index of the original character it comes from.
func normalize(rs []rune, withPos bool) ([]rune, []int) {
	out := make([]rune, 0, len(rs))
	var pos []int
	if withPos {
		pos = make([]int, 0, len(rs))
	}
	for i, r := range rs {
		switch {
		case r >= 0xFF01 && r <= 0xFF5E:
			r -= 0xFEE0
		case r == 0x3000:
			r = ' '
		case r >= 0xFF66 && r <= 0xFF9D:
			r = halfKana[r-0xFF66]
		case r == 0xFF9E || r == 0x309B:
			r = 0x3099
		case r == 0xFF9F || r == 0x309C:
			r = 0x309A
		}
		if (r == 0x3099 || r == 0x309A) && len(out) > 0 {
			if v := voiced(out[len(out)-1], r == 0x309A); v != 0 {
				out[len(out)-1] = v
				continue
			}
		}
		if r == longVowel {
			continue // dropped: ラーメン is らめん, as ラメン
		}
		r = unicode.ToLower(r)
		if r >= 0x30A1 && r <= 0x30F6 || r == 0x30FD || r == 0x30FE {
			r -= 0x60
		}
		switch {
		case r == '\n' || r == '\r' || r == '\v' || r == '\f' || r == 0x2028 || r == 0x2029:
			if len(out) > 0 && out[len(out)-1] != hardSep {
				if out[len(out)-1] == softSep {
					out[len(out)-1] = hardSep
				} else {
					out = append(out, hardSep)
					if withPos {
						pos = append(pos, i)
					}
				}
			}
		case unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r):
			out = append(out, r)
			if withPos {
				pos = append(pos, i)
			}
		default:
			if len(out) > 0 && out[len(out)-1] != softSep && out[len(out)-1] != hardSep {
				out = append(out, softSep)
				if withPos {
					pos = append(pos, i)
				}
			}
		}
	}
	return out, pos
}

func isSep(r rune) bool { return r == softSep || r == hardSep }

// wordAt reports whether norm[i] is a word character (marks follow the
// character before them).
func wordAt(norm []rune, i int) bool {
	for i >= 0 && unicode.IsMark(norm[i]) {
		i--
	}
	return i >= 0 && isWordRune(norm[i])
}

// Analyze prepares a text for Find.
func Analyze(text string) *Analyzed {
	a := &Analyzed{orig: []rune(text)}
	a.norm, a.nOrig = normalize(a.orig, true)
	var b strings.Builder
	b.Grow(len(text))
	for i, r := range a.norm {
		if isSep(r) {
			// Keep one space between two word characters.
			if i > 0 && i+1 < len(a.norm) && !isSep(a.norm[i-1]) && !isSep(a.norm[i+1]) && wordAt(a.norm, i-1) && wordAt(a.norm, i+1) {
				a.sqPos = append(a.sqPos, i)
				b.WriteByte(' ')
			}
			continue
		}
		for k := 0; k < utf8.RuneLen(r); k++ {
			a.sqPos = append(a.sqPos, i)
		}
		b.WriteRune(r)
	}
	a.sq = b.String()
	return a
}

// Squeeze returns the squeezed form of a term ("" when it has no letters
// or digits).
func Squeeze(term string) string { return Analyze(term).sq }

// Hit is an occurrence of a term in a text, in original character indices
// [Start, End).
type Hit struct {
	Start, End int
	// Boundary: the occurrence does not cut a word: before and after it is
	// a separator, the edge of the text, or (for a word character) a
	// character of another kind. Between two CJK characters, which have no
	// visible word boundary, it is not one.
	Boundary bool
}

// Find returns the occurrences of a squeezed term (at most max; 0 for
// all).
func (a *Analyzed) Find(sqTerm string, max int) []Hit {
	if sqTerm == "" {
		return nil
	}
	var out []Hit
	for from := 0; from < len(a.sq); {
		k := strings.Index(a.sq[from:], sqTerm)
		if k < 0 {
			break
		}
		s := from + k
		e := s + len(sqTerm) // exclusive, in sq bytes
		ns, ne := a.sqPos[s], a.sqPos[e-1]
		h := Hit{Start: a.nOrig[ns], End: a.origEnd(ne), Boundary: a.edge(ns, -1) && a.edge(ne, +1)}
		out = append(out, h)
		if max > 0 && len(out) == max {
			break
		}
		_, w := utf8.DecodeRuneInString(a.sq[s:])
		from = s + w
	}
	return out
}

// origEnd returns the original index just after normalized character i.
func (a *Analyzed) origEnd(i int) int {
	if i+1 < len(a.nOrig) {
		return a.nOrig[i+1]
	}
	return len(a.orig)
}

// edge reports whether the text next to normalized character i (before it
// for dir -1, after it for +1) does not continue the same word.
func (a *Analyzed) edge(i, dir int) bool {
	j := i + dir
	if dir > 0 {
		for j < len(a.norm) && unicode.IsMark(a.norm[j]) {
			j++
		}
	}
	if j < 0 || j >= len(a.norm) || isSep(a.norm[j]) {
		return true
	}
	if !wordAt(a.norm, i) {
		return false // a CJK (or other unspaced) character next to more text
	}
	return !wordAt(a.norm, j)
}

// Part is a piece of a snippet; Hit marks the term.
type Part struct {
	Text string
	Hit  bool
}

// Snippet cuts the text around hit, about context characters on each side,
// with "…" where the text goes on; other hits inside the window are marked
// too.
func (a *Analyzed) Snippet(hits []Hit, first int, context int) []Part {
	if first >= len(hits) {
		return nil
	}
	h := hits[first]
	from, to := max(0, h.Start-context), min(len(a.orig), h.End+context)
	var parts []Part
	add := func(rs []rune, hit bool) {
		s := strings.Join(strings.Fields(string(rs)), " ") // one line, single spaces
		if !hit && len(rs) > 0 && unicode.IsSpace(rs[0]) && s != "" {
			s = " " + s
		}
		if !hit && len(rs) > 0 && unicode.IsSpace(rs[len(rs)-1]) && s != "" {
			s += " "
		}
		if s == "" {
			return
		}
		parts = append(parts, Part{s, hit})
	}
	if from > 0 {
		parts = append(parts, Part{Text: "…"})
	}
	at := from
	for _, x := range hits {
		if x.End <= at || x.Start >= to {
			continue
		}
		s := max(x.Start, at)
		add(a.orig[at:s], false)
		e := min(x.End, to)
		add(a.orig[s:e], true)
		at = e
	}
	add(a.orig[at:to], false)
	if to < len(a.orig) {
		parts = append(parts, Part{Text: "…"})
	}
	return parts
}
