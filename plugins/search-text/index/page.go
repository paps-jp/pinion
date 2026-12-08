// SPDX-License-Identifier: MIT OR Apache-2.0

package index

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/paps-jp/pinion/plugins/search-text/extract"
	"github.com/paps-jp/pinion/plugins/search-text/ngram"
)

// PageOptions asks SearchPage for a page of objects in key order, or in
// relevance order with SearchOptions.Relevance.
type PageOptions struct {
	// After keeps the objects whose key comes after it (key order).
	After string
	// Offset skips that many objects (relevance order).
	Offset int
	// Keys, when set, keeps only these objects (After, Limit and Soft are
	// not used: the answer is complete).
	Keys []string
	// Limit bounds the objects (default 1000).
	Limit int
	// PerObject bounds the documents of a bundle returned per object
	// (default 10).
	PerObject int
	// Soft, when set, ends the page at that time with the objects found so
	// far (More set), once there is one.
	Soft time.Time
	// Cursor (relevance order) is the previous page's Page.Cursor: the
	// ranking goes on from where it stopped, on the generation of the index
	// it started on. An unknown one (dropped, or of another query) is
	// ignored: the ranking starts again on the current index.
	Cursor string
}

// ObjectMatch is an object of a page.
type ObjectMatch struct {
	// Docs are its best documents holding the term, best first: at most
	// PerObject documents of a bundle, else the object.
	Docs []Match
	// Matched counts its documents of a bundle that hold the term (0 for
	// an object that is one document).
	Matched int
}

// Page is a page of objects.
type Page struct {
	Objects []ObjectMatch
	// More: objects after the last one may hold the term.
	More bool
	// Cursor (relevance order) names the ranking, kept for a while
	// (streamIdle): the next page, or one asked again from an earlier
	// offset (a caller that read ahead), is answered from it. The last
	// page carries it too.
	Cursor string
}

// pageCacheSize bounds the queries whose collected hits are kept.
const pageCacheSize = 4

// pageState is what a page search collects once per generation of the
// index, from the columns in memory: the objects holding the term, in key
// order, and their documents.
type pageState struct {
	gen  uint64
	objs []pageObj
	hits []pageHit // the documents of objs[i] are hits[objs[i].from:objs[i].to]
	// newest lists, for the document keys that several hits share (with
	// Dedupe), those hits newest first.
	newest map[uint64][]int32

	// bounds lists the hits by the best rank they can have, best first
	// (made for the first search in relevance order).
	boundsMu sync.Mutex
	bounds   []int32
}

type pageObj struct {
	key      string
	s        *segment
	from, to int32
	bundle   bool
	imported bool
	noKey    uint64 // docID of a bundle document without a key
}

type pageHit struct {
	d     uint32
	field extract.Field
}

// keyed reports whether hit h of object o is a bundle document with a key
// (the documents dedupe and DocumentsMatched count).
func (o *pageObj) keyed(h pageHit) bool {
	return o.bundle && o.s.idHash[h.d] != o.noKey
}

// SearchPage returns a page of the objects holding term, reading the
// entries and texts of those objects only (and, in relevance order, the
// texts of the documents that may rank before them). It is the search with
// SearchOptions Verify, Relevance and Dedupe, cut into pages.
func (b *Bucket) SearchPage(term string, o SearchOptions, p PageOptions) (Page, error) {
	q, ok := queryOf(term)
	if !ok {
		return Page{}, ErrNoTerm
	}
	sq := ngram.Squeeze(term)
	for try := 0; ; try++ {
		pg, err := b.pageOnce(q, sq, o, p)
		if errors.Is(err, errClosed) && try < 3 {
			continue // a merge replaced a segment meanwhile
		}
		return pg, err
	}
}

func (b *Bucket) pageOnce(q query, sq string, o SearchOptions, p PageOptions) (Page, error) {
	rel := o.Relevance && len(p.Keys) == 0
	key := streamKey(q, sq, o)
	if rel && p.Cursor != "" {
		if s := b.findStream(p.Cursor, key); s != nil {
			if pg, ok, err := b.pageStream(s, sq, o, p); ok {
				return pg, err
			}
		}
	}
	ck := fmt.Sprint(q.own, q.imp, q.same, o.Dedupe, o.From, o.To)
	b.mu.RLock()
	b.cacheMu.Lock()
	st := b.pages[ck]
	b.cacheMu.Unlock()
	if st == nil || st.gen != b.gen {
		var err error
		if st, err = b.collectPageLocked(q, o); err != nil {
			b.mu.RUnlock()
			return Page{}, err
		}
		b.cacheMu.Lock()
		if b.pages == nil || len(b.pages) >= pageCacheSize {
			b.pages = map[string]*pageState{}
		}
		b.pages[ck] = st
		b.cacheMu.Unlock()
	}
	held := append([]*segment(nil), b.segs...)
	for _, s := range held {
		s.hold()
	}
	defer func() {
		for _, s := range held {
			s.release()
		}
	}()
	b.mu.RUnlock()

	var rs *rankState
	if rel {
		rs = &rankState{}
	}
	pg, err := b.answer(st, sq, o, p, rs)
	if err == nil && rel {
		pg.Cursor = b.keepStream(key, st, held, *rs).id
	}
	return pg, err
}

