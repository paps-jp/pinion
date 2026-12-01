// SPDX-License-Identifier: MIT OR Apache-2.0

// Package ngram normalizes text and cuts it into the tokens of the index,
// the same way for every language and without a dictionary.
//
// Normalization: a subset of NFKC (full-width ASCII, half-width katakana
// and composed voiced marks; the standard library has no full NFKC), lower
// case, katakana to hiragana. Letters, digits and marks are kept; any other
// character separates.
//
// Tokens of a run of kept characters:
//   - windows of 2 and 3 characters that hold at least one character that
//     is not a word character (CJK, kana, Hangul, ...); a window's token is
//     its code points side by side (42 or 63 bits, top bit clear);
//   - words (runs of word characters: Latin, Greek, Cyrillic, digits, ...,
//     cut at 40 characters) and pairs of words next to each other; their
//     tokens are 64-bit hashes with the top bit set.
//
// A document holds a term when it holds every token of the term. Query
// returns the tokens that suffice: a 3-window implies its 2-windows and a
// pair implies its words, so those are left out; the answer is the same.
package ngram

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Token is an index key.
type Token uint64

// IsWord reports whether a token is a word or pair (a hash).
func (t Token) IsWord() bool { return t>>63 == 1 }

// MaxWord is the number of characters of a word that count.
const MaxWord = 40

const (
	softSep = ' '  // between words that stay neighbours
	hardSep = '\n' // ends a line: no pair across it
)

// halfKana maps U+FF66..U+FF9D to katakana.
var halfKana = []rune("ヲァィゥェォャュョッーアイウエオカキクケコサシスセソタチツテトナニヌネノハヒフヘホマミムメモヤユヨラリルレロワン")

// voiced returns the composition of a kana with a voiced (dakuten) or
// semi-voiced (handakuten) mark, or 0.
func voiced(base rune, semi bool) rune {
	h := base
	kata := base >= 0x30A1 && base <= 0x30F6
	if kata {
		h = base - 0x60
	}
	var out rune
	switch {
	case semi && strings.ContainsRune("はひふへほ", h):
		out = h + 2
	case !semi && strings.ContainsRune("かきくけこさしすせそたちつてとはひふへほ", h):
		out = h + 1
	case !semi && h == 'う':
		out = 'ゔ'
	}
	if out == 0 {
		return 0
	}
	if kata {
		return out + 0x60
	}
	return out
}

// Normalize returns the normalized characters of s: kept characters, and
// separators as ' ' (and '\n' for line ends).
func Normalize(s string) []rune {
	out := make([]rune, 0, len(s)/2)
	for _, r := range s {
		switch {
		case r >= 0xFF01 && r <= 0xFF5E: // full-width ASCII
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
		r = unicode.ToLower(r)
		if r >= 0x30A1 && r <= 0x30F6 {
			r -= 0x60 // katakana to hiragana
		} else if r == 0x30FD || r == 0x30FE {
			r -= 0x60
		}
		switch {
		case r == '\n' || r == '\r' || r == '\v' || r == '\f' || r == 0x2028 || r == 0x2029:
			if len(out) > 0 && out[len(out)-1] != hardSep {
				if out[len(out)-1] == softSep {
					out[len(out)-1] = hardSep
				} else {
					out = append(out, hardSep)
				}
			}
		case unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r):
			out = append(out, r)
		default:
			if len(out) > 0 && out[len(out)-1] != softSep && out[len(out)-1] != hardSep {
				out = append(out, softSep)
			}
		}
	}
	return out
}

// isWordRune reports a character of the scripts that separate words with
// spaces (everything below U+2E80 except marks, which follow the
// character before them).
func isWordRune(r rune) bool {
	return r < 0x2E80 && (unicode.IsLetter(r) || unicode.IsDigit(r))
}

func window2(a, b rune) Token    { return Token(uint64(a)<<21 | uint64(b)) }
func window3(a, b, c rune) Token { return Token(uint64(a)<<42 | uint64(b)<<21 | uint64(c)) }

