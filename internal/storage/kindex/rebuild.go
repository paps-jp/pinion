// SPDX-License-Identifier: MIT OR Apache-2.0

package kindex

import (
	"container/heap"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/paps-jp/pinion/internal/storage/objmeta"
)

// A rebuild of a pack index sorts its keys on disk: the records of the log
// and the keys with a meta.json file are sorted in chunks of sortChunk
// entries, each written as a temporary run, and the runs are merged into
// the new index. It needs memory for one chunk, not for every key.

// sortChunk is the number of entries a rebuild sorts in memory at a time
// (a variable for tests).
var sortChunk = 1 << 18

// fileLSN is the LSN a rebuild gives a key with a meta.json file: the file
// wins over the records of the key in the log.
const fileLSN = math.MaxUint64

// sortPrefix names the temporary runs of a rebuild (removed with the other
// .tmp files when an index is opened or built).
const sortPrefix = "sort-"

// BuildPack writes a new pack index to dir and opens it: the keys that
// files passes to add (those whose meta.json is a file, in any order) and
// the pack keys of the log, whose segments stay. For a key in both, the
// file wins. Run files, the manifest and segments of another format go.
func BuildPack(dir string, o Options, files func(add func(objmeta.Entry) error) error) (*Index, error) {
	o.defaults()
	o.Pack = true
	if o.Entry == nil {
		return nil, errors.New("kindex: building a pack index needs Options.Entry")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	next := uint64(2)
	var segs []uint64
	for _, e := range ents {
		name := e.Name()
		_, isRun := seqOf(name, "run-", ".idx")
		if name == "manifest.json" || isRun || strings.HasSuffix(name, ".tmp") {
			if err := os.Remove(filepath.Join(dir, name)); err != nil {
				return nil, err
			}
		} else if seq, ok := seqOf(name, "wal-", ".log"); ok {
			segs = append(segs, seq)
			next = max(next, seq+1)
		}
	}
	sort.Slice(segs, func(i, j int) bool { return segs[i] < segs[j] })

	srt := &sorter{dir: dir}
	defer srt.remove()
	stats := map[uint64]*segStat{}
	var maxLSN uint64
	for _, seq := range segs {
		st := &segStat{min: noLSN}
		err := readPackSegment(walPath(dir, seq), seq, func(r precord) error {
			st.min = min(st.min, r.lsn)
			maxLSN = max(maxLSN, r.lsn)
			switch r.kind {
			case recPack:
				en, ok, err := o.Entry(r.key, r.payload)
				if err != nil {
					return fmt.Errorf("kindex: rebuild %q: %w", r.key, err)
				}
				if ok {
					en.Key = r.key
					return srt.add(entry{Entry: en, lsn: r.lsn, loc: r.at})
				}
				return srt.add(entry{Entry: objmeta.Entry{Key: r.key}, tomb: true, lsn: r.lsn})
			case recGone, recGoneCopy:
				return srt.add(entry{Entry: objmeta.Entry{Key: r.key}, tomb: true, lsn: r.lsn})
			}
			return nil // the files say the rest
		})
		if errors.Is(err, errNotPack) {
			// A WAL of the index before it was a pack index: it names keys
			// whose meta.json files the scan reads.
			if err := os.Remove(walPath(dir, seq)); err != nil {
				return nil, err
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		stats[seq] = st
	}
	if files != nil {
		if err := files(func(e objmeta.Entry) error { return srt.add(entry{Entry: e, lsn: fileLSN}) }); err != nil {
			return nil, err
		}
	}
	if err := srt.spill(); err != nil {
		return nil, err
	}

	m := manifest{Version: 2, LSN: maxLSN}
	mg, err := srt.merge()
	if err != nil {
		return nil, err
	}
	path := runPath(dir, next)
	n, err := writeRun(path, runVersion2, max(srt.total, 1), o.Fsync, func() (entry, bool, error) {
		for {
			e, ok, err := mg.next()
			if err != nil || !ok {
				return entry{}, false, err
			}
			if e.tomb {
				continue // deleted: no entry
			}
			if e.lsn == fileLSN {
				e.lsn = 0
			}
			m.Keys++
			if !e.Deleted {
				m.Objects++
				m.Bytes += e.Size
			}
			if st := stats[e.loc.seg]; st != nil && e.loc.n > 0 {
				st.live += int64(e.loc.n)
			}
			return e, true, nil
		}
	})
	if err != nil {
		return nil, err
	}
	if n > 0 {
		m.Runs = []uint64{next}
		next++
	} else if err := os.Remove(path); err != nil {
		return nil, err
	}
	srt.remove()
	for seq, st := range stats {
		m.Segs = append(m.Segs, segInfo{Seq: seq, Min: st.min, Live: st.live})
	}
	sort.Slice(m.Segs, func(i, j int) bool { return m.Segs[i].Seq < m.Segs[j].Seq })
	m.Next, m.WALFrom, m.ReplayFrom = next, next, &position{Seg: next}
	if o.Fsync && o.Durable != nil && len(segs) > 0 {
		// The manifest passes every record: what a replay wrote to the
		// files must be durable first.
		if err := o.Durable(); err != nil {
			return nil, err
		}
	}
	if err := writeManifest(dir, m, o.Fsync); err != nil {
		return nil, err
	}
	if o.Fsync {
		if err := syncDir(dir); err != nil {
			return nil, err
		}
	}
	return Open(dir, o)
}

// sorter collects entries in chunks, each sorted by key and written as a
// temporary run with one entry per key: the one with the highest LSN, the
// later one of equal LSNs (a record the garbage collector copied).
type sorter struct {
	dir   string
	buf   []entry
	paths []string
	total int // entries in the runs
}

func (s *sorter) add(e entry) error {
	s.buf = append(s.buf, e)
	if len(s.buf) >= sortChunk {
		return s.spill()
	}
	return nil
}

// wins reports whether e replaces cur, which came before it.
func wins(e, cur entry) bool { return e.lsn >= cur.lsn }

func (s *sorter) spill() error {
	if len(s.buf) == 0 {
		return nil
	}
	sort.SliceStable(s.buf, func(i, j int) bool { return s.buf[i].Key < s.buf[j].Key })
	out := s.buf[:0]
	for _, e := range s.buf {
		if n := len(out); n > 0 && out[n-1].Key == e.Key {
			if wins(e, out[n-1]) {
				out[n-1] = e
			}
			continue
		}
		out = append(out, e)
	}
	path := filepath.Join(s.dir, fmt.Sprintf("%s%08d.tmp", sortPrefix, len(s.paths)))
	i := 0
	n, err := writeRun(path, runVersion2, len(out), false, func() (entry, bool, error) {
		if i == len(out) {
			return entry{}, false, nil
		}
		i++
		return out[i-1], true, nil
	})
	if err != nil {
		return err
	}
	s.paths = append(s.paths, path)
	s.total += int(n)
	clear(s.buf)
	s.buf = s.buf[:0]
	return nil
}

func (s *sorter) remove() {
	for _, p := range s.paths {
		os.Remove(p)
	}
	s.paths = nil
}

// merge returns an iterator over the chunks: per key, the entry that wins
// (a later chunk is later input).
func (s *sorter) merge() (*merger, error) {
	m := &merger{}
	for i, p := range s.paths {
		r, err := openRun(p, uint64(i))
		if err != nil {
			return nil, err
		}
		it := r.iter("", false)
		if err := it.failed(); err != nil {
			return nil, err
		}
		if it.ok() {
			m.h = append(m.h, mergeSrc{it: it, src: i})
		}
	}
	heap.Init(&m.h)
	return m, nil
}

type mergeSrc struct {
	it  *runIter
	src int
}

type mergeHeap []mergeSrc

func (h mergeHeap) Len() int { return len(h) }
func (h mergeHeap) Less(i, j int) bool {
	a, b := h[i].it.cur().Key, h[j].it.cur().Key
	return a < b || (a == b && h[i].src < h[j].src)
}
func (h mergeHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h *mergeHeap) Push(x any)   { *h = append(*h, x.(mergeSrc)) }
func (h *mergeHeap) Pop() any {
	old := *h
	x := old[len(old)-1]
	*h = old[:len(old)-1]
	return x
}

type merger struct{ h mergeHeap }

// next returns the winning entry of the next key.
func (m *merger) next() (entry, bool, error) {
	if len(m.h) == 0 {
		return entry{}, false, nil
	}
	var win entry
	key := m.h[0].it.cur().Key
	first := true
	for len(m.h) > 0 && m.h[0].it.cur().Key == key {
		e := m.h[0].it.cur()
		if first || wins(e, win) { // the heap yields equal keys in chunk order
			win, first = e, false
		}
		it := m.h[0].it
		it.next()
		if err := it.failed(); err != nil {
			return entry{}, false, err
		}
		if it.ok() {
			heap.Fix(&m.h, 0)
		} else {
			heap.Pop(&m.h)
		}
	}
	return win, true, nil
}
