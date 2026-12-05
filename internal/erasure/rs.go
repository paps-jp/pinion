// SPDX-License-Identifier: MIT OR Apache-2.0

// Package erasure implements systematic Reed–Solomon erasure coding over
// GF(2^8) and the bitrot-protected shard file format used by erasure sets.
//
// A Coder with k data and m parity shards turns k equally sized data shards
// into m parity shards; any k of the k+m shards reconstruct the rest. The
// encoding matrix is a Vandermonde matrix multiplied by the inverse of its top
// k×k square, so the first k rows are the identity (data shards are stored as
// is) and every k×k sub-matrix is invertible.
//
// The implementation follows the textbook construction (see e.g. J. S. Plank,
// "A Tutorial on Reed-Solomon Coding for Fault-Tolerance in RAID-like
// Systems", and its 2003 correction) and uses only the standard library.
package erasure

import (
	"bytes"
	"errors"
	"fmt"
	"sync"
)

// MaxShards is the largest supported k+m.
const MaxShards = 256

// Errors returned by the coder.
var (
	ErrTooFewShards = errors.New("erasure: not enough shards to reconstruct the data")
	ErrShardSize    = errors.New("erasure: shards have different sizes")
)

// ---------------------------------------------------------------- GF(2^8)

// The field is GF(2)[x]/(x^8+x^4+x^3+x^2+1) (0x11d), generator 2.
var (
	gfExp [512]byte
	gfLog [256]byte
	// gfMul[a][b] = a*b. 64 KiB; row gfMul[c] is the multiply-by-c table.
	gfMul [256][256]byte
)

func init() {
	x := 1
	for i := 0; i < 255; i++ {
		gfExp[i] = byte(x)
		gfLog[x] = byte(i)
		x <<= 1
		if x&0x100 != 0 {
			x ^= 0x11d
		}
	}
	for i := 255; i < 512; i++ {
		gfExp[i] = gfExp[i-255]
	}
	for a := 1; a < 256; a++ {
		for b := 1; b < 256; b++ {
			gfMul[a][b] = gfExp[int(gfLog[a])+int(gfLog[b])]
		}
	}
	initNib()
}

func mul(a, b byte) byte { return gfMul[a][b] }

func inv(a byte) byte {
	if a == 0 {
		panic("erasure: inverse of zero")
	}
	return gfExp[255-int(gfLog[a])]
}

// pow returns a^n.
func pow(a byte, n int) byte {
	if n == 0 {
		return 1
	}
	if a == 0 {
		return 0
	}
	return gfExp[(int(gfLog[a])*n)%255]
}

// ---------------------------------------------------------------- matrices

type matrix [][]byte

func newMatrix(r, c int) matrix {
	m := make(matrix, r)
	buf := make([]byte, r*c)
	for i := range m {
		m[i], buf = buf[:c:c], buf[c:]
	}
	return m
}

func (m matrix) mul(o matrix) matrix {
	out := newMatrix(len(m), len(o[0]))
	for i := range m {
		for j := range o[0] {
			var v byte
			for k := range o {
				v ^= mul(m[i][k], o[k][j])
			}
			out[i][j] = v
		}
	}
	return out
}

// invert returns the inverse of a square matrix (Gauss–Jordan).
func (m matrix) invert() (matrix, error) {
	n := len(m)
	w := newMatrix(n, 2*n)
	for i := range m {
		copy(w[i], m[i])
		w[i][n+i] = 1
	}
	for c := 0; c < n; c++ {
		p := c
		for p < n && w[p][c] == 0 {
			p++
		}
		if p == n {
			return nil, errors.New("erasure: singular matrix")
		}
		w[c], w[p] = w[p], w[c]
		if iv := inv(w[c][c]); iv != 1 {
			for j := range w[c] {
				w[c][j] = mul(w[c][j], iv)
			}
		}
		for r := 0; r < n; r++ {
			if r != c && w[r][c] != 0 {
				f := w[r][c]
				for j := range w[r] {
					w[r][j] ^= mul(f, w[c][j])
				}
			}
		}
	}
	out := newMatrix(n, n)
	for i := range out {
		copy(out[i], w[i][n:])
	}
	return out, nil
}

// ---------------------------------------------------------------- coder

// Coder encodes and reconstructs k+m shards. It is safe for concurrent use.
type Coder struct {
	k, m int
	enc  matrix // (k+m)×k, top k rows = identity

	mu    sync.Mutex
	cache map[string]matrix // decode matrices by present-row signature
}

// New returns a coder for k data and m parity shards.
func New(k, m int) (*Coder, error) {
	if k < 1 || m < 0 || k+m > MaxShards {
		return nil, fmt.Errorf("erasure: invalid shard counts k=%d m=%d", k, m)
	}
	n := k + m
	v := newMatrix(n, k)
	for i := 0; i < n; i++ {
		for j := 0; j < k; j++ {
			v[i][j] = pow(byte(i), j)
		}
	}
	top := newMatrix(k, k)
	for i := range top {
		copy(top[i], v[i])
	}
	ti, err := top.invert()
	if err != nil {
		return nil, err
	}
	return &Coder{k: k, m: m, enc: v.mul(ti), cache: map[string]matrix{}}, nil
}

// DataShards returns k.
func (c *Coder) DataShards() int { return c.k }

