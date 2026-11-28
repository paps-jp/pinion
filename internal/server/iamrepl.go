// SPDX-License-Identifier: MIT OR Apache-2.0

package server

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/paps-jp/pinion/internal/admin"
)

// iamReplicator replicates the IAM state of a cluster node through the
// metadata log. A change is made in the local store, then proposed as a
// compare-and-swap on the committed state it was based on: a change made
// at the same time on another node conflicts (the admin request fails with
// 409) instead of silently overwriting it. One worker proposes the newest
// local state and retries until it is committed, so no change is lost to a
// leader election.
type iamReplicator struct {
	c   *cluster
	log *slog.Logger

	mu        sync.Mutex
	pending   []byte
	pendRev   int64
	saved     int64 // newest local revision
	base      int64 // committed revision the local state is built on
	confirmed int64 // newest local revision that was committed
	rejected  int64 // newest local revision that lost to another change
	changed   chan struct{}
	wake      chan struct{}
}

// ErrIAMConflict reports an IAM change that lost to a concurrent change
// made on another node.
var ErrIAMConflict = admin.ErrIAMConflict

func newIAMReplicator(c *cluster, base int64) *iamReplicator {
	return &iamReplicator{c: c, log: c.log, base: base, changed: make(chan struct{}), wake: make(chan struct{}, 1)}
}

func (r *iamReplicator) notifyLocked() {
	close(r.changed)
	r.changed = make(chan struct{})
}

// save is the store's OnSave hook (called with the store locked).
func (r *iamReplicator) save(sealed []byte, rev int64) {
	r.mu.Lock()
	r.pending, r.pendRev = sealed, rev
	r.saved = max(r.saved, rev)
	r.mu.Unlock()
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// ownCommit reports whether a committed revision of this node is already
// reflected in the local store (no import needed).
func (r *iamReplicator) ownCommit(rev int64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.base = rev
	if rev > r.confirmed {
		r.confirmed = rev
		r.notifyLocked()
	}
	return r.saved >= rev
}

// imported records that the local store took another node's committed
// state: local changes not yet committed are gone and will be reported
// as conflicts.
func (r *iamReplicator) imported(rev int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.base = rev
	if r.pending != nil {
		r.rejected = max(r.rejected, r.pendRev)
		r.pending = nil
	}
	if r.saved > r.confirmed {
		r.rejected = max(r.rejected, r.saved)
	}
	r.notifyLocked()
}

// run proposes pending changes until ctx ends.
func (r *iamReplicator) run(ctx context.Context) {
	backoff := 100 * time.Millisecond
	for {
		r.mu.Lock()
		val, rev, base := r.pending, r.pendRev, r.base
		r.mu.Unlock()
		if val == nil {
			select {
			case <-ctx.Done():
				return
			case <-r.wake:
				continue
			}
		}
		err := r.c.propose(ctx, encodeCASCmd("iam", val, base, rev, r.c.nodes[r.c.self]))
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			r.log.Warn("IAM change not replicated yet; retrying", "err", err, "in", backoff)
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			backoff = min(2*backoff, 5*time.Second)
			continue
		}
		backoff = 100 * time.Millisecond
		res := r.c.meta.casResult(r.c.nodes[r.c.self])
		r.mu.Lock()
		if r.pendRev == rev {
			r.pending = nil
		}
		if res.rev == rev && !res.ok {
			r.rejected = max(r.rejected, rev)
			r.log.Warn("an IAM change lost to a concurrent change on another node", "rev", rev)
			r.notifyLocked()
		}
		r.mu.Unlock()
	}
}

// wait blocks until the newest local change is committed, or reports a
// conflict.
func (r *iamReplicator) wait(ctx context.Context) error {
	r.mu.Lock()
	target := r.saved
	r.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for {
		r.mu.Lock()
		confirmed, rejected, ch := r.confirmed, r.rejected, r.changed
		r.mu.Unlock()
		switch {
		case confirmed >= target:
			return nil
		case rejected >= target:
			return ErrIAMConflict
		}
		select {
		case <-ctx.Done():
			return errors.New("the change is saved on this node but not yet replicated to the cluster (no metadata quorum); it is retried in the background")
		case <-ch:
		}
	}
}
