// SPDX-License-Identifier: MIT OR Apache-2.0

package erasure

import (
	"encoding/binary"
	"runtime"
	"sync"
)

// Matrix–vector products over GF(2^8) on whole shards.
//
// On amd64 with AVX2, multiplication by a constant c looks up the products
// of the low and the high 4 bits of 32 bytes at once (VPSHUFB on two
// 16-entry tables: c*v = c*(v&15) ^ c*(v&0xf0)), as in J. S. Plank, K. M.
// Greenan, E. L. Miller, "Screaming Fast Galois Field Arithmetic Using
// Intel SIMD Instructions" (FAST '13). Elsewhere, and for the tails, it
// uses the 64 KiB product table; additions (coefficient 1) XOR 8 bytes at
// a time. codeRows walks the shards in L1-sized chunks so that the output
// chunk stays in cache while every input is added to it, and splits large
// shards across goroutines.

// codeChunk is the number of bytes of each shard processed together.
const codeChunk = 16 << 10

// parallelMin is the shard size from which codeRows uses several
// goroutines; parallelSpan is the least work (bytes per shard) per goroutine.
const (
	parallelMin  = 64 << 10
	parallelSpan = 32 << 10
)

// maxCodeWorkers caps the goroutines of one product, so a single large
// request does not take every CPU from concurrent ones.
var maxCodeWorkers = min(runtime.GOMAXPROCS(0), 8)

// codeRows sets outs[i] = sum over j of coef[i][j] * ins[j]. All slices must
// have the same length; outs must not alias ins.
func codeRows(coef [][]byte, ins, outs [][]byte) {
	if len(outs) == 0 || len(ins) == 0 {
		return
	}
	size := len(ins[0])
	workers := 1
	if size >= parallelMin {
		workers = min(maxCodeWorkers, size/parallelSpan)
	}
	if workers <= 1 {
		codeRange(coef, ins, outs, 0, size)
		return
	}
	// Split on 8-byte boundaries so only the last worker has a tail.
	span := (size/workers + 7) &^ 7
	var wg sync.WaitGroup
	for lo := 0; lo < size; lo += span {
		hi := min(lo+span, size)
		wg.Add(1)
		go func(lo, hi int) {
			defer wg.Done()
			codeRange(coef, ins, outs, lo, hi)
		}(lo, hi)
	}
	wg.Wait()
}

func codeRange(coef [][]byte, ins, outs [][]byte, lo, hi int) {
	for c := lo; c < hi; c += codeChunk {
		e := min(c+codeChunk, hi)
		for i, out := range outs {
			o := out[c:e]
			row := coef[i]
			mulSet(o, ins[0][c:e], row[0])
			for j := 1; j < len(ins); j++ {
				mulAdd(o, ins[j][c:e], row[j])
			}
		}
	}
}

// mulAdd computes out ^= c*in. Without SIMD, the plain byte loop over the
// 256-byte table row measured faster than a 64-bit variant (8 lookups per
// word): the table loads are the limit either way.
func mulAdd(out, in []byte, c byte) {
	switch c {
	case 0:
		return
	case 1:
		xorInto(out, in)
		return
	}
	out = out[:len(in)]
	if n := simdLen(len(in)); n > 0 {
		mulAddSIMD(&gfNib[c], in[:n], out[:n])
		in, out = in[n:], out[n:]
	}
	t := &gfMul[c]
	for i, v := range in {
		out[i] ^= t[v]
	}
}

// mulSet computes out = c*in.
func mulSet(out, in []byte, c byte) {
	switch c {
	case 0:
		clear(out[:len(in)])
		return
	case 1:
		copy(out, in)
		return
	}
	out = out[:len(in)]
	if n := simdLen(len(in)); n > 0 {
		mulSetSIMD(&gfNib[c], in[:n], out[:n])
		in, out = in[n:], out[n:]
	}
	t := &gfMul[c]
	for i, v := range in {
		out[i] = t[v]
	}
}

// xorInto computes out ^= in, 8 bytes at a time.
func xorInto(out, in []byte) {
	out = out[:len(in)]
	if n := simdLen(len(in)); n > 0 {
		xorSIMD(in[:n], out[:n])
		in, out = in[n:], out[n:]
	}
	n := len(in) &^ 7
	for i := 0; i < n; i += 8 {
		o := out[i : i+8 : i+8]
		binary.LittleEndian.PutUint64(o, binary.LittleEndian.Uint64(o)^binary.LittleEndian.Uint64(in[i:i+8:i+8]))
	}
	for i := n; i < len(in); i++ {
		out[i] ^= in[i]
	}
}

// gfNib[c] holds the products of c with the low 4 bits (0..15) and then
// with the high 4 bits (0x00, 0x10, ..., 0xf0): the tables of the SIMD
// kernels. initNib fills it after gfMul (init of rs.go).
var gfNib [256][32]byte

func initNib() {
	for c := range gfNib {
		for i := 0; i < 16; i++ {
			gfNib[c][i] = gfMul[c][i]
			gfNib[c][16+i] = gfMul[c][i<<4]
		}
	}
}

// simdBlock is the number of bytes the SIMD kernels take at a time.
const simdBlock = 64

// simdLen returns how many of n bytes the SIMD kernels take: whole blocks,
// or none without them.
func simdLen(n int) int {
	if !useSIMD {
		return 0
	}
	return n &^ (simdBlock - 1)
}
