// SPDX-License-Identifier: MIT OR Apache-2.0

package ngram

import (
	"fmt"
	"strings"
	"testing"
)

// The tokens of terms, as the importer's own query function gives them.
func TestQueryImported(t *testing.T) {
	for term, want := range map[string]string{
		"請求書":          "d884066f8 1159606c42 22b2c0d884066f8",
		"new york":     "b135c2354ad24683",
		"東京都 abc":      "9d58090fd cee204eac 121fa00061 13ab0121fa00061 19dc409d58090fd 243f4000c200062 d8bb14d833d59559",
		"ラーメン":         "610203093 611203081 c2240610203093",
		"ＡＢＣ\u3000ｄｅｆ": "e89757a9631453aa",
		"山田 花子":        "b8e207530 ea60082b1 1056205b50 171c40ea60082b1 1d4c01056205b50",
		"東京・都":         "9d58090fd cee204eac 19dc409d58090fd",
		"covid-19 対策":  "7205bfe b7fc07b56 c40007205bfe e40b7fc07b56 8e6b643c038b27f0",
		"Tokyo":        "f90ed17e0f662124",
		"a b c":        "8e52b5f187de1088 a23002f759e46f4c",
		"ｶﾞｲﾄﾞ":        "608803069 609803044 c1300608803069",
		"夏、海":          "",
	} {
		var got []string
		for _, tok := range QueryImported(term) {
			got = append(got, fmt.Sprintf("%x", uint64(tok)))
		}
		if s := strings.Join(got, " "); s != want {
			t.Errorf("%q: %s, want %s", term, s, want)
		}
	}
	if QueryImported("x") != nil {
		t.Error("one letter")
	}
}

// A document's line holds the tokens of a term found on it.
func TestImportedTokensHoldQuery(t *testing.T) {
	for line, term := range map[string]string{
		"今月の請求書を送ります":          "請求書",
		"I love New York City": "new york",
		"Tokyo tower":          "tokyo",
		"山田　花子さん":              "山田 花子",
		"covid-19 対策まとめ":       "covid-19 対策",
	} {
		have := map[Token]bool{}
		ImportedTokens(line, func(t Token) { have[t] = true })
		for _, tok := range QueryImported(term) {
			if !have[tok] {
				t.Errorf("%q lacks %x of %q", line, uint64(tok), term)
			}
		}
	}
}