// pageStream answers a page from a kept ranking; false when s was dropped
// meanwhile. A ranking that fails other than by time is dropped; one that
// ran out of time keeps what it ranked for the next try. One that ended is
// kept too: a caller that read ahead may ask again from an earlier offset.
func (b *Bucket) pageStream(s *relStream, sq string, o SearchOptions, p PageOptions) (Page, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gone {
		return Page{}, false, nil
	}
	pg, err := b.answer(s.st, sq, o, p, &s.rs)
	switch {
	case errors.Is(err, errClosed):
		b.dropStream(s)
		return Page{}, false, nil // answered again on the current index
	case err == nil:
		pg.Cursor = s.id
	case !errors.Is(err, ErrTooSlow):
		b.dropStream(s)
	}
	return pg, true, err
}

// answer answers a page from st, whose segments the caller holds. In
// relevance order (without Keys) the ranking goes on from rs.
func (b *Bucket) answer(st *pageState, sq string, o SearchOptions, p PageOptions, rs *rankState) (Page, error) {
	limit := p.Limit
	if limit <= 0 {
		limit = 1000
	}
	per := p.PerObject
	if per <= 0 {
		per = 10
	}
	if o.Verify || o.Relevance {
		var wait <-chan time.Time
		if !o.Deadline.IsZero() {
			t := time.NewTimer(time.Until(o.Deadline))
			defer t.Stop()
			wait = t.C
		}
		select {
		case checkSlots <- struct{}{}:
		case <-wait:
			return Page{}, ErrTooSlow
		}
		defer func() { <-checkSlots }()
	}
	r := pageRun{b: b, st: st, sq: sq, o: o, checked: map[int32]checkResult{}}
	var chosen []int
	switch {
	case o.Relevance && len(p.Keys) == 0:
		var more bool
		var err error
		if chosen, more, err = r.ranked(rs, p.Offset, limit, p.Soft); err != nil {
			return Page{}, err
		}
		var pg Page
		pg.More = more
		for _, oi := range chosen {
			if len(pg.Objects) > 0 && !p.Soft.IsZero() && time.Now().After(p.Soft) {
				pg.More = true // the next page starts at this object
				break
			}
			om, ok, err := r.object(oi, per)
			if errors.Is(err, ErrTooSlow) && len(pg.Objects) > 0 {
				pg.More = true
				break
			}
			if err != nil {
				return Page{}, err
			}
			if ok {
				pg.Objects = append(pg.Objects, om)
			}
		}
		return pg, nil
	case len(p.Keys) > 0:
		for _, k := range p.Keys {
			i := sort.Search(len(st.objs), func(i int) bool { return st.objs[i].key >= k })
			if i < len(st.objs) && st.objs[i].key == k {
				chosen = append(chosen, i)
			}
		}
		slices.Sort(chosen)
		chosen = slices.Compact(chosen)
	default:
		i := sort.Search(len(st.objs), func(i int) bool { return st.objs[i].key > p.After })
		for ; i < len(st.objs); i++ {
			chosen = append(chosen, i)
		}
	}
	var pg Page
	for n, oi := range chosen {
		if len(p.Keys) == 0 && len(pg.Objects) > 0 {
			if len(pg.Objects) >= limit || !p.Soft.IsZero() && time.Now().After(p.Soft) {
				pg.More = true
				break
			}
		}
		om, ok, err := r.object(oi, per)
		if errors.Is(err, ErrTooSlow) && len(p.Keys) == 0 && len(pg.Objects) > 0 {
			pg.More = true // the next page goes on from here
			break
		}
		if err != nil {
			return Page{}, err
		}
		if ok {
			pg.Objects = append(pg.Objects, om)
		}
		if len(pg.Objects) == 0 && n%16 == 15 && !o.Deadline.IsZero() && time.Now().After(o.Deadline) {
			return Page{}, ErrTooSlow
		}
	}
	return pg, nil
}

