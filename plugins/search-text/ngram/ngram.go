// SPDX-License-Identifier: MIT OR Apache-2.0

// Package ngram normalizes text and cuts it into the tokens of the index,
// the same way for every language and without a dictionary.
//
// Normalization: a subset of NFKC (full-width ASCII, half-width katakana
// and composed voiced marks; the standard library has no full NFKC), lower
// case, katakana to hiragana, and the long vowel mark ー dropped (ラーメン
// is らめん, as ラメン). Letters, digits and marks are kept; any other
// character separates.
//
// Tokens of a run of kept characters (white space, line ends and ・-_./|
// are crossed unless between two word characters: "山田 花子" is one run,
// as for the check against the text; 、。「」 and other punctuation are not):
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

// Version is the version of the tokens: an index made with other tokens is
// rebuilt. 2: the long vowel mark is dropped. 3: unspaced text joins only
// across white space, line ends and ・-_./| (not 、。「」...).
const Version = 3

// longVowel is the katakana long vowel mark (the half-width one maps to
// it first), dropped by normalization.
const longVowel = 'ー'

// Separators of normalized text. Unspaced text (CJK, kana, ...) joins
// across softSep and hardSep, not across the stops (、。「」# and the like).
// No word pair crosses the end of a line.
const (
	softSep  = ' '    // between words that stay neighbours
	hardSep  = '\n'   // ends a line
	softStop = '\x1e' // punctuation unspaced text does not join across
	hardStop = '\x1f' // the same, with the end of a line

	// barrier stands for a stop in a squeezed text: terms do not match
	// across it.
	barrier = '\x1e'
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
	n, _ := normalize([]rune(s), false)
	return n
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
	sep := func(i int) bool { return isSep(rs[i]) }
	// Windows, within each run between separators. A crossable separator
	// that is not between two word characters is crossed ("山田 花子" gives
	// 田花), as the check against the text drops it too (Analyze); a stop
	// (、。「」...) is not, and neither is the space between two words.
	var seg []rune
	var w []bool
	for i := 0; i <= len(rs); i++ {
		if i < len(rs) && !sep(i) {
			seg, w = append(seg, rs[i]), append(w, isWord[i])
			continue
		}
		if i < len(rs) && i > 0 && i+1 < len(rs) && crossable(rs[i]) && !sep(i-1) && !sep(i+1) && !(isWord[i-1] && isWord[i+1]) {
			continue // crossed
		}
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
		seg, w = seg[:0], w[:0]
	}
	// Words and pairs.
	var prev []rune
	var prevTok Token
	for i := 0; i < len(rs); {
		switch {
		case isHard(rs[i]):
			prev, prevTok = nil, 0
			i++
		case isSep(rs[i]):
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
		if !isSep(r) {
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
