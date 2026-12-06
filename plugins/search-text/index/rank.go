// SPDX-License-Identifier: MIT OR Apache-2.0

package index

import (
	"container/heap"
	"slices"
	"time"

	"github.com/paps-jp/pinion/plugins/search-text/extract"
)

// rank is where a document comes in relevance order (better): heavier
// field, a word boundary, newer, then key and line.
type rank struct {
	field    extract.Field
	boundary bool
	when     int64
	key      string
	d        uint32 // the documents of an object are in line order
}

func (a *rank) before(c *rank) bool {
	if a.field != c.field {
		return a.field > c.field
	}
	if a.boundary != c.boundary {
		return a.boundary
	}
	if a.when != c.when {
		return a.when > c.when
	}
	if a.key != c.key {
		return a.key < c.key
	}
	return a.d < c.d
}

// bound returns the best rank hit h can have, from the columns in memory:
// its field from the N-grams (the check finds the term there at best) and a
// word boundary, unless it was imported (no text, so neither check nor
// boundary: its rank is exact).
func (st *pageState) bound(ob *pageObj, h int32) rank {
	hit := st.hits[h]
	return rank{hit.field, !ob.imported, ob.s.when[hit.d], ob.key, hit.d}
}

// boundOrder returns the hits by bound, best first (made once per state).
func (st *pageState) boundOrder() []int32 {
	st.boundsMu.Lock()
	defer st.boundsMu.Unlock()
	if st.bounds != nil {
		return st.bounds
	}
	type hb struct {
		r rank
		h int32
	}
	all := make([]hb, 0, len(st.hits))
	for oi := range st.objs {
		ob := &st.objs[oi]
		for h := ob.from; h < ob.to; h++ {
			all = append(all, hb{st.bound(ob, h), h})
		}
	}
	slices.SortFunc(all, func(a, c hb) int {
		if a.r.before(&c.r) {
			return -1
		}
		return 1
	})
	st.bounds = make([]int32, len(all))
	for i := range all {
		st.bounds[i] = all[i].h
	}
	return st.bounds
}

type rankedHit struct {
	r rank
	h int32
}

type rankHeap []rankedHit

func (q rankHeap) Len() int           { return len(q) }
func (q rankHeap) Less(i, j int) bool { return q[i].r.before(&q[j].r) }
func (q rankHeap) Swap(i, j int)      { q[i], q[j] = q[j], q[i] }
func (q *rankHeap) Push(x any)        { *q = append(*q, x.(rankedHit)) }
func (q *rankHeap) Pop() any {
	old := *q
	x := old[len(old)-1]
	*q = old[:len(old)-1]
	return x
}

// rankState is a ranking in progress: the documents of boundOrder taken
// before next, those checked and kept waiting in q, and the objects placed
// so far. A cursor keeps it for the next pages (relStream).
type rankState struct {
	next int
	q    rankHeap
	objs []int // placed, in relevance order
	seen map[int]bool
	done bool // every document is placed
}

// ranked returns the objects at [offset, offset+limit) in relevance order
// (an object comes where its best document does), and whether more follow.
// Documents are taken by bound, best first; a document is checked when it
// is taken, and comes out once no document left can rank before it. So
// only the documents that may rank before the page's objects are checked.
// Past soft, with an object of the page found, the page ends there. It
// goes on from rs, and leaves rs where it stopped (also with ErrTooSlow).
func (r *pageRun) ranked(rs *rankState, offset, limit int, soft time.Time) ([]int, bool, error) {
	offset = max(offset, 0)
	page := func() []int { return rs.objs[min(offset, len(rs.objs)):min(offset+limit, len(rs.objs))] }
	if len(rs.objs) > offset+limit {
		return page(), true, nil
	}
	if rs.done {
		return page(), false, nil
	}
	if rs.seen == nil {
		rs.seen = map[int]bool{}
	}
	order := r.st.boundOrder()
	for n := 0; ; n++ {
		var next *rank
		if rs.next < len(order) {
			b := r.st.bound(r.st.objOf(order[rs.next]), order[rs.next])
			next = &b
		}
		for rs.q.Len() > 0 && (next == nil || rs.q[0].r.before(next)) {
			top := heap.Pop(&rs.q).(rankedHit)
			if oi := r.st.objIndex(top.h); !rs.seen[oi] {
				rs.seen[oi] = true
				if rs.objs = append(rs.objs, oi); len(rs.objs) > offset+limit {
					return page(), true, nil
				}
			}
		}
		if next == nil {
			rs.done = true
			return page(), false, nil
		}
		if n%checkBatch == checkBatch-1 {
			now := time.Now()
			if len(rs.objs) > offset && !soft.IsZero() && now.After(soft) {
				return page(), true, nil
			}
			if !r.o.Deadline.IsZero() && now.After(r.o.Deadline) {
				if len(rs.objs) > offset {
					return page(), true, nil
				}
				return nil, false, ErrTooSlow
			}
		}
		h := order[rs.next]
		c, err := r.check(h)
		if err != nil {
			return nil, false, err
		}
		ob := r.st.objOf(h)
		hide := false
		if c.keep {
			if hide, err = r.hidden(ob, h); err != nil {
				return nil, false, err
			}
		}
		rs.next++
		if c.keep && !hide {
			heap.Push(&rs.q, rankedHit{rank{c.m.Field, c.m.Boundary, ob.s.when[r.st.hits[h].d], ob.key, r.st.hits[h].d}, h})
		}
	}
}
