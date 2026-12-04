// SPDX-License-Identifier: MIT OR Apache-2.0

package kindex

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"hash/fnv"
	"io"
	"os"
	"sort"
	"sync"
	"sync/atomic"
)

// A run file:
//
//	"PNIX" version                        magic and format version (1, or 2 in a pack index)
//	block...                              uvarint count, entries, CRC32C (about 64 KiB each)
//	meta                                  uvarint blocks, per block: first key, offset, length;
//	                                      bloom: uvarint k, uvarint bits, bytes; uvarint entries
//	u64 meta offset, u32 meta CRC32C, "PNIX"
//
// Version 2 entries carry the LSN of the change and, for a pack key, the
// location of its record in the log (codec.go).
const (
	runMagic    = "PNIX"
	runVersion1 = 1
	runVersion2 = 2
	blockSize   = 64 << 10
	bloomBits   = 10 // per entry
	bloomK      = 7
)

// ---------------------------------------------------------------- bloom

type bloom struct {
	k    uint32
	bits []byte
}

func newBloom(n int) *bloom {
	nbits := max(64, n*bloomBits)
	return &bloom{k: bloomK, bits: make([]byte, (nbits+7)/8)}
}

func bloomHash(key string) (uint32, uint32) {
	h := fnv.New64a()
	h.Write([]byte(key))
	s := h.Sum64()
	return uint32(s), uint32(s>>32) | 1
}

func (b *bloom) add(key string) {
	h1, h2 := bloomHash(key)
	n := uint32(len(b.bits) * 8)
	for i := uint32(0); i < b.k; i++ {
		p := (h1 + i*h2) % n
		b.bits[p/8] |= 1 << (p % 8)
	}
}