// hashToken is FNV-1a over kind and the UTF-8 of the parts (0 between
// parts), with the top bit set.
func hashToken(kind byte, parts ...[]rune) Token {
	const offset, prime = 14695981039346656037, 1099511628211
	h := uint64(offset)
	add := func(b byte) { h = (h ^ uint64(b)) * prime }
	add(kind)
	var buf [4]byte
	for i, p := range parts {
		if i > 0 {
			add(0)
		}
		for _, r := range p {
			n := utf8.EncodeRune(buf[:], r)
			for _, c := range buf[:n] {
				add(c)
			}
		}
	}
	return Token(h | 1<<63)
}

// emitter receives a token and the tokens it implies (0: none).
type emitter func(t, implied1, implied2 Token)

// scan cuts normalized text into tokens.
func scan(rs []rune, emit emitter) {
	// Character classes: word characters, and marks of a word character.
	isWord := make([]bool, len(rs))
	for i, r := range rs {
		if unicode.IsMark(r) {
			isWord[i] = i > 0 && isWord[i-1]
		} else {
			isWord[i] = isWordRune(r)
		}
	}
	sep := func(i int) bool { return rs[i] == softSep || rs[i] == hardSep }
	// Windows, within each run between separators.
	start := 0
	for i := 0; i <= len(rs); i++ {
		if i < len(rs) && !sep(i) {
			continue
		}
		seg, w := rs[start:i], isWord[start:i]
		for j := 0; j+1 < len(seg); j++ {
			var t2 Token
			if !(w[j] && w[j+1]) {
				t2 = window2(seg[j], seg[j+1])
			}
			if j+2 < len(seg) {
				var next2 Token
				if !(w[j+1] && w[j+2]) {
					next2 = window2(seg[j+1], seg[j+2])
				}
				if !(w[j] && w[j+1] && w[j+2]) {
					emit(window3(seg[j], seg[j+1], seg[j+2]), t2, next2)
				}
			}
			if t2 != 0 {
				emit(t2, 0, 0)
			}
		}
		start = i + 1
	}
	// Words and pairs.
	var prev []rune
	var prevTok Token
	for i := 0; i < len(rs); {
		switch {
		case rs[i] == hardSep:
			prev, prevTok = nil, 0
			i++
		case rs[i] == softSep:
			i++
		case !isWord[i]:
			prev, prevTok = nil, 0 // a CJK character between words
			i++
		default:
			j := i
			for j < len(rs) && isWord[j] && !sep(j) {
				j++
			}
			word := rs[i:j]
			if len(word) > MaxWord {
				word = word[:MaxWord]
			}
			t := hashToken('w', word)
			emit(t, 0, 0)
			if prev != nil {
				emit(hashToken('p', prev, word), prevTok, t)
			}
			prev, prevTok = word, t
			i = j
		}
	}
}

// Tokens calls fn for every token of a text (a token may repeat).
func Tokens(text string, fn func(Token)) {
	scan(Normalize(text), func(t, _, _ Token) { fn(t) })
}

// All returns the distinct tokens of a text.
func All(text string) map[Token]bool {
	out := map[Token]bool{}
	Tokens(text, func(t Token) { out[t] = true })
	return out
}

// MinChars is the number of letters or digits a term needs.
const MinChars = 2

// Query returns the tokens that suffice to find a term (sorted, distinct),
// or nil when the term has none or fewer than MinChars letters or digits
// (for example a single CJK character).
func Query(term string) []Token {
	rs := Normalize(term)
	n := 0
	for _, r := range rs {
		if r != softSep && r != hardSep {
			n++
		}
	}
	if n < MinChars {
		return nil
	}
	all := map[Token]bool{}
	implied := map[Token]bool{}
	scan(rs, func(t, a, b Token) {
		all[t] = true
		if a != 0 {
			implied[a] = true
		}
		if b != 0 {
			implied[b] = true
		}
	})
	var out []Token
	for t := range all {
		if !implied[t] {
			out = append(out, t)
		}
	}
	sortTokens(out)
	return out
}

// QueryAll returns every token of a term (sorted, distinct): the tokens
// Query reduces.
func QueryAll(term string) []Token {
	var out []Token
	for t := range All(term) {
		out = append(out, t)
	}
	sortTokens(out)
	return out
}

func sortTokens(ts []Token) { slices.Sort(ts) }
