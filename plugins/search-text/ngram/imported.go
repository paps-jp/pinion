// SPDX-License-Identifier: MIT OR Apache-2.0

package ngram

import (
	"encoding/binary"
	"slices"
)

// Imported tokens: the tokens of documents tokenized elsewhere and
// imported in the .ngt format (see the README), which another indexer made
// with rules of its own. Their windows are numbered as Pinion's; words and
// pairs are not:
//   - text is cut line by line, white space and ・-_./| dropped (so the
//     characters on both sides join), and into runs at any other character
//     that is not a letter, a digit or a mark;
//   - windows are the 2- and 3-character windows of a run that hold a
//     character outside ASCII;
//   - words are the runs of ASCII letters and digits, and pairs the two
//     words next to each other on a line written together ("new york" is
//     "newyork"); a word's or pair's token is the first 8 bytes of its
//     BLAKE2b digest (8-byte output, big-endian) with the top bit set.
//
// A term is cut the same way, except that a term of two words or more
// looks only for its pairs.

// ImportedWord is the token of an imported word or pair.
func ImportedWord(w string) Token {
	return Token(binary.BigEndian.Uint64(blake2b([]byte(w), 8)) | 1<<63)
}

// QueryImported returns the tokens that find a term in imported documents
// (sorted, distinct), or nil when the term has fewer than MinChars letters
// or digits. Normalization is Pinion's, which differs from the importer's
// only for rare characters (Pinion folds part of NFKC).
func QueryImported(term string) []Token {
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
	importedTokens(rs, true, func(t Token) { all[t] = true })
	out := make([]Token, 0, len(all))
	for t := range all {
		out = append(out, t)
	}
	slices.Sort(out)
	return out
}

// ImportedTokens calls fn for every token of a line of a document cut by
// the importer's rules (tests, and tools that make .ngt objects).
func ImportedTokens(line string, fn func(Token)) {
	importedTokens(Normalize(line), false, fn)
}

// importedTokens cuts normalized text. A term (query) gives its pairs only
// when it has two words or more.
func importedTokens(rs []rune, query bool, fn func(Token)) {
	// Runs: the separators that join are dropped, the stops cut.
	var run []rune
	windows := func() {
		ascii := func(r rune) bool { return r < 0x80 }
		for i := 0; i+1 < len(run); i++ {
			if !ascii(run[i]) || !ascii(run[i+1]) {
				fn(window2(run[i], run[i+1]))
			}
			if i+2 < len(run) && (!ascii(run[i]) || !ascii(run[i+1]) || !ascii(run[i+2])) {
				fn(window3(run[i], run[i+1], run[i+2]))
			}
		}
		run = run[:0]
	}
	for _, r := range rs {
		switch {
		case r == softSep || r == hardSep:
		case isSep(r):
			windows()
		default:
			run = append(run, r)
		}
	}
	windows()
	// Words: runs of ASCII letters and digits.
	var words []string
	for i := 0; i < len(rs); {
		if !asciiWord(rs[i]) {
			i++
			continue
		}
		j := i
		for j < len(rs) && asciiWord(rs[j]) {
			j++
		}
		words = append(words, string(rs[i:j]))
		i = j
	}
	if query && len(words) == 1 {
		fn(ImportedWord(words[0]))
		return
	}
	if !query {
		for _, w := range words {
			fn(ImportedWord(w))
		}
	}
	for i := 1; i < len(words); i++ {
		fn(ImportedWord(words[i-1] + words[i]))
	}
}

func asciiWord(r rune) bool { return r >= 'a' && r <= 'z' || r >= '0' && r <= '9' }
