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

// The SIMD kernels (where the CPU has them) must match the table code for
// every coefficient, length and offset: whole blocks, tails, and slices that
// do not start on a 32-byte boundary.
func TestSIMDMatchesTables(t *testing.T) {
	if !useSIMD {
		t.Skip("no SIMD kernels on this CPU or build")
	}
	rng := rand.New(rand.NewSource(9))
	const max = 4*simdBlock + 1000
	src := make([]byte, max+64)
	dst := make([]byte, max+64)
	rng.Read(src)
	rng.Read(dst)
	run := func(simd bool, f func(out, in []byte), off, n int) []byte {
		defer func(v bool) { useSIMD = v }(useSIMD)
		useSIMD = simd
		out := append([]byte(nil), dst[off:off+n]...)
		f(out, src[off:off+n])
		return out
	}
	for _, n := range []int{simdBlock - 1, simdBlock, simdBlock + 1, 3*simdBlock + 17, max} {
		for _, off := range []int{0, 1, 31, 33} {
			for c := 0; c < 256; c++ {
				for name, f := range map[string]func(out, in []byte){
					"mulAdd": func(out, in []byte) { mulAdd(out, in, byte(c)) },
					"mulSet": func(out, in []byte) { mulSet(out, in, byte(c)) },
					"xor":    func(out, in []byte) { xorInto(out, in) },
				} {
					if want, got := run(false, f, off, n), run(true, f, off, n); !bytes.Equal(got, want) {
						t.Fatalf("%s n=%d off=%d c=%d differs", name, n, off, c)
					}
				}
			}
		}
	}
}

// The kernels must not write past the bytes they were given.
func TestSIMDStaysInBounds(t *testing.T) {
	if !useSIMD {
		t.Skip("no SIMD kernels on this CPU or build")
	}
	in := bytes.Repeat([]byte{0x5a}, 2*simdBlock)
	out := bytes.Repeat([]byte{0xee}, 3*simdBlock)
	mulSet(out[:2*simdBlock-1], in[:2*simdBlock-1], 7)
	mulAdd(out[:simdBlock+3], in[:simdBlock+3], 9)
	xorInto(out[:simdBlock+5], in[:simdBlock+5])
	for i := 2*simdBlock - 1; i < len(out); i++ {
		if out[i] != 0xee {
			t.Fatalf("byte %d changed to %#x", i, out[i])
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
