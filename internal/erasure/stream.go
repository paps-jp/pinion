// SPDX-License-Identifier: MIT OR Apache-2.0

package erasure

import (
	"crypto/md5"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
)

// Shard file format (bitrot protected):
//
//	repeat for every block: sha256(shard block) [32 bytes] || shard block
//
// Data is cut into blocks of BlockSize bytes (the last block may be
// shorter); every block is split into k shards of ceil(len/k) bytes and
// encoded into m parity shards. Shard i of every block is appended to shard
// file i, preceded by its hash, so a reader can verify exactly the blocks it
// reads.

// BlockSize is the default erasure block size.
const BlockSize = 1 << 20

// HashSize is the size of the per-block hash.
const HashSize = sha256.Size

// ErrBitrot reports a shard block whose hash does not match.
var ErrBitrot = errors.New("erasure: shard block hash mismatch (bitrot)")

// Layout describes how Size bytes of data are laid out in shard files.
type Layout struct {
	Size      int64
	K         int
	BlockSize int64
}

// Blocks returns the number of blocks.
func (l Layout) Blocks() int64 {
	if l.Size <= 0 {
		return 0
	}
	return (l.Size + l.BlockSize - 1) / l.BlockSize
}

// BlockLen returns the data length of block b.
func (l Layout) BlockLen(b int64) int64 {
	if b == l.Blocks()-1 {
		return l.Size - b*l.BlockSize
	}
	return l.BlockSize
}

// ShardLen returns the shard length of block b.
func (l Layout) ShardLen(b int64) int64 {
	return (l.BlockLen(b) + int64(l.K) - 1) / int64(l.K)
}

// ShardOffset returns the offset of block b in a shard file.
func (l Layout) ShardOffset(b int64) int64 {
	full := (l.BlockSize + int64(l.K) - 1) / int64(l.K)
	return b * (HashSize + full)
}

// ShardFileSize returns the size of each shard file.
func (l Layout) ShardFileSize() int64 {
	n := l.Blocks()
	if n == 0 {
		return 0
	}
	return l.ShardOffset(n-1) + HashSize + l.ShardLen(n-1)
}

// EncodeResult is returned by EncodeStream.
type EncodeResult struct {
	Size int64
	MD5  []byte
	// Errs holds the first write error of each shard writer (nil = ok).
	Errs []error
}

// Healthy returns the number of writers without an error.
func (r EncodeResult) Healthy() int {
	n := 0
	for _, e := range r.Errs {
		if e == nil {
			n++
		}
	}
	return n
}

// errNoWriter marks a shard without a writer.
var errNoWriter = errors.New("erasure: shard has no writer")

// EncodeStream reads r to EOF and appends shard i of every block to ws[i].
// A nil writer counts as failed; a writer that fails is not used again.
// Reading errors abort the encoding and are returned as is; write errors are
// reported in the result. When fewer than minHealthy writers remain usable,
// encoding stops with ErrTooFewShards.
func (c *Coder) EncodeStream(r io.Reader, ws []io.Writer, blockSize int, minHealthy int) (EncodeResult, error) {
	n := c.k + c.m
	if len(ws) != n {
		return EncodeResult{}, fmt.Errorf("erasure: got %d writers, want %d", len(ws), n)
	}
	res := EncodeResult{Errs: make([]error, n)}
	for i, w := range ws {
		if w == nil {
			res.Errs[i] = errNoWriter
		}
	}
	if res.Healthy() < minHealthy {
		return res, ErrTooFewShards
	}
	h := md5.New()
	buf := make([]byte, blockSize)
	shardMax := c.ShardSize(blockSize)
	backing := make([]byte, shardMax*n)
	shards := make([][]byte, n)
	var hdr [HashSize]byte
	for {
		got, err := io.ReadFull(r, buf)
		if got > 0 {
			data := buf[:got]
			h.Write(data)
			res.Size += int64(got)
			size := c.ShardSize(got)
			clear(backing[:size*n])
			for i := range shards {
				shards[i] = backing[i*size : (i+1)*size : (i+1)*size]
			}
			for i := 0; i < c.k; i++ {
				lo := i * size
				if lo < got {
					copy(shards[i], data[lo:])
				}
			}
			if e := c.Encode(shards); e != nil {
				return res, e
			}
			for i, w := range ws {
				if res.Errs[i] != nil {
					continue
				}
				hdr = sha256.Sum256(shards[i])
				if _, e := w.Write(hdr[:]); e != nil {
					res.Errs[i] = e
					continue
				}
				if _, e := w.Write(shards[i]); e != nil {
					res.Errs[i] = e
				}
			}
			if res.Healthy() < minHealthy {
				return res, ErrTooFewShards
			}
		}
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			break
		}
		if err != nil {
			return res, err
		}
	}
	res.MD5 = h.Sum(nil)
	return res, nil
}

