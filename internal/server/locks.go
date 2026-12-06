// SPDX-License-Identifier: MIT OR Apache-2.0

package server

import (
	"context"
	"slices"
	"sync/atomic"

	"github.com/paps-jp/pinion/internal/dlock"
	"github.com/paps-jp/pinion/internal/storage/erasure"
)

// The lock service of a distributed deployment is a group of nodes: a lock
// needs a majority of them. It is the nodes of the first pool until that
// pool is decommissioned; then the group moves to the nodes of the remaining
// pools in two steps recorded in pools.json, each taken by every node before
// the next:
//
//  1. joint: a lock needs a majority of the old group and of the new one,
//  2. new: a lock needs a majority of the new group.
//
// Two nodes are never more than one step apart, and the groups of
// neighbouring steps share a majority, so a key is never locked twice.

// lockSwitch is the lock service; its groups change while the deployment
// runs.
type lockSwitch struct {
	cur atomic.Pointer[lockGroups]
}

type lockGroups struct {
	nodes [][]string // the groups, by node URL (for comparison)
	// locker asks every node of the groups once and needs a majority of
	// each group. Locking the groups one after the other (each with its own
	// owner) made a node of both groups refuse the second grant, so every
	// lock taken while the service moved waited for its timeout.
	locker *dlock.Locker
}

// Lock takes resource on a majority of every group and returns the function
// that releases it.
func (s *lockSwitch) Lock(ctx context.Context, resource string) (func(), error) {
	return s.cur.Load().locker.Lock(ctx, resource)
}

// setLockGroups makes the lock service use groups (each a list of node
// URLs); it does nothing when they did not change.
func (c *cluster) setLockGroups(groups [][]string) {
	if cur := c.locker.cur.Load(); cur != nil && slices.EqualFunc(cur.nodes, groups, slices.Equal[[]string]) {
		return
	}
	v := c.view()
	g := &lockGroups{nodes: groups}
	l := &dlock.Locker{OnLost: func(res string) {
		c.log.Warn("lost the distributed lock quorum while holding a lock", "resource", res)
	}}
	var urls []string // the members of l.Nodes, each once
	for _, nodes := range groups {
		var idx []int
		for _, n := range nodes {
			if i := slices.Index(urls, n); i >= 0 {
				idx = append(idx, i)
				continue
			}
			var member dlock.Node
			if n == c.selfURL {
				member = c.locks
			} else if i := slices.Index(v.nodes, n); i >= 0 {
				member = dlock.Remote{C: v.clients[i]}
			} else if cl := c.clientFor(n); cl != nil {
				member = dlock.Remote{C: cl} // a witness: it holds locks but no drive
			} else {
				c.log.Warn("a node of the lock group is not in the deployment", "node", n)
				continue
			}
			idx = append(idx, len(urls))
			urls = append(urls, n)
			l.Nodes = append(l.Nodes, member)
		}
		l.Groups = append(l.Groups, idx)
	}
	g.locker = l
	if old := c.locker.cur.Load(); old != nil {
		c.log.Info("lock group changed", "groups", groups)
	}
	c.locker.cur.Store(g)
}

// lockGroupsOf returns the lock groups pools.json records (nil: the nodes
// of the first drive group, as at startup).
func lockGroupsOf(reg *erasure.Registry) [][]string {
	if reg == nil || len(reg.LockNodes) == 0 {
		return nil
	}
	out := [][]string{reg.LockNodes}
	if len(reg.LockNodesNext) > 0 {
		out = append(out, reg.LockNodesNext)
	}
	return out
}

// applyLocks takes the lock groups of pools.json.
func (c *cluster) applyLocks(reg *erasure.Registry) {
	if g := lockGroupsOf(reg); g != nil {
		c.setLockGroups(g)
	}
}
