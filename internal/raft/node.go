// SPDX-License-Identifier: MIT OR Apache-2.0

package raft

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"
)

// FSM is the replicated state machine.
type FSM interface {
	// Apply applies a committed normal entry.
	Apply(e Entry)
	// Snapshot returns the full state.
	Snapshot() ([]byte, error)
	// Restore replaces the state with a snapshot.
	Restore(data []byte) error
}

// Transport delivers messages to other nodes (best effort, asynchronous).
type Transport interface {
	Send(m Message)
}

// NodeConfig configures a Node.
type NodeConfig struct {
	ID        string
	Dir       string
	Fsync     bool
	Bootstrap Config
	FSM       FSM
	Transport Transport
	// Tick is the logical clock period (default 50ms; elections take 10-20
	// ticks, heartbeats every 2 ticks).
	Tick time.Duration
	// SnapshotEvery compacts the log after that many applied entries.
	SnapshotEvery uint64
	Log           *slog.Logger
	// NoCampaign: the node votes but never stands for election (Options).
	NoCampaign bool
}

// ErrDropped reports a proposal that was overwritten by another leader.
var ErrDropped = errors.New("raft: the proposal was dropped by a leader change; retry")

// ErrStopped reports a stopped node.
var ErrStopped = errors.New("raft: node stopped")

type proposal struct {
	data []byte
	conf *Config
	done chan error
	idx  chan uint64
}

type transfer struct {
	to   string
	done chan error
}

type waiter struct {
	term uint64
	done chan error
}

// Node runs a Core.
type Node struct {
	cfg   NodeConfig
	core  *Core
	store *FileStorage

	recvc chan Message
	propc chan proposal
	tranc chan transfer
	stop  chan struct{}
	done  chan struct{}

	mu       sync.Mutex
	status   Status
	progress map[string]uint64
	applied  uint64
	appliedC chan struct{} // closed and replaced on every apply

	waiters map[uint64]waiter // loop goroutine only
}

// StartNode opens the storage and starts the node.
func StartNode(cfg NodeConfig) (*Node, error) {
	if cfg.Tick <= 0 {
		cfg.Tick = 50 * time.Millisecond
	}
	if cfg.SnapshotEvery == 0 {
		cfg.SnapshotEvery = 1000
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	st, err := OpenStorage(cfg.Dir, cfg.Fsync)
	if err != nil {
		return nil, err
	}
	hs, snap, ents, err := st.Load()
	if err != nil {
		st.Close()
		return nil, err
	}
	if snap != nil {
		if err := cfg.FSM.Restore(snap.Data); err != nil {
			st.Close()
			return nil, err
		}
	}
	// The core seeds its election timeouts from a random source. A seed
	// from the clock is the same for nodes started at the same moment
	// (in-process clusters, a coarse clock): they would time out together
	// and split every vote.
	core := NewCore(cfg.ID, Restore{Hard: hs, Snapshot: snap, Entries: ents, Bootstrap: cfg.Bootstrap}, Options{NoCampaign: cfg.NoCampaign})
	n := &Node{cfg: cfg, core: core, store: st, recvc: make(chan Message, 4096), propc: make(chan proposal), tranc: make(chan transfer),
		stop: make(chan struct{}), done: make(chan struct{}), waiters: map[uint64]waiter{}, appliedC: make(chan struct{})}
	if snap != nil {
		n.applied = snap.Index
	}
	n.status = core.Status()
	go n.run()
	return n, nil
}

// Step delivers a message from another node.
func (n *Node) Step(m Message) {
	select {
	case n.recvc <- m:
	default: // overloaded: drop, Raft retries
	}
}

// Status returns the node status.
func (n *Node) Status() Status {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.status
}

// Progress returns the replicated index of every member (leader only).
func (n *Node) Progress() map[string]uint64 {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := map[string]uint64{}
	for k, v := range n.progress {
		out[k] = v
	}
	return out
}

// Applied returns the last applied index.
func (n *Node) Applied() uint64 {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.applied
}

// WaitApplied blocks until index is applied locally.
func (n *Node) WaitApplied(ctx context.Context, index uint64) error {
	for {
		n.mu.Lock()
		if n.applied >= index {
			n.mu.Unlock()
			return nil
		}
		c := n.appliedC
		n.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-n.done:
			return ErrStopped
		case <-c:
		}
	}
}

// Propose replicates data; it returns once the entry is applied on this node
// (which must be the leader, otherwise ErrNotLeader).
func (n *Node) Propose(ctx context.Context, data []byte) (uint64, error) {
	return n.propose(ctx, proposal{data: data})
}

// ProposeConfig changes the membership (one voter at a time).
func (n *Node) ProposeConfig(ctx context.Context, c Config) error {
	_, err := n.propose(ctx, proposal{conf: &c})
	return err
}