// ShardOpener opens shard i for reading n bytes starting at off.
type ShardOpener func(shard int, off, n int64) (io.ReadCloser, error)

// ReadOptions configures NewReader.
type ReadOptions struct {
	Layout Layout
	// Offset and Length select the data range.
	Offset, Length int64
	Open           ShardOpener
	// OnBad is called (once per shard) when a shard cannot be opened, is
	// short, or fails its hash check. It may be nil.
	OnBad func(shard int, err error)
	// Skip marks shards that are known to be unavailable.
	Skip []bool
}

// NewReader returns a reader for a data range decoded from shard files. It
// reads from data shards first and switches to parity shards (decoding the
// missing data) when a shard fails.
func (c *Coder) NewReader(o ReadOptions) (io.ReadCloser, error) {
	l := o.Layout
	if o.Offset < 0 || o.Length < 0 || o.Offset+o.Length > l.Size {
		return nil, fmt.Errorf("erasure: invalid range %d+%d for size %d", o.Offset, o.Length, l.Size)
	}
	n := c.k + c.m
	r := &reader{c: c, o: o, streams: make([]io.ReadCloser, n), bad: make([]bool, n), shards: make([][]byte, n)}
	for i := range r.bad {
		if i < len(o.Skip) && o.Skip[i] {
			r.bad[i] = true
		}
	}
	if o.Length > 0 {
		r.block = o.Offset / l.BlockSize
		r.last = (o.Offset + o.Length - 1) / l.BlockSize
		r.skip = o.Offset - r.block*l.BlockSize
		r.remaining = o.Length
	}
	return r, nil
}

type reader struct {
	c         *Coder
	o         ReadOptions
	streams   []io.ReadCloser
	bad       []bool
	shards    [][]byte
	block     int64 // next block to decode
	last      int64
	skip      int64 // bytes to skip in the next decoded block
	remaining int64
	out       []byte // decoded, not yet returned
	err       error
}

func (r *reader) markBad(i int, err error) {
	if r.streams[i] != nil {
		r.streams[i].Close()
		r.streams[i] = nil
	}
	if !r.bad[i] {
		r.bad[i] = true
		if r.o.OnBad != nil {
			r.o.OnBad(i, err)
		}
	}
}

func (r *reader) Read(p []byte) (int, error) {
	for len(r.out) == 0 {
		if r.err != nil {
			return 0, r.err
		}
		if r.remaining <= 0 {
			return 0, io.EOF
		}
		if err := r.decodeBlock(); err != nil {
			r.err = err
			return 0, err
		}
	}
	n := copy(p, r.out)
	r.out = r.out[n:]
	return n, nil
}

func (r *reader) decodeBlock() error {
	l := r.o.Layout
	b := r.block
	slen := l.ShardLen(b)
	n := r.c.k + r.c.m
	for i := range r.shards {
		r.shards[i] = nil
	}
	have := 0
	for i := 0; i < n && have < r.c.k; i++ {
		if r.bad[i] {
			continue
		}
		if r.streams[i] == nil {
			off := l.ShardOffset(b)
			end := l.ShardOffset(r.last) + HashSize + l.ShardLen(r.last)
			s, err := r.o.Open(i, off, end-off)
			if err != nil {
				r.markBad(i, err)
				continue
			}
			r.streams[i] = s
		}
		buf := make([]byte, HashSize+slen)
		if _, err := io.ReadFull(r.streams[i], buf); err != nil {
			if err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			r.markBad(i, err)
			continue
		}
		sum := sha256.Sum256(buf[HashSize:])
		if string(sum[:]) != string(buf[:HashSize]) {
			r.markBad(i, ErrBitrot)
			continue
		}
		r.shards[i] = buf[HashSize:]
		have++
	}
	if have < r.c.k {
		return ErrTooFewShards
	}
	if err := r.c.ReconstructData(r.shards); err != nil {
		return err
	}
	blen := l.BlockLen(b)
	data := make([]byte, 0, slen*int64(r.c.k))
	for i := 0; i < r.c.k; i++ {
		data = append(data, r.shards[i]...)
	}
	data = data[r.skip:blen]
	r.skip = 0
	if int64(len(data)) > r.remaining {
		data = data[:r.remaining]
	}
	r.remaining -= int64(len(data))
	r.out = data
	r.block++
	return nil
}