func (b *bloom) mayContain(key string) bool {
	h1, h2 := bloomHash(key)
	n := uint32(len(b.bits) * 8)
	for i := uint32(0); i < b.k; i++ {
		p := (h1 + i*h2) % n
		if b.bits[p/8]&(1<<(p%8)) == 0 {
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------- writer

type blockRef struct {
	first  string
	offset int64
	length int64
}

// writeRun writes the entries of next (sorted, unique keys) to path in run
// format version and returns the number of entries. n is a size hint for
// the bloom filter.
func writeRun(path string, version byte, n int, fsync bool, next func() (entry, bool, error)) (int64, error) {
	f, err := os.Create(path)
	if err != nil {
		return 0, err
	}
	ok := false
	defer func() {
		if !ok {
			f.Close()
			os.Remove(path)
		}
	}()
	w := bufio.NewWriterSize(f, 256<<10)
	off := int64(0)
	write := func(b []byte) error {
		_, err := w.Write(b)
		off += int64(len(b))
		return err
	}
	if err := write(append([]byte(runMagic), version)); err != nil {
		return 0, err
	}
	bl := newBloom(n)
	var refs []blockRef
	var body []byte
	var count uint64
	var first, last string
	var total int64
	flush := func() error {
		if count == 0 {
			return nil
		}
		blk := binary.AppendUvarint(make([]byte, 0, len(body)+16), count)
		blk = append(blk, body...)
		blk = binary.LittleEndian.AppendUint32(blk, crc32.Checksum(blk, crcTable))
		refs = append(refs, blockRef{first: first, offset: off, length: int64(len(blk))})
		body, count = body[:0], 0
		return write(blk)
	}
	for {
		e, more, err := next()
		if err != nil {
			return 0, err
		}
		if !more {
			break
		}
		if total > 0 && e.Key <= last {
			return 0, fmt.Errorf("kindex: run keys out of order: %q after %q", e.Key, last)
		}
		last = e.Key
		if count == 0 {
			first = e.Key
		}
		body = appendEntry(body, e, version == runVersion2)
		count++
		total++
		bl.add(e.Key)
		if len(body) >= blockSize {
			if err := flush(); err != nil {
				return 0, err
			}
		}
	}
	if err := flush(); err != nil {
		return 0, err
	}
	metaOff := off
	meta := binary.AppendUvarint(nil, uint64(len(refs)))
	for _, r := range refs {
		meta = appendString(meta, r.first)
		meta = binary.AppendUvarint(meta, uint64(r.offset))
		meta = binary.AppendUvarint(meta, uint64(r.length))
	}
	meta = binary.AppendUvarint(meta, uint64(bl.k))
	meta = binary.AppendUvarint(meta, uint64(len(bl.bits)))
	meta = append(meta, bl.bits...)
	meta = binary.AppendUvarint(meta, uint64(total))
	if err := write(meta); err != nil {
		return 0, err
	}
	foot := binary.LittleEndian.AppendUint64(nil, uint64(metaOff))
	foot = binary.LittleEndian.AppendUint32(foot, crc32.Checksum(meta, crcTable))
	foot = append(foot, runMagic...)
	if err := write(foot); err != nil {
		return 0, err
	}
	if err := w.Flush(); err != nil {
		return 0, err
	}
	if fsync {
		if err := f.Sync(); err != nil {
			return 0, err
		}
	}
	if err := f.Close(); err != nil {
		return 0, err
	}
	ok = true
	return total, nil
}

// ---------------------------------------------------------------- reader

// run is a run file with its block index and bloom filter in memory. The
// file is opened only while a block is read (so no handle stays open,
// which Windows needs to delete or replace files). It is reference counted
// so a compaction can retire it while iterators still read it.
type run struct {
	seq     uint64
	path    string
	version byte
	blocks  []blockRef
	bloom   *bloom
	entries int64

	refs    atomic.Int64
	retired atomic.Bool
	once    sync.Once
}

func openRun(path string, seq uint64) (*run, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	r, err := readRunMeta(f)
	f.Close()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	r.seq, r.path = seq, path
	r.refs.Store(1)
	return r, nil
}

func readRunMeta(f *os.File) (*run, error) {
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	size := st.Size()
	if size < 5+16 {
		return nil, ErrCorrupt
	}
	head := make([]byte, 5)
	if _, err := f.ReadAt(head, 0); err != nil || string(head[:4]) != runMagic {
		return nil, fmt.Errorf("%w: header", ErrCorrupt)
	}
	if head[4] != runVersion1 && head[4] != runVersion2 {
		return nil, fmt.Errorf("kindex: unsupported run version %d", head[4])
	}
	foot := make([]byte, 16)
	if _, err := f.ReadAt(foot, size-16); err != nil || string(foot[12:]) != runMagic {
		return nil, fmt.Errorf("%w: footer", ErrCorrupt)
	}
	metaOff := int64(binary.LittleEndian.Uint64(foot))
	if metaOff < 5 || metaOff > size-16 {
		return nil, ErrCorrupt
	}
	meta := make([]byte, size-16-metaOff)
	if _, err := f.ReadAt(meta, metaOff); err != nil {
		return nil, err
	}
	if crc32.Checksum(meta, crcTable) != binary.LittleEndian.Uint32(foot[8:]) {
		return nil, fmt.Errorf("%w: meta checksum", ErrCorrupt)
	}
	d := &decoder{b: meta}
	r := &run{version: head[4]}
	nb := d.uvarint()
	if nb > uint64(len(meta)) {
		return nil, ErrCorrupt
	}
	for i := uint64(0); i < nb && d.err == nil; i++ {
		r.blocks = append(r.blocks, blockRef{first: d.str(), offset: int64(d.uvarint()), length: int64(d.uvarint())})
	}
	k := d.uvarint()
	nbits := d.uvarint()
	if d.err != nil || nbits > uint64(len(d.b)) {
		return nil, ErrCorrupt
	}
	r.bloom = &bloom{k: uint32(k), bits: append([]byte(nil), d.b[:nbits]...)}
	d.b = d.b[nbits:]
	r.entries = int64(d.uvarint())
	if d.err != nil || len(r.bloom.bits) == 0 {
		return nil, ErrCorrupt
	}
	return r, nil
}

func (r *run) acquire() { r.refs.Add(1) }

// release drops a reference; a retired run's file is removed with the
// last one (a removal that fails is retried by the next Open).
func (r *run) release() {
	if r.refs.Add(-1) == 0 && r.retired.Load() {
		r.once.Do(func() { os.Remove(r.path) })
	}
}

func (r *run) readBlock(i int) ([]entry, error) {
	b := r.blocks[i]
	buf := make([]byte, b.length)
	f, err := os.Open(r.path)
	if err != nil {
		return nil, err
	}
	_, err = f.ReadAt(buf, b.offset)
	f.Close()
	if err != nil && err != io.EOF {
		return nil, err
	}
	es, err := decodeBlock(buf, r.version == runVersion2)
	if err != nil {
		return nil, fmt.Errorf("%s block %d: %w", r.path, i, err)
	}
	return es, nil
}

// blockFor returns the block that may hold key (the last one whose first
// key is <= key), or -1.
func (r *run) blockFor(key string) int {
	return sort.Search(len(r.blocks), func(i int) bool { return r.blocks[i].first > key }) - 1
}

func (r *run) get(key string) (entry, bool, error) {
	if !r.bloom.mayContain(key) {
		return entry{}, false, nil
	}
	i := r.blockFor(key)
	if i < 0 {
		return entry{}, false, nil
	}
	es, err := r.readBlock(i)
	if err != nil {
		return entry{}, false, err
	}
	j := sort.Search(len(es), func(j int) bool { return es[j].Key >= key })
	if j < len(es) && es[j].Key == key {
		return es[j], true, nil
	}
	return entry{}, false, nil
}

// runIter iterates a run from a key on.
type runIter struct {
	r     *run
	block int
	es    []entry
	pos   int
	err   error
}

// iter returns an iterator positioned at the first key >= from (> from
// when strict).
func (r *run) iter(from string, strict bool) *runIter {
	it := &runIter{r: r, block: max(r.blockFor(from), 0)}
	if len(r.blocks) == 0 {
		return it
	}
	if it.load(); it.err != nil {
		return it
	}
	for it.ok() && (it.cur().Key < from || (strict && it.cur().Key == from)) {
		it.next()
	}
	return it
}

func (it *runIter) load() {
	for it.block < len(it.r.blocks) {
		es, err := it.r.readBlock(it.block)
		if err != nil {
			it.err = err
			return
		}
		it.es, it.pos = es, 0
		if len(es) > 0 {
			return
		}
		it.block++
	}
	it.es = nil
}

func (it *runIter) ok() bool      { return it.err == nil && it.pos < len(it.es) }
func (it *runIter) cur() entry    { return it.es[it.pos] }
func (it *runIter) failed() error { return it.err }

func (it *runIter) next() {
	it.pos++
	if it.pos >= len(it.es) {
		it.block++
		it.load()
	}
}
