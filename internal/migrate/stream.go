// SPDX-License-Identifier: MIT OR Apache-2.0

package migrate

import (
	"context"
	"sync"

	"github.com/paps-jp/pinion/internal/client"
)

// Listings are consumed as streams in key order, so a bucket of any size is
// compared with the target in constant memory (a merge of two sorted
// sequences) instead of an index of the whole target.

// objIter streams a listing.
type objIter struct {
	ch     chan client.Object
	cancel context.CancelFunc
	err    error // valid once ok is false
	cur    client.Object
	ok     bool
}

func listObjects(ctx context.Context, c *client.Client, bucket, prefix, delim, after string) *objIter {
	ctx, cancel := context.WithCancel(ctx)
	it := &objIter{ch: make(chan client.Object, 2048), cancel: cancel}
	go func() {
		defer close(it.ch)
		it.err = c.ListFrom(ctx, bucket, prefix, delim, after, func(pg client.ListPage) error {
			for _, o := range pg.Objects {
				select {
				case it.ch <- o:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			return nil
		})
	}()
	it.next()
	return it
}

func (it *objIter) next() { it.cur, it.ok = <-it.ch }

func (it *objIter) close() {
	it.cancel()
	for range it.ch {
	}
}

// versionGroup is the history of one key, oldest first.
type versionGroup struct {
	key string
	vs  []client.Version
}

// groupIter streams a versions listing grouped by key.
type groupIter struct {
	ch     chan versionGroup
	cancel context.CancelFunc
	err    error
	cur    versionGroup
	ok     bool
}

func listGroups(ctx context.Context, c *client.Client, bucket, prefix, delim, after string) *groupIter {
	ctx, cancel := context.WithCancel(ctx)
	it := &groupIter{ch: make(chan versionGroup, 256), cancel: cancel}
	go func() {
		defer close(it.ch)
		var g versionGroup
		emit := func() error {
			if g.key == "" && len(g.vs) == 0 {
				return nil
			}
			for i, j := 0, len(g.vs)-1; i < j; i, j = i+1, j-1 { // S3 lists newest first
				g.vs[i], g.vs[j] = g.vs[j], g.vs[i]
			}
			select {
			case it.ch <- g:
			case <-ctx.Done():
				return ctx.Err()
			}
			g = versionGroup{}
			return nil
		}
		err := c.ListVersionsFrom(ctx, bucket, prefix, delim, after, func(v client.Version) error {
			if len(g.vs) > 0 && v.Key != g.key {
				if err := emit(); err != nil {
					return err
				}
			}
			g.key = v.Key
			g.vs = append(g.vs, v)
			return nil
		})
		if err == nil {
			err = emit()
		}
		it.err = err
	}()
	it.next()
	return it
}

func (it *groupIter) next() { it.cur, it.ok = <-it.ch }

func (it *groupIter) close() {
	it.cancel()
	for range it.ch {
	}
}

// watermark tracks the last key up to which every key of a stream has been
// handled, while work completes out of order. After a failure it stops
// advancing (and stops tracking), so a resumed run starts before the
// failed key.
type watermark struct {
	mu    sync.Mutex
	base  int64
	keys  []string
	done  []bool
	mark  string
	stuck bool
	next  int64
}

func newWatermark(after string) *watermark { return &watermark{mark: after} }

// add registers the next key in stream order and returns its ticket.
func (w *watermark) add(key string) int64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	seq := w.next
	w.next++
	if !w.stuck {
		w.keys = append(w.keys, key)
		w.done = append(w.done, false)
	}
	return seq
}

// complete marks a ticket handled (ok) or failed.
func (w *watermark) complete(seq int64, ok bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stuck {
		return
	}
	if !ok {
		w.stuck = true
		w.keys, w.done = nil, nil
		return
	}
	w.done[seq-w.base] = true
	n := 0
	for n < len(w.done) && w.done[n] {
		n++
	}
	if n > 0 {
		w.mark = w.keys[n-1]
		w.keys, w.done = w.keys[n:], w.done[n:]
		w.base += int64(n)
	}
}

// get returns the watermark and whether a failure stopped it.
func (w *watermark) get() (string, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.mark, w.stuck
}