func (r *reader) Close() error {
	for i, s := range r.streams {
		if s != nil {
			s.Close()
			r.streams[i] = nil
		}
	}
	return nil
}

// VerifyShard reads a whole shard file and checks every block hash. It
// returns ErrBitrot (wrapped with the block number) on the first mismatch.
func VerifyShard(rd io.Reader, l Layout) error {
	for b := int64(0); b < l.Blocks(); b++ {
		buf := make([]byte, HashSize+l.ShardLen(b))
		if _, err := io.ReadFull(rd, buf); err != nil {
			return fmt.Errorf("block %d: %w", b, err)
		}
		sum := sha256.Sum256(buf[HashSize:])
		if string(sum[:]) != string(buf[:HashSize]) {
			return fmt.Errorf("block %d: %w", b, ErrBitrot)
		}
	}
	return nil
}

// RebuildOptions configures RebuildShards.
type RebuildOptions struct {
	Layout Layout
	Open   ShardOpener
	// Targets receives the rebuilt shard files, by shard index.
	Targets map[int]io.Writer
	// Skip marks shards that must not be read (the ones being rebuilt are
	// skipped automatically).
	Skip []bool
	// OnBad is called when a source shard fails; it may be nil.
	OnBad func(shard int, err error)
}

// RebuildShards regenerates whole shard files from the remaining shards,
// block by block, verifying every source block.
func (c *Coder) RebuildShards(o RebuildOptions) error {
	n := c.k + c.m
	l := o.Layout
	skip := make([]bool, n)
	for i := range skip {
		_, target := o.Targets[i]
		skip[i] = target || i < len(o.Skip) && o.Skip[i]
	}
	streams := make([]io.ReadCloser, n)
	defer func() {
		for _, s := range streams {
			if s != nil {
				s.Close()
			}
		}
	}()
	bad := func(i int, err error) {
		if streams[i] != nil {
			streams[i].Close()
			streams[i] = nil
		}
		if !skip[i] {
			skip[i] = true
			if o.OnBad != nil {
				o.OnBad(i, err)
			}
		}
	}
	shards := make([][]byte, n)
	var hdr [HashSize]byte
	for b := int64(0); b < l.Blocks(); b++ {
		slen := l.ShardLen(b)
		for i := range shards {
			shards[i] = nil
		}
		have := 0
		for i := 0; i < n && have < c.k; i++ {
			if skip[i] {
				continue
			}
			if streams[i] == nil {
				off := l.ShardOffset(b)
				s, err := o.Open(i, off, l.ShardFileSize()-off)
				if err != nil {
					bad(i, err)
					continue
				}
				streams[i] = s
			}
			buf := make([]byte, HashSize+slen)
			if _, err := io.ReadFull(streams[i], buf); err != nil {
				bad(i, err)
				continue
			}
			sum := sha256.Sum256(buf[HashSize:])
			if string(sum[:]) != string(buf[:HashSize]) {
				bad(i, ErrBitrot)
				continue
			}
			shards[i] = buf[HashSize:]
			have++
		}
		if have < c.k {
			return ErrTooFewShards
		}
		if err := c.Reconstruct(shards); err != nil {
			return err
		}
		for i, w := range o.Targets {
			hdr = sha256.Sum256(shards[i])
			if _, err := w.Write(hdr[:]); err != nil {
				return err
			}
			if _, err := w.Write(shards[i]); err != nil {
				return err
			}
		}
	}
	return nil
}