// collectPageLocked collects the hits of a query from the columns in
// memory (b.mu held).
func (b *Bucket) collectPageLocked(q query, o SearchOptions) (*pageState, error) {
	type objRef struct {
		s *segment
		o uint32
	}
	st := &pageState{gen: b.gen}
	var groups [][]pageHit
	index := map[objRef]int{}
	last, lastIdx := objRef{}, -1
	err := b.eachLocked(q, o.From, o.To, func(s *segment, d uint32, f extract.Field) {
		ref := objRef{s, s.docObj[d]}
		if ref != last {
			i, ok := index[ref]
			if !ok {
				ob := &s.objs[ref.o]
				i = len(st.objs)
				index[ref] = i
				st.objs = append(st.objs, pageObj{key: ob.key, s: s, bundle: ob.bundle, imported: ob.imported, noKey: docID("", ob.key)})
				groups = append(groups, nil)
			}
			last, lastIdx = ref, i
		}
		groups[lastIdx] = append(groups[lastIdx], pageHit{d, f})
	})
	if err != nil {
		return nil, err
	}
	order := make([]int, len(st.objs))
	for i := range order {
		order[i] = i
	}
	sort.Slice(order, func(i, j int) bool { return st.objs[order[i]].key < st.objs[order[j]].key })
	objs := make([]pageObj, len(order))
	total := 0
	for _, g := range groups {
		total += len(g)
	}
	st.hits = make([]pageHit, 0, total)
	for k, i := range order {
		g := groups[i]
		slices.SortFunc(g, func(a, c pageHit) int { return cmp.Compare(a.d, c.d) })
		objs[k] = st.objs[i]
		objs[k].from = int32(len(st.hits))
		st.hits = append(st.hits, g...)
		objs[k].to = int32(len(st.hits))
	}
	st.objs = objs
	if o.Dedupe {
		st.newest = st.sharedKeys()
	}
	return st, nil
}

// sharedKeys lists, for each document key that several hits share, those
// hits newest first (by time, else the object's modification time, then
// the later object and line, as dedupe).
func (st *pageState) sharedKeys() map[uint64][]int32 {
	first := map[uint64]int32{}
	out := map[uint64][]int32{}
	for oi := range st.objs {
		ob := &st.objs[oi]
		for h := ob.from; h < ob.to; h++ {
			if !ob.keyed(st.hits[h]) {
				continue
			}
			id := ob.s.idHash[st.hits[h].d]
			if f, ok := first[id]; !ok {
				first[id] = h
			} else if l, ok := out[id]; ok {
				out[id] = append(l, h)
			} else {
				out[id] = []int32{f, h}
			}
		}
	}
	for _, l := range out {
		slices.SortFunc(l, func(a, c int32) int {
			if st.newer(a, c) {
				return -1
			}
			return 1
		})
	}
	return out
}

// objOf returns the object of hit h.
func (st *pageState) objOf(h int32) *pageObj { return &st.objs[st.objIndex(h)] }

// objIndex returns the index of the object of hit h.
func (st *pageState) objIndex(h int32) int {
	return sort.Search(len(st.objs), func(i int) bool { return st.objs[i].to > h })
}

// newer orders two hits as dedupe does.
func (st *pageState) newer(a, c int32) bool {
	oa, oc := st.objOf(a), st.objOf(c)
	da, dc := st.hits[a].d, st.hits[c].d
	if wa, wc := oa.s.when[da], oc.s.when[dc]; wa != wc {
		return wa > wc
	}
	if oa.key != oc.key {
		return oa.key > oc.key
	}
	return da > dc
}

type checkResult struct {
	keep bool
	m    Match // Field, Verified, Boundary
}

// pageRun answers one page.
type pageRun struct {
	b       *Bucket
	st      *pageState
	sq      string
	o       SearchOptions
	checked map[int32]checkResult
}

// check checks hit h against its text (once per page).
func (r *pageRun) check(h int32) (checkResult, error) {
	if c, ok := r.checked[h]; ok {
		return c, nil
	}
	ob := r.st.objOf(h)
	hit := r.st.hits[h]
	c := checkResult{keep: true, m: Match{Field: hit.field}}
	// Imported documents have no text. In relevance order the others are
	// checked for their field and word boundary, kept or not.
	if (r.o.Verify || r.o.Relevance) && !ob.imported {
		keep, err := ob.s.checkOnce(hit.d, r.sq, &c.m)
		if err != nil {
			if !errors.Is(err, errClosed) {
				go r.b.damaged(err)
			}
			return c, err
		}
		c.keep = keep || !r.o.Verify
	}
	r.checked[h] = c
	return c, nil
}

