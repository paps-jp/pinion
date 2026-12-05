// SPDX-License-Identifier: MIT OR Apache-2.0

package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/paps-jp/pinion/internal/admin"
	"github.com/paps-jp/pinion/internal/rpc"
	"github.com/paps-jp/pinion/internal/storage/erasure"
)

// In a distributed deployment pools.json has one writer, the metadata
// (Raft) leader: pool additions, decommissions and their cancellation are
// forwarded to it, and it runs the decommissions (a new leader resumes
// them). The other nodes read pools.json when the leader announces a new
// revision, or when a peer reports one at the next ping.

const (
	mPoolOp = "/pinion.peer.v1.Peer/PoolOp"
	// mPrepareDrives asks a node to serve its drives of a pool about to be
	// added (directories on the node's disks), so that the node adding the
	// pool can format them.
	mPrepareDrives = "/pinion.peer.v1.Peer/PrepareDrives"
)

type poolOp struct {
	Op        string   `json:"op"` // add, decommission, cancel
	Index     int      `json:"index,omitempty"`
	Endpoints []string `json:"endpoints,omitempty"`
	Parity    int      `json:"parity,omitempty"` // add: 0 for the default
	Tier      string   `json:"tier,omitempty"`   // tier: "cold" or ""
}

// registerPoolOps serves the pool operations forwarded by other nodes.
func (c *cluster) registerPoolOps() {
	c.srv.Unary(mPrepareDrives, func(ctx context.Context, b []byte) ([]byte, error) {
		var urls []string
		if err := json.Unmarshal(b, &urls); err != nil || len(urls) == 0 {
			return nil, rpc.Errorf(rpc.InvalidArgument, "expected the drive URLs of the pool")
		}
		in := c.inst.Load()
		if in == nil {
			// A node waiting to be added serves the drives it was started
			// with already.
			if c.servesOwn(urls) {
				return nil, nil
			}
			return nil, rpc.Errorf(rpc.Unavailable, "the node is starting")
		}
		if _, err := c.addEndpoints(urls, in.cfg.Fsync); err != nil {
			return nil, rpc.Errorf(rpc.InvalidArgument, "%v", err)
		}
		return nil, nil
	})
	c.srv.Unary(mPoolOp, func(ctx context.Context, b []byte) ([]byte, error) {
		in := c.inst.Load()
		if in == nil {
			return nil, rpc.Errorf(rpc.Unavailable, "the node is starting")
		}
		var op poolOp
		if err := json.Unmarshal(b, &op); err != nil {
			return nil, rpc.Errorf(rpc.InvalidArgument, "%v", err)
		}
		return nil, poolOpStatus(in.runPoolOp(ctx, op))
	})
}

// servesOwn reports whether this node serves every drive of its own among
// urls.
func (c *cluster) servesOwn(urls []string) bool {
	if len(c.standby) > 0 {
		return true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, u := range urls {
		base, _, err := endpointBase(u)
		if err != nil {
			return false
		}
		if base == c.selfURL {
			if _, ok := c.driveOf[u]; !ok {
				return false
			}
		}
	}
	return true
}

// poolOpStatus carries the admin error kinds over the RPC.
func poolOpStatus(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, admin.ErrPoolInvalid):
		return rpc.Errorf(rpc.InvalidArgument, "%v", err)
	case errors.Is(err, admin.ErrNoSuchPool):
		return rpc.Errorf(rpc.NotFound, "%v", err)
	case errors.Is(err, admin.ErrPoolConflict):
		return rpc.Errorf(9, "%v", err) // FAILED_PRECONDITION
	}
	return rpc.Errorf(rpc.Internal, "%v", err)
}

func poolOpError(err error) error {
	var e *rpc.Error
	if !errors.As(err, &e) {
		return err
	}
	switch e.Code {
	case rpc.InvalidArgument:
		return fmt.Errorf("%w: %s", admin.ErrPoolInvalid, e.Msg)
	case rpc.NotFound:
		return fmt.Errorf("%w: %s", admin.ErrNoSuchPool, e.Msg)
	case 9:
		return fmt.Errorf("%w: %s", admin.ErrPoolConflict, e.Msg)
	}
	return errors.New(e.Msg)
}

// runPoolOp runs op on this node.
func (in *Instance) runPoolOp(ctx context.Context, op poolOp) error {
	m := in.poolMgr()
	switch op.Op {
	case "add":
		return in.AddPoolParity(ctx, op.Endpoints, op.Parity)
	case "decommission":
		return m.Decommission(ctx, op.Index)
	case "cancel":
		return m.Cancel(ctx, op.Index)
	case "tier":
		return m.SetTier(ctx, op.Index, op.Tier)
	case "locks":
		// The lock group follows the nodes in use and the witnesses.
		m.moveLocks(ctx)
		return nil
	}
	return fmt.Errorf("%w: unknown pool operation %q", admin.ErrPoolInvalid, op.Op)
}

