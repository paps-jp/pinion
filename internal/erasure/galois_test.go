// SPDX-License-Identifier: MIT OR Apache-2.0

package erasure

import (
	"bytes"
	"math/rand"
	"testing"
)

// The 8-byte kernels and the chunked, parallel product must match the
// byte-at-a-time definition for every coefficient and every length
// (including tails shorter than 8 bytes and chunk/worker boundaries).
func TestKernelsMatchReference(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	for _, n := range []int{0, 1, 7, 8, 9, 63, 1000, codeChunk + 5} {
		in := make([]byte, n)
		base := make([]byte, n)
		rng.Read(in)
		rng.Read(base)
		for c := 0; c < 256; c++ {
			want := make([]byte, n)
			got := make([]byte, n)
			for i := range in {
				want[i] = gfMul[c][in[i]]
			}
			mulSet(got, in, byte(c))
			if !bytes.Equal(got, want) {
				t.Fatalf("mulSet n=%d c=%d", n, c)
			}
			for i := range in {
				want[i] = base[i] ^ gfMul[c][in[i]]
			}
			copy(got, base)
			mulAdd(got, in, byte(c))
			if !bytes.Equal(got, want) {
				t.Fatalf("mulAdd n=%d c=%d", n, c)
			}
		}
	}
}

func TestCodeRowsMatchesReference(t *testing.T) {
	rng := rand.New(rand.NewSource(8))
	for _, size := range []int{5, codeChunk*3 + 3, parallelMin, parallelMin*3 + 1} {
		const nin, nout = 5, 3
		ins := make([][]byte, nin)
		for j := range ins {
			ins[j] = make([]byte, size)
			rng.Read(ins[j])
		}
		coef := make([][]byte, nout)
		outs := make([][]byte, nout)
		for i := range coef {
			coef[i] = make([]byte, nin)
			rng.Read(coef[i])
			coef[i][0] = byte(i) // 0, 1 and a general coefficient first
			outs[i] = bytes.Repeat([]byte{0xAA}, size)
		}
		codeRows(coef, ins, outs)
		for i := range outs {
			for b := 0; b < size; b++ {
				var want byte
				for j := range ins {
					want ^= gfMul[coef[i][j]][ins[j][b]]
				}
				if outs[i][b] != want {
					t.Fatalf("size %d: out %d byte %d = %#x, want %#x", size, i, b, outs[i][b], want)
				}
			}
		}
	}
}
