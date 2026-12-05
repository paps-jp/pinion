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
	nodes  [][]string // the groups, by node URL (for comparison)
	groups []*dlock.Locker
}

// Lock takes resource on every group (in order, so that two writers never
// wait for each other) and returns the function that releases it.
func (s *lockSwitch) Lock(ctx context.Context, resource string) (func(), error) {
	g := s.cur.Load()
	var unlocks []func()
	release := func() {
		for i := len(unlocks) - 1; i >= 0; i-- {
			unlocks[i]()
		}
	}
	for _, l := range g.groups {
		u, err := l.Lock(ctx, resource)
		if err != nil {
			release()
			return nil, err
		}
		unlocks = append(unlocks, u)
	}
	return release, nil
}

// setLockGroups makes the lock service use groups (each a list of node
// URLs); it does nothing when they did not change.
func (c *cluster) setLockGroups(groups [][]string) {
	if cur := c.locker.cur.Load(); cur != nil && slices.EqualFunc(cur.nodes, groups, slices.Equal[[]string]) {
		return
	}
	v := c.view()
	g := &lockGroups{nodes: groups}
	for _, nodes := range groups {
		var members []dlock.Node
		for _, n := range nodes {
			if n == c.selfURL {
				members = append(members, c.locks)
				continue
			}
			i := slices.Index(v.nodes, n)
			if i < 0 {
				// A witness: it holds locks but no drive.
				if cl := c.clientFor(n); cl != nil {
					members = append(members, dlock.Remote{C: cl})
					continue
				}
				c.log.Warn("a node of the lock group is not in the deployment", "node", n)
				continue
			}
			members = append(members, dlock.Remote{C: v.clients[i]})
		}
		g.groups = append(g.groups, &dlock.Locker{Nodes: members, OnLost: func(res string) {
			c.log.Warn("lost the distributed lock quorum while holding a lock", "resource", res)
		}})
	}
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