func (n *Node) propose(ctx context.Context, p proposal) (uint64, error) {
	p.done = make(chan error, 1)
	p.idx = make(chan uint64, 1)
	select {
	case n.propc <- p:
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-n.done:
		return 0, ErrStopped
	}
	var idx uint64
	select {
	case idx = <-p.idx:
	case err := <-p.done:
		return 0, err
	case <-n.done:
		return 0, ErrStopped
	}
	select {
	case err := <-p.done:
		return idx, err
	case <-ctx.Done():
		return idx, ctx.Err()
	case <-n.done:
		return idx, ErrStopped
	}
}

// TransferLeadership hands the leader's role to the voter to (see
// Core.TransferLeadership) and waits until another node leads, or ctx ends.
func (n *Node) TransferLeadership(ctx context.Context, to string) error {
	t := transfer{to: to, done: make(chan error, 1)}
	select {
	case n.tranc <- t:
	case <-ctx.Done():
		return ctx.Err()
	case <-n.done:
		return ErrStopped
	}
	if err := <-t.done; err != nil {
		return err
	}
	tick := time.NewTicker(n.cfg.Tick)
	defer tick.Stop()
	for {
		if st := n.Status(); st.Leader != "" && st.Leader != n.cfg.ID {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-n.done:
			return ErrStopped
		case <-tick.C:
		}
	}
}

// Stop stops the node.
func (n *Node) Stop() {
	select {
	case <-n.stop:
	default:
		close(n.stop)
	}
	<-n.done
	n.store.Close()
}

func (n *Node) run() {
	defer close(n.done)
	t := time.NewTicker(n.cfg.Tick)
	defer t.Stop()
	for {
		select {
		case <-n.stop:
			for _, w := range n.waiters {
				w.done <- ErrStopped
			}
			return
		case <-t.C:
			n.core.Tick()
		case m := <-n.recvc:
			n.core.Step(m)
		case t := <-n.tranc:
			t.done <- n.core.TransferLeadership(t.to)
		case p := <-n.propc:
			var idx uint64
			var err error
			if p.conf != nil {
				idx, err = n.core.ProposeConfig(*p.conf)
			} else {
				idx, err = n.core.Propose(p.data)
			}
			if err != nil {
				p.done <- err
			} else {
				p.idx <- idx
				n.waiters[idx] = waiter{term: n.core.term, done: p.done}
			}
		}
		if err := n.handleReady(); err != nil {
			n.cfg.Log.Error("raft storage failed; stopping the node", "err", err)
			for _, w := range n.waiters {
				w.done <- err
			}
			return
		}
	}
}

func (n *Node) handleReady() error {
	for n.core.HasReady() {
		rd := n.core.Ready()
		if rd.Snapshot != nil {
			if err := n.store.SaveSnapshot(rd.Snapshot, nil); err != nil {
				return err
			}
			if err := n.cfg.FSM.Restore(rd.Snapshot.Data); err != nil {
				return err
			}
		}
		if rd.HardDirty {
			if err := n.store.SaveHard(rd.Hard); err != nil {
				return err
			}
		}
		if err := n.store.Append(rd.Entries); err != nil {
			return err
		}
		for _, m := range rd.Messages {
			if m.To != n.cfg.ID {
				n.cfg.Transport.Send(m)
			}
		}
		for _, e := range rd.Committed {
			if e.Type == EntryNormal {
				n.cfg.FSM.Apply(e)
			}
			if w, ok := n.waiters[e.Index]; ok {
				delete(n.waiters, e.Index)
				if w.term == e.Term {
					w.done <- nil
				} else {
					w.done <- ErrDropped
				}
			}
		}
		n.core.Advance(rd)
		n.mu.Lock()
		n.status = n.core.Status()
		if n.core.state == Leader {
			n.progress = n.core.Progress()
		} else {
			n.progress = nil
		}
		if n.core.applied > n.applied || rd.Snapshot != nil {
			n.applied = n.core.applied
			close(n.appliedC)
			n.appliedC = make(chan struct{})
		}
		n.mu.Unlock()
	}
	// Proposals waiting for an index that a new leader will never commit
	// with our term fail fast once we are no longer the leader.
	if n.core.state != Leader {
		for idx, w := range n.waiters {
			if w.term != n.core.term {
				delete(n.waiters, idx)
				w.done <- ErrDropped
			}
		}
	}
	// Compact the log.
	if n.core.applied-n.core.snapIdx >= n.cfg.SnapshotEvery && n.core.confIndex <= n.core.applied {
		data, err := n.cfg.FSM.Snapshot()
		if err != nil {
			return err
		}
		if err := n.core.Compact(n.core.applied, data); err != nil {
			return nil // a config change is in progress; try later
		}
		if err := n.store.SaveSnapshot(n.core.snap, n.core.ents); err != nil {
			return err
		}
	}
	return nil
}
