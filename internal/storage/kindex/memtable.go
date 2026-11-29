// SPDX-License-Identifier: MIT OR Apache-2.0

package kindex

import (
	"sort"
	"sync"
)

// memtable holds the recent changes of an index (tombstones included) in
// sorted blocks, like objmeta.Index.
type memtable struct {
	mu     sync.RWMutex
	blocks [][]entry
	n      int
}

const memBlock = 512

func (m *memtable) locate(key string) (b, i int, found bool) {
	if len(m.blocks) == 0 {
		return 0, 0, false
	}
	b = max(sort.Search(len(m.blocks), func(j int) bool { return m.blocks[j][0].Key > key })-1, 0)
	blk := m.blocks[b]
	i = sort.Search(len(blk), func(j int) bool { return blk[j].Key >= key })
	return b, i, i < len(blk) && blk[i].Key == key
}

func (m *memtable) put(e entry) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.blocks) == 0 {
		m.blocks, m.n = [][]entry{{e}}, 1
		return
	}
	b, i, found := m.locate(e.Key)
	blk := m.blocks[b]
	if found {
		blk[i] = e
		return
	}
	blk = append(blk, entry{})
	copy(blk[i+1:], blk[i:])
	blk[i] = e
	m.n++
	if len(blk) <= memBlock {
		m.blocks[b] = blk
		return
	}
	half := len(blk) / 2
	left := append(make([]entry, 0, memBlock+1), blk[:half]...)
	right := append(make([]entry, 0, memBlock+1), blk[half:]...)
	m.blocks = append(m.blocks, nil)
	copy(m.blocks[b+2:], m.blocks[b+1:])
	m.blocks[b], m.blocks[b+1] = left, right
}

func (m *memtable) get(key string) (entry, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if b, i, ok := m.locate(key); ok {
		return m.blocks[b][i], true
	}
	return entry{}, false
}

func (m *memtable) len() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.n
}

// from returns up to limit entries with keys >= from (> from when strict).
func (m *memtable) from(from string, strict bool, limit int) []entry {
	m.mu.RLock()
	defer m.mu.RUnlock()
	b, i, found := m.locate(from)
	if found && strict {
		i++
	}
	var out []entry
	for ; b < len(m.blocks) && len(out) < limit; b, i = b+1, 0 {
		blk := m.blocks[b]
		for ; i < len(blk) && len(out) < limit; i++ {
			out = append(out, blk[i])
		}
	}
	return out
}

// all calls fn for every entry in key order (for a frozen memtable).
func (m *memtable) all(fn func(entry) bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, blk := range m.blocks {
		for _, e := range blk {
			if !fn(e) {
				return
			}
		}
	}
}

// memIter iterates a memtable in batches (it may change meanwhile; each
// key is still seen at most once, in order).
type memIter struct {
	m    *memtable
	buf  []entry
	pos  int
	last string
	done bool
}

func (m *memtable) iter(from string, strict bool) *memIter {
	it := &memIter{m: m}
	it.buf = m.from(from, strict, 256)
	it.done = len(it.buf) < 256
	return it
}

func (it *memIter) ok() bool   { return it.pos < len(it.buf) }
func (it *memIter) cur() entry { return it.buf[it.pos] }

func (it *memIter) next() {
	it.last = it.buf[it.pos].Key
	it.pos++
	if it.pos >= len(it.buf) && !it.done {
		it.buf, it.pos = it.m.from(it.last, true, 256), 0
		it.done = len(it.buf) < 256
	}
}