// ParityShards returns m.
func (c *Coder) ParityShards() int { return c.m }

// ShardSize returns the size of each shard for n bytes of data.
func (c *Coder) ShardSize(n int) int { return (n + c.k - 1) / c.k }

// Split cuts data into k data shards (zero padded) and allocates m parity
// shards; the result has k+m shards of ShardSize(len(data)) bytes.
func (c *Coder) Split(data []byte) [][]byte {
	size := c.ShardSize(len(data))
	buf := make([]byte, size*(c.k+c.m))
	copy(buf, data)
	out := make([][]byte, c.k+c.m)
	for i := range out {
		out[i] = buf[i*size : (i+1)*size : (i+1)*size]
	}
	return out
}

// Encode fills shards[k:] from shards[:k]. All shards must have equal size.
func (c *Coder) Encode(shards [][]byte) error {
	if len(shards) != c.k+c.m {
		return fmt.Errorf("erasure: got %d shards, want %d", len(shards), c.k+c.m)
	}
	size := len(shards[0])
	for _, s := range shards {
		if len(s) != size {
			return ErrShardSize
		}
	}
	codeRows(c.enc[c.k:], shards[:c.k], shards[c.k:])
	return nil
}

// Reconstruct rebuilds the shards whose entry is nil (or whose present flag
// is false when present is given) in place. At least k shards must be
// available. Missing shards are allocated.
func (c *Coder) Reconstruct(shards [][]byte) error {
	return c.reconstruct(shards, true, nil)
}

// ReconstructData rebuilds only missing data shards (indexes < k).
func (c *Coder) ReconstructData(shards [][]byte) error {
	return c.reconstruct(shards, false, nil)
}

// reconstruct rebuilds the missing shards. spare (k+m entries, or nil)
// provides reusable buffers for them; entries are grown as needed.
func (c *Coder) reconstruct(shards [][]byte, parity bool, spare [][]byte) error {
	n := c.k + c.m
	if len(shards) != n {
		return fmt.Errorf("erasure: got %d shards, want %d", len(shards), n)
	}
	size := -1
	var rows []int
	for i, s := range shards {
		if s == nil {
			continue
		}
		if size >= 0 && len(s) != size {
			return ErrShardSize
		}
		size = len(s)
		if len(rows) < c.k {
			rows = append(rows, i)
		}
	}
	if len(rows) < c.k {
		return ErrTooFewShards
	}
	missingData := false
	for i := 0; i < c.k; i++ {
		if shards[i] == nil {
			missingData = true
			break
		}
	}
	if missingData {
		dm, err := c.decodeMatrix(rows)
		if err != nil {
			return err
		}
		ins := make([][]byte, len(rows))
		for j, r := range rows {
			ins[j] = shards[r]
		}
		var coef, outs [][]byte
		for i := 0; i < c.k; i++ {
			if shards[i] == nil {
				coef = append(coef, dm[i])
				shards[i] = spareBuf(spare, i, size)
				outs = append(outs, shards[i])
			}
		}
		codeRows(coef, ins, outs)
	}
	if !parity {
		return nil
	}
	var coef, outs [][]byte
	for p := c.k; p < n; p++ {
		if shards[p] == nil {
			coef = append(coef, c.enc[p])
			shards[p] = spareBuf(spare, p, size)
			outs = append(outs, shards[p])
		}
	}
	codeRows(coef, shards[:c.k], outs)
	return nil
}

// spareBuf returns spare[i] resized to size bytes (allocating it when it is
// too small), or a new buffer when spare is nil.
func spareBuf(spare [][]byte, i, size int) []byte {
	if spare == nil {
		return make([]byte, size)
	}
	if cap(spare[i]) < size {
		spare[i] = make([]byte, size)
	}
	return spare[i][:size]
}

// decodeMatrix returns the inverse of the encoding rows that are present.
func (c *Coder) decodeMatrix(rows []int) (matrix, error) {
	key := string(func() []byte {
		b := make([]byte, len(rows))
		for i, r := range rows {
			b[i] = byte(r)
		}
		return b
	}())
	c.mu.Lock()
	dm, ok := c.cache[key]
	c.mu.Unlock()
	if ok {
		return dm, nil
	}
	sub := newMatrix(c.k, c.k)
	for i, r := range rows {
		copy(sub[i], c.enc[r])
	}
	dm, err := sub.invert()
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	if len(c.cache) > 1024 {
		c.cache = map[string]matrix{}
	}
	c.cache[key] = dm
	c.mu.Unlock()
	return dm, nil
}

// Verify reports whether the parity shards match the data shards.
func (c *Coder) Verify(shards [][]byte) (bool, error) {
	if len(shards) != c.k+c.m {
		return false, fmt.Errorf("erasure: got %d shards, want %d", len(shards), c.k+c.m)
	}
	size := len(shards[0])
	tmp := make([][]byte, c.m)
	for p := range tmp {
		if len(shards[c.k+p]) != size {
			return false, ErrShardSize
		}
		tmp[p] = make([]byte, size)
	}
	codeRows(c.enc[c.k:], shards[:c.k], tmp)
	for p := range tmp {
		if !bytes.Equal(tmp[p], shards[c.k+p]) {
			return false, nil
		}
	}
	return true, nil
}
