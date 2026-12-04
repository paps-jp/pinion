// SPDX-License-Identifier: MIT OR Apache-2.0

// Package kindex is the on-disk key index of a bucket (disk backend, format
// v3): a log-structured merge of sorted run files, so that the listing data
// of hundreds of millions of keys needs neither memory in proportion to the
// keys nor a scan of every meta.json at startup.
//
// Layout of the index directory:
//
//	manifest.json      live runs (newest last), usage counters, next sequence
//	run-<seq>.idx      sorted entries in CRC-checked blocks, block index, bloom filter
//	wal-<seq>.log      keys changed since the last flush (one record per change)
//
// meta.json stays the source of truth: the WAL only names the keys whose
// metadata may have changed, and recovery re-reads them.
package kindex

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"time"

	"github.com/paps-jp/pinion/internal/storage/objmeta"
)

var crcTable = crc32.MakeTable(crc32.Castagnoli)

// ErrCorrupt reports a damaged index file.
var ErrCorrupt = errors.New("kindex: corrupt index file")

const (
	flagDeleted   = 1 << 0
	flagWhiteout  = 1 << 1
	flagTombstone = 1 << 2
	flagPack      = 1 << 3 // run v2: the entry has a location in the log
)

// loc is where a record of the log lies: its segment, the offset of its
// frame and the frame's length.
type loc struct {
	seg uint64
	off uint32
	n   uint32
}

// entry is an index record: an objmeta.Entry, or a tombstone that hides the
// key in older runs. In a pack index (pack.go) it also carries the LSN of
// the change and, for a key whose meta.json lives in the log, its location.
type entry struct {
	objmeta.Entry
	tomb bool
	lsn  uint64
	loc  loc // loc.n > 0: a pack key
}

func appendString(b []byte, s string) []byte {
	b = binary.AppendUvarint(b, uint64(len(s)))
	return append(b, s...)
}

func appendMap(b []byte, m map[string]string) []byte {
	b = binary.AppendUvarint(b, uint64(len(m)))
	for k, v := range m {
		b = appendString(b, k)
		b = appendString(b, v)
	}
	return b
}

// appendEntry encodes e (run format v1, or v2 with the LSN and location).
func appendEntry(b []byte, e entry, v2 bool) []byte {
	b = appendString(b, e.Key)
	var flags uint64
	if e.Deleted {
		flags |= flagDeleted
	}
	if e.Whiteout {
		flags |= flagWhiteout
	}
	if e.tomb {
		flags |= flagTombstone
	}
	if v2 && e.loc.n > 0 {
		flags |= flagPack
	}
	b = binary.AppendUvarint(b, flags)
	if v2 {
		b = binary.AppendUvarint(b, e.lsn)
		if e.loc.n > 0 {
			b = binary.AppendUvarint(b, e.loc.seg)
			b = binary.AppendUvarint(b, uint64(e.loc.off))
			b = binary.AppendUvarint(b, uint64(e.loc.n))
		}
	}
	if e.tomb {
		return b
	}
	b = binary.AppendVarint(b, e.Size)
	b = appendString(b, e.ETag)
	var ns int64
	if !e.ModTime.IsZero() {
		ns = e.ModTime.UnixNano()
	}
	b = binary.AppendVarint(b, ns)
	b = appendString(b, e.VersionID)
	b = appendString(b, e.ContentType)
	b = appendMap(b, e.UserMeta)
	return appendMap(b, e.Tags)
}

type decoder struct {
	b   []byte
	err error
}

func (d *decoder) uvarint() uint64 {
	if d.err != nil {
		return 0
	}
	v, n := binary.Uvarint(d.b)
	if n <= 0 {
		d.err = ErrCorrupt
		return 0
	}
	d.b = d.b[n:]
	return v
}

func (d *decoder) varint() int64 {
	if d.err != nil {
		return 0
	}
	v, n := binary.Varint(d.b)
	if n <= 0 {
		d.err = ErrCorrupt
		return 0
	}
	d.b = d.b[n:]
	return v
}

func (d *decoder) str() string {
	n := d.uvarint()
	if d.err != nil {
		return ""
	}
	if n > uint64(len(d.b)) {
		d.err = ErrCorrupt
		return ""
	}
	s := string(d.b[:n])
	d.b = d.b[n:]
	return s
}

func (d *decoder) strmap() map[string]string {
	n := d.uvarint()
	if d.err != nil || n == 0 {
		return nil
	}
	if n > uint64(len(d.b)) {
		d.err = ErrCorrupt
		return nil
	}
	m := make(map[string]string, n)
	for i := uint64(0); i < n && d.err == nil; i++ {
		k := d.str()
		m[k] = d.str()
	}
	return m
}

func (d *decoder) entry(v2 bool) entry {
	var e entry
	e.Key = d.str()
	flags := d.uvarint()
	e.Deleted = flags&flagDeleted != 0
	e.Whiteout = flags&flagWhiteout != 0
	e.tomb = flags&flagTombstone != 0
	if v2 {
		e.lsn = d.uvarint()
		if flags&flagPack != 0 {
			seg, off, n := d.uvarint(), d.uvarint(), d.uvarint()
			if off > 1<<32-1 || n == 0 || n > 1<<32-1 {
				d.err = ErrCorrupt
			}
			e.loc = loc{seg: seg, off: uint32(off), n: uint32(n)}
		}
	}
	if e.tomb {
		return e
	}
	e.Size = d.varint()
	e.ETag = d.str()
	if ns := d.varint(); ns != 0 {
		e.ModTime = time.Unix(0, ns).UTC()
	}
	e.VersionID = d.str()
	e.ContentType = d.str()
	e.UserMeta = d.strmap()
	e.Tags = d.strmap()
	return e
}

// decodeBlock decodes a CRC-checked block: uvarint count, entries, CRC32C.
func decodeBlock(b []byte, v2 bool) ([]entry, error) {
	if len(b) < 4 {
		return nil, ErrCorrupt
	}
	body, sum := b[:len(b)-4], binary.LittleEndian.Uint32(b[len(b)-4:])
	if crc32.Checksum(body, crcTable) != sum {
		return nil, fmt.Errorf("%w: block checksum", ErrCorrupt)
	}
	d := &decoder{b: body}
	n := d.uvarint()
	if d.err != nil || n > uint64(len(body)) {
		return nil, ErrCorrupt
	}
	out := make([]entry, 0, n)
	for i := uint64(0); i < n; i++ {
		e := d.entry(v2)
		if d.err != nil {
			return nil, d.err
		}
		out = append(out, e)
	}
	if len(d.b) != 0 {
		return nil, ErrCorrupt
	}
	return out, nil
}
