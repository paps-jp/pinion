// SPDX-License-Identifier: MIT OR Apache-2.0

package index

import (
	"crypto/rand"
	"fmt"
	"sync"
	"time"
)

// A relevance ranking in progress is kept between pages under a cursor
// (relStream), so that the next page goes on where the last one stopped
// instead of ranking again from the start. It keeps the generation of the
// index the first page was answered from: the pages of one cursor do not
// repeat or skip objects when the index changes in between.

// streamIdle is how long a cursor is kept after its last page; maxStreams
// bounds the cursors of a bucket (the least recently used goes first). A
// cursor holds the segments of its generation, which a merge cannot drop
// meanwhile.
var (
	streamIdle = 2 * time.Minute
	maxStreams = 8
)

type relStream struct {
	id  string
	key string // the query and options it ranks

	mu   sync.Mutex // one page at a time
	st   *pageState
	held []*segment
	rs   rankState
	gone bool // dropped: its segments are released

	used  time.Time // b.cacheMu, as turn
	turn  uint64    // of the last use, for the least recently used
	timer *time.Timer
}

// streamKey names what a ranking depends on.
func streamKey(q query, sq string, o SearchOptions) string {
	return fmt.Sprint(q.own, q.imp, q.same, sq, o.Verify, o.Dedupe, o.From, o.To)
}

// findStream returns the cursor id when it ranks key (nil: unknown).
func (b *Bucket) findStream(id, key string) *relStream {
	b.cacheMu.Lock()
	defer b.cacheMu.Unlock()
	s := b.streams[id]
	if s == nil || s.key != key {
		return nil
	}
	s.used = time.Now()
	b.streamTurn++
	s.turn = b.streamTurn
	return s
}

// keepStream keeps a ranking of st under a new cursor; it holds the
// segments of st's generation until the cursor is dropped.
func (b *Bucket) keepStream(key string, st *pageState, held []*segment, rs rankState) *relStream {
	s := &relStream{id: rand.Text(), key: key, st: st, held: append([]*segment(nil), held...), rs: rs, used: time.Now()}
	for _, sg := range s.held {
		sg.hold()
	}
	b.cacheMu.Lock()
	defer b.cacheMu.Unlock()
	if b.streams == nil {
		b.streams = map[string]*relStream{}
	}
	for len(b.streams) >= maxStreams {
		var old *relStream
		for _, o := range b.streams {
			if old == nil || o.turn < old.turn {
				old = o
			}
		}
		b.dropStreamLocked(old)
	}
	b.streamTurn++
	s.turn = b.streamTurn
	b.streams[s.id] = s
	s.timer = time.AfterFunc(streamIdle, func() { b.expireStream(s) })
	return s
}

// expireStream drops s once it was not used for streamIdle.
func (b *Bucket) expireStream(s *relStream) {
	b.cacheMu.Lock()
	defer b.cacheMu.Unlock()
	if b.streams[s.id] != s {
		return
	}
	if idle := time.Since(s.used); idle < streamIdle {
		s.timer.Reset(streamIdle - idle)
		return
	}
	b.dropStreamLocked(s)
}

// dropStream forgets s and releases its segments.
func (b *Bucket) dropStream(s *relStream) {
	b.cacheMu.Lock()
	defer b.cacheMu.Unlock()
	if b.streams[s.id] == s {
		b.dropStreamLocked(s)
	}
}

// dropStreams forgets every cursor (the index was reset or closed). With
// wait, it returns once their segments are released (after the pages
// reading them).
func (b *Bucket) dropStreams(wait bool) {
	b.cacheMu.Lock()
	var ss []*relStream
	for _, s := range b.streams {
		b.dropStreamLocked(s)
		ss = append(ss, s)
	}
	b.cacheMu.Unlock()
	if wait {
		for _, s := range ss {
			s.release()
		}
	}
}

// dropStreamLocked forgets s (b.cacheMu held). Its segments are released
// once the page reading it, if any, is done.
func (b *Bucket) dropStreamLocked(s *relStream) {
	delete(b.streams, s.id)
	if s.timer != nil {
		s.timer.Stop()
	}
	go s.release()
}

func (s *relStream) release() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gone {
		return
	}
	s.gone = true
	for _, sg := range s.held {
		sg.release()
	}
	s.held, s.st, s.rs = nil, nil, rankState{}
}