// hidden reports whether a newer document with the same key as hit h is
// kept (with Dedupe).
func (r *pageRun) hidden(ob *pageObj, h int32) (bool, error) {
	if r.st.newest == nil || !ob.keyed(r.st.hits[h]) {
		return false, nil
	}
	for _, n := range r.st.newest[ob.s.idHash[r.st.hits[h].d]] {
		if n == h {
			return false, nil
		}
		c, err := r.check(n)
		if err != nil {
			return false, err
		}
		if c.keep {
			return true, nil
		}
	}
	return false, nil
}

// object answers object oi: false when none of its documents is kept.
func (r *pageRun) object(oi, per int) (ObjectMatch, bool, error) {
	ob := &r.st.objs[oi]
	type kept struct {
		h     int32
		m     Match
		keyed bool
	}
	var ks []kept
	for h := ob.from; h < ob.to; h++ {
		if (h-ob.from)%checkBatch == checkBatch-1 && !r.o.Deadline.IsZero() && time.Now().After(r.o.Deadline) {
			return ObjectMatch{}, false, ErrTooSlow
		}
		c, err := r.check(h)
		if err != nil {
			return ObjectMatch{}, false, err
		}
		if !c.keep {
			continue
		}
		hide, err := r.hidden(ob, h)
		if err != nil {
			return ObjectMatch{}, false, err
		}
		if hide {
			continue
		}
		hit := r.st.hits[h]
		m := c.m
		m.Key, m.Time = ob.key, ob.s.when[hit.d] // for the order; set again from the entry
		ks = append(ks, kept{h, m, ob.keyed(hit)})
	}
	if len(ks) == 0 {
		return ObjectMatch{}, false, nil
	}
	var om ObjectMatch
	var pick []kept
	for _, k := range ks {
		if k.keyed {
			pick = append(pick, k)
		}
	}
	if om.Matched = len(pick); om.Matched > 0 {
		// Best first, as the server orders the documents of an object:
		// heavier field, boundary, newer, then line.
		sort.SliceStable(pick, func(i, j int) bool {
			a, c := &pick[i], &pick[j]
			if a.m.Field != c.m.Field {
				return a.m.Field > c.m.Field
			}
			if a.m.Boundary != c.m.Boundary {
				return a.m.Boundary
			}
			if a.m.Time != c.m.Time {
				return a.m.Time > c.m.Time
			}
			return a.h < c.h
		})
		pick = pick[:min(per, len(pick))]
	} else {
		pick = ks[:1] // the object, or its first document
	}
	for _, k := range pick {
		e, err := ob.s.entry(r.st.hits[k.h].d)
		if err != nil {
			if !errors.Is(err, errClosed) {
				go r.b.damaged(err)
			}
			return ObjectMatch{}, false, err
		}
		om.Docs = append(om.Docs, Match{Key: e.Key, VersionID: e.VersionID, ETag: e.ETag, Modified: e.Modified,
			DocKey: e.DocKey, Group: e.Group, Attrs: e.Attrs, Time: e.Time, Line: e.Line,
			Field: k.m.Field, Verified: k.m.Verified, Boundary: k.m.Boundary})
	}
	return om, true, nil
}

// changed marks a change of the index (b.mu held for writing): what page
// searches collected is dropped, so it does not keep replaced segments in
// memory.
func (b *Bucket) changed() {
	b.gen++
	b.cacheMu.Lock()
	b.pages = nil
	b.cacheMu.Unlock()
}

type checkID struct {
	d  uint32
	sq string
}

type checkMemo struct {
	keep, verified, boundary bool
	field                    extract.Field
}

// maxChecks bounds the checks a segment remembers (about 80 bytes each).
const maxChecks = 1 << 18

// checkOnce is check, remembered by the segment.
func (s *segment) checkOnce(d uint32, sq string, m *Match) (bool, error) {
	k := checkID{d, sq}
	s.checkMu.Lock()
	c, ok := s.checks[k]
	s.checkMu.Unlock()
	if ok {
		m.Field, m.Verified, m.Boundary = c.field, c.verified, c.boundary
		return c.keep, nil
	}
	keep, err := check(s, d, sq, m)
	if err != nil {
		return false, err
	}
	s.checkMu.Lock()
	if s.checks == nil || len(s.checks) >= maxChecks {
		s.checks = map[checkID]checkMemo{}
	}
	s.checks[k] = checkMemo{keep, m.Verified, m.Boundary, m.Field}
	s.checkMu.Unlock()
	return keep, nil
}
