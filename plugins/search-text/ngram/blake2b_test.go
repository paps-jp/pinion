// SPDX-License-Identifier: MIT OR Apache-2.0

package ngram

import (
	"bytes"
	"encoding/hex"
	"testing"
)

// Known digests (RFC 7693 appendix A, and 8-byte digests made with
// another implementation).
func TestBlake2b(t *testing.T) {
	seq := make([]byte, 768)
	for i := range seq {
		seq[i] = byte(i)
	}
	for _, c := range []struct {
		in   []byte
		size int
		want string
	}{
		{[]byte("abc"), 64, "ba80a53f981c4d0d6a2797b69f12f6e94c212f14685ac4b74b12bb6fdbffa2d17d87c5392aab792dc252d5de4533cc9518d38aa8dbf1925ab92386edd4009923"},
		{nil, 8, "e4a6a0577479b2b4"},
		{[]byte("abc"), 8, "d8bb14d833d59559"},
		{[]byte("new"), 8, "77a412f59908d2dc"},
		{[]byte("newyork"), 8, "b135c2354ad24683"},
		{bytes.Repeat([]byte("a"), 127), 8, "03d6a9be11f3f18a"},
		{bytes.Repeat([]byte("a"), 128), 8, "f06643fe9c7e18da"},
		{bytes.Repeat([]byte("a"), 129), 8, "e462535bb0c5a299"},
		{seq, 8, "6cdb98d18e1d1970"},
	} {
		if got := hex.EncodeToString(blake2b(c.in, c.size)); got != c.want {
			t.Errorf("%d bytes: %s, want %s", len(c.in), got, c.want)
		}
	}
}