// poolOp runs op on the metadata leader (here when this node leads, or in a
// deployment of one node).
func (in *Instance) poolOp(ctx context.Context, op poolOp) error {
	c := in.cluster
	if c == nil || c.raft == nil {
		return in.runPoolOp(ctx, op)
	}
	for deadline := time.Now().Add(10 * time.Second); ; {
		st := c.raft.Status()
		if st.State == "leader" {
			return in.runPoolOp(ctx, op)
		}
		if cl := c.clientFor(st.Leader); cl != nil {
			raw, _ := json.Marshal(op)
			_, err := cl.Unary(ctx, mPoolOp, raw)
			return poolOpError(err)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%w: no metadata leader is elected (do most nodes run?)", admin.ErrPoolConflict)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// leadDecommissions runs the decommissions recorded in pools.json while this
// node leads the metadata group, and stops them when it no longer does.
func (m *poolManager) leadDecommissions(ctx context.Context) {
	t := time.NewTicker(3 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		lead := m.cl.raft != nil && m.cl.raft.Status().State == "leader"
		var start []int
		m.mu.Lock()
		for _, e := range m.reg.Pools {
			running := m.cancel[e.Index] != nil
			switch {
			case e.State != erasure.PoolDecommissioning || m.position(e.Index) < 0:
			case lead && !running:
				start = append(start, e.Index)
			case !lead && running:
				m.cancel[e.Index]()
				delete(m.cancel, e.Index)
			}
		}
		unfinished := len(m.reg.LockNodesNext) > 0
		m.mu.Unlock()
		for _, i := range start {
			m.log.Info("running the decommission of a pool (this node leads the cluster metadata)", "pool", i)
			m.run(i)
		}
		if lead && unfinished {
			m.moveLocks(ctx) // a switch of the lock group that a former leader left half done
		}
	}
}

// finishDistributed runs after a pool of a distributed deployment is
// decommissioned: the lock service moves off its nodes, and the nodes that
// have no drive left leave the metadata group.
func (m *poolManager) finishDistributed(ctx context.Context, index int) {
	m.announce(ctx)
	// This node writes pools.json and does not read it back: it records the
	// pools without the decommissioned one in its cluster.json itself.
	m.mu.Lock()
	drop := decommissioned(m.reg)
	m.mu.Unlock()
	m.cl.saveTopologyWithout(drop)
	m.moveLocks(ctx)
	keep := m.nodesInUse()
	var gone []string
	for _, n := range m.cl.view().nodes {
		if !slices.Contains(keep, n) {
			gone = append(gone, n)
		}
	}
	// This node last: removing itself ends its leadership.
	slices.SortStableFunc(gone, func(a, b string) int {
		switch {
		case a == m.cl.selfURL:
			return 1
		case b == m.cl.selfURL:
			return -1
		}
		return 0
	})
	for _, n := range gone {
		if st := m.cl.raft.Status(); !st.Config.IsMember(n) {
			continue
		}
		var err error
		for try := 0; try < 50; try++ { // one membership change at a time: wait for the previous one
			if err = m.cl.removeMember(ctx, n); err == nil || !strings.Contains(err.Error(), "pending") && !strings.Contains(err.Error(), "one voter at a time") {
				break
			}
			time.Sleep(200 * time.Millisecond)
		}
		if err != nil {
			m.log.Warn("could not remove the node of a decommissioned pool from the metadata group; `pinion cluster remove` does it", "node", n, "err", err)
		} else {
			m.log.Info("node of a decommissioned pool left the cluster metadata; it can be turned off", "node", n, "pool", index)
		}
	}
}

// nodesInUse returns the nodes with drives in a pool that is not
// decommissioned, in pool order.
// lockTarget is the lock group the deployment should have: the nodes that
// hold drives (at most five), then the witnesses, which break the tie of an
// even number of machines (at most five in all).
func (m *poolManager) lockTarget() []string {
	out := m.nodesInUse()
	if len(out) > 5 {
		out = out[:5]
	}
	if len(out) == 0 {
		return nil
	}
	for _, w := range m.cl.witnessNodes() {
		if len(out) < 5 && !slices.Contains(out, w) {
			out = append(out, w)
		}
	}
	return out
}

func (m *poolManager) nodesInUse() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	entries := append([]erasure.PoolEntry(nil), m.reg.Pools...)
	slices.SortFunc(entries, func(a, b erasure.PoolEntry) int { return a.Index - b.Index })
	var out []string
	for _, e := range entries {
		if e.State == erasure.PoolDecommissioned {
			continue
		}
		eps := e.Endpoints
		if len(eps) == 0 { // a pool added on the command line: its drives here
			list := m.cl.view().list
			for _, r := range m.runs {
				if r.entry != nil && r.entry.Anchor == e.Anchor && r.start+r.n <= len(list) {
					eps = append(eps, list[r.start:r.start+r.n]...)
				}
			}
		}
		for _, n := range m.cl.nodesOf(eps) {
			if !slices.Contains(out, n) {
				out = append(out, n)
			}
		}
	}
	return out
}

// moveLocks moves the lock service off the nodes that hold no drive any
// more (see locks.go): joint, then new, each once every node took it.
func (m *poolManager) moveLocks(ctx context.Context) {
	cur := m.cl.locker.cur.Load().nodes
	old := cur[0] // with two groups, a switch left half done: it goes on to the target below
	next := m.lockTarget()
	if len(next) == 0 {
		return
	}
	same := len(old) == len(next)
	for _, n := range next {
		same = same && slices.Contains(old, n)
	}
	if same && len(cur) == 1 {
		return
	}
	step := func(fn func(reg *erasure.Registry)) error {
		if err := m.mutate(ctx, nil, func(reg *erasure.Registry) error { fn(reg); return nil }); err != nil {
			return err
		}
		m.mu.Lock()
		m.cl.applyLocks(m.reg)
		m.mu.Unlock()
		m.announce(ctx)
		return m.cl.waitRevs(ctx, m.cl.rev.Load(), time.Minute)
	}
	if err := step(func(reg *erasure.Registry) { reg.LockNodes, reg.LockNodesNext = old, next }); err != nil {
		m.log.Warn("the lock service waits for every node before it moves to the remaining nodes; retrying", "err", err)
		return
	}
	if err := step(func(reg *erasure.Registry) { reg.LockNodes, reg.LockNodesNext = next, nil }); err != nil {
		m.log.Warn("the lock service moved to the remaining nodes, but not every node confirmed it yet", "err", err)
		return
	}
	m.log.Info("the lock service moved to the remaining nodes", "nodes", next)
}
