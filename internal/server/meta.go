// SPDX-License-Identifier: MIT OR Apache-2.0

package server

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/paps-jp/pinion/internal/proto"
	"github.com/paps-jp/pinion/internal/raft"
	"github.com/paps-jp/pinion/internal/rpc"
)

// Cluster metadata replicated with Raft: a small key-value map. Keys in use:
//
//	iam            the IAM state, sealed under the root secret
//	members/<url>  node records written by `pinion cluster join`
//
// Object data and per-bucket settings are not in Raft: they live on the
// erasure-coded drives.

const (
	metaSet    = 1
	metaDelete = 2
	// metaCAS sets a key only if its committed revision is the proposal's
	// base revision (IAM: concurrent changes on two nodes conflict instead
	// of overwriting each other).
	metaCAS = 3
)

// casResult is the outcome of a node's last compare-and-swap proposal.
type casResult struct {
	rev int64
	ok  bool
}

// applyInfo describes an applied command.
type applyInfo struct {
	cas      bool
	proposer string
	rev      int64
}

func revKey(key string) string { return key + "#rev" }

func encodeCASCmd(key string, val []byte, base, rev int64, proposer string) []byte {
	e := proto.NewEncoder(len(key) + len(val) + 48)
	e.Uint64(1, metaCAS)
	e.String(2, key)
	e.BytesField(3, val)
	e.Uint64(4, uint64(base))
	e.Uint64(5, uint64(rev))
	e.String(6, proposer)
	return e.Bytes()
}

type metaFSM struct {
	mu      sync.RWMutex
	kv      map[string][]byte
	onApply func(key string, val []byte, info applyInfo)
	results map[string]casResult // proposer -> last CAS outcome
}

// committedRev returns the revision recorded for key by CAS commands.
func (f *metaFSM) committedRev(key string) int64 {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.revLocked(key)
}

func (f *metaFSM) revLocked(key string) int64 {
	b := f.kv[revKey(key)]
	if len(b) != 8 {
		return 0
	}
	return int64(binary.BigEndian.Uint64(b))
}

// casResult returns the outcome of proposer's last CAS command.
func (f *metaFSM) casResult(proposer string) casResult {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.results[proposer]
}

func encodeMetaCmd(op int, key string, val []byte) []byte {
	e := proto.NewEncoder(len(key) + len(val) + 16)
	e.Uint64(1, uint64(op))
	e.String(2, key)
	e.BytesField(3, val)
	return e.Bytes()
}

func (f *metaFSM) Apply(e raft.Entry) {
	var op int
	var key, proposer string
	var val []byte
	var base, rev int64
	if proto.Decode(e.Data, func(fl proto.Field) error {
		switch fl.Num {
		case 1:
			op = int(fl.U)
		case 2:
			key = fl.String()
		case 3:
			val = append([]byte(nil), fl.B...)
		case 4:
			base = int64(fl.U)
		case 5:
			rev = int64(fl.U)
		case 6:
			proposer = fl.String()
		}
		return nil
	}) != nil {
		return
	}
	f.mu.Lock()
	info := applyInfo{}
	switch op {
	case metaSet:
		f.kv[key] = val
	case metaDelete:
		delete(f.kv, key)
		val = nil
	case metaCAS:
		if f.results == nil {
			f.results = map[string]casResult{}
		}
		if f.revLocked(key) != base {
			f.results[proposer] = casResult{rev: rev}
			f.mu.Unlock()
			return // stale: based on an older committed state
		}
		f.kv[key] = val
		var rb [8]byte
		binary.BigEndian.PutUint64(rb[:], uint64(rev))
		f.kv[revKey(key)] = rb[:]
		f.results[proposer] = casResult{rev: rev, ok: true}
		info = applyInfo{cas: true, proposer: proposer, rev: rev}
	}
	cb := f.onApply
	f.mu.Unlock()
	if cb != nil {
		cb(key, val, info)
	}
}

func (f *metaFSM) Snapshot() ([]byte, error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	keys := make([]string, 0, len(f.kv))
	for k := range f.kv {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	e := proto.NewEncoder(256)
	for _, k := range keys {
		e.Message(1, func(m *proto.Encoder) {
			m.String(1, k)
			m.BytesField(2, f.kv[k])
		})
	}
	return e.Bytes(), nil
}

func (f *metaFSM) Restore(b []byte) error {
	kv := map[string][]byte{}
	err := proto.Decode(b, func(fl proto.Field) error {
		if fl.Num != 1 {
			return nil
		}
		var k string
		var v []byte
		err := proto.Decode(fl.B, func(g proto.Field) error {
			switch g.Num {
			case 1:
				k = g.String()
			case 2:
				v = append([]byte(nil), g.B...)
			}
			return nil
		})
		kv[k] = v
		return err
	})
	if err != nil {
		return err
	}
	f.mu.Lock()
	f.kv = kv
	cb := f.onApply
	f.mu.Unlock()
	if cb != nil {
		for k, v := range kv {
			info := applyInfo{}
			if len(kv[revKey(k)]) == 8 {
				info = applyInfo{cas: true, rev: int64(binary.BigEndian.Uint64(kv[revKey(k)]))}
			}
			cb(k, v, info)
		}
	}
	return nil
}

func (f *metaFSM) get(key string) ([]byte, bool) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	v, ok := f.kv[key]
	return v, ok
}

func (f *metaFSM) prefix(p string) map[string][]byte {
	f.mu.RLock()
	defer f.mu.RUnlock()
	out := map[string][]byte{}
	for k, v := range f.kv {
		if len(k) >= len(p) && k[:len(p)] == p {
			out[k] = v
		}
	}
	return out
}

// ---------------------------------------------------------------- transport

const (
	mRaftMessage = "/pinion.raft.v1.Raft/Message"
	mRaftPropose = "/pinion.raft.v1.Raft/Propose"
	mRaftConfig  = "/pinion.raft.v1.Raft/Config"
)

// raftTransport sends messages to other nodes, one ordered queue per peer.
type raftTransport struct {
	c      *cluster
	mu     sync.Mutex
	queues map[string]chan []byte
	stop   chan struct{}
}

func (t *raftTransport) Send(m raft.Message) {
	t.mu.Lock()
	q, ok := t.queues[m.To]
	if !ok {
		cl := t.c.clientFor(m.To)
		if cl == nil {
			t.mu.Unlock()
			return
		}
		q = make(chan []byte, 1024)
		t.queues[m.To] = q
		go t.sender(cl, q)
	}
	t.mu.Unlock()
	select {
	case q <- raft.EncodeMessage(m):
	default: // peer is slow or down; Raft retransmits
	}
}

func (t *raftTransport) sender(cl *rpc.Client, q chan []byte) {
	for {
		select {
		case <-t.stop:
			return
		case b := <-q:
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_, err := cl.Unary(ctx, mRaftMessage, b)
			cancel()
			if err != nil {
				// Drain what accumulated while the peer was unreachable.
				for len(q) > 512 {
					<-q
				}
			}
		}
	}
}

// clientFor returns the RPC client of a Raft member (its node URL).
func (c *cluster) clientFor(id string) *rpc.Client {
	for i, n := range c.view().nodes {
		if n == id {
			return c.view().clients[i]
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if cl, ok := c.extra[id]; ok {
		return cl
	}
	if !strings.HasPrefix(id, "http://") && !strings.HasPrefix(id, "https://") {
		return nil
	}
	// A member that holds no drive (a witness) is not in the endpoint
	// list.
	cl := rpc.NewClient(id, c.key, c.rpcT)
	c.extra[id] = cl
	return cl
}

// startRaft runs the metadata Raft group of this node. It starts before the
// storage pool is loaded (nodes join the group while the pool waits for
// them); replicated values reach the instance once it exists.
func (c *cluster) startRaft(dir string, boot raft.Config, fsync bool) error {
	c.meta = &metaFSM{kv: map[string][]byte{}, onApply: func(key string, val []byte, info applyInfo) {
		in := c.inst.Load()
		if in == nil {
			return // applied by attach once the instance exists
		}
		c.applyMeta(in, key, val, info)
	}}
	c.transport = &raftTransport{c: c, queues: map[string]chan []byte{}, stop: make(chan struct{})}
	node, err := raft.StartNode(raft.NodeConfig{
		ID: c.selfURL, Dir: filepath.Join(dir, ".pinion.sys", "raft"), Fsync: fsync,
		Bootstrap: boot, FSM: c.meta, Transport: c.transport, Log: c.log, NoCampaign: c.witness,
	})
	if err != nil {
		return fmt.Errorf("start the metadata log: %w", err)
	}
	c.raft = node
	c.srv.Unary(mRaftMessage, func(ctx context.Context, b []byte) ([]byte, error) {
		m, err := raft.DecodeMessage(b)
		if err != nil {
			return nil, rpc.Errorf(rpc.InvalidArgument, "%v", err)
		}
		node.Step(m)
		return nil, nil
	})
	c.srv.Unary(mRaftPropose, func(ctx context.Context, b []byte) ([]byte, error) {
		idx, err := node.Propose(ctx, b)
		if err != nil {
			return nil, raftStatus(err)
		}
		e := proto.NewEncoder(10)
		e.Uint64(1, idx)
		return e.Bytes(), nil
	})
	c.srv.Unary(mRaftConfig, func(ctx context.Context, b []byte) ([]byte, error) {
		cf, err := raft.DecodeConfig(b)
		if err != nil {
			return nil, rpc.Errorf(rpc.InvalidArgument, "%v", err)
		}
		return nil, raftStatus(node.ProposeConfig(ctx, cf))
	})
	return nil
}

func raftStatus(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, raft.ErrNotLeader), errors.Is(err, raft.ErrDropped):
		return rpc.Errorf(rpc.Unavailable, "%v", err)
	case errors.Is(err, raft.ErrConfigPending), errors.Is(err, raft.ErrInvalidConfig):
		return rpc.Errorf(9, "%v", err)
	}
	return rpc.Errorf(rpc.Internal, "%v", err)
}

// propose commits a metadata command, forwarding it to the leader, and
// waits until it is applied on this node.
func (c *cluster) propose(ctx context.Context, cmd []byte) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for {
		st := c.raft.Status()
		var err error
		switch {
		case st.State == "leader":
			_, err = c.raft.Propose(ctx, cmd)
			if err == nil {
				return nil
			}
		case st.Leader != "":
			cl := c.clientFor(st.Leader)
			if cl == nil {
				err = fmt.Errorf("unknown leader %s", st.Leader)
				break
			}
			var resp []byte
			resp, err = cl.Unary(ctx, mRaftPropose, cmd)
			if err == nil {
				var idx uint64
				proto.Decode(resp, func(f proto.Field) error {
					if f.Num == 1 {
						idx = f.U
					}
					return nil
				})
				return c.raft.WaitApplied(ctx, idx)
			}
		default:
			err = errors.New("no metadata leader elected yet")
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("cluster metadata unavailable (no quorum of nodes?): %v", err)
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// setMeta replicates key = val.
func (c *cluster) setMeta(ctx context.Context, key string, val []byte) error {
	return c.propose(ctx, encodeMetaCmd(metaSet, key, val))
}

// deleteMeta replicates the removal of key.
func (c *cluster) deleteMeta(ctx context.Context, key string) error {
	return c.propose(ctx, encodeMetaCmd(metaDelete, key, nil))
}

// changeConfig proposes a Raft membership change through the leader.
func (c *cluster) changeConfig(ctx context.Context, cf raft.Config) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for {
		st := c.raft.Status()
		var err error
		if st.State == "leader" {
			err = c.raft.ProposeConfig(ctx, cf)
		} else if cl := c.clientFor(st.Leader); cl != nil {
			_, err = cl.Unary(ctx, mRaftConfig, raft.EncodeConfig(cf))
		} else {
			err = errors.New("no metadata leader elected yet")
		}
		if err == nil {
			return nil
		}
		if rpc.Code(err) == 9 || errors.Is(err, raft.ErrInvalidConfig) {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("membership change failed: %v", err)
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// addListed adds a node of the endpoint list that is not a member yet (the
// nodes of a pool added to the command line) as a learner; promote then
// turns it into a voter while fewer than five vote. It reports whether it
// proposed a change.
func (c *cluster) addListed(ctx context.Context, st raft.Status) bool {
	var inUse []string
	if in := c.inst.Load(); in != nil {
		if m := in.poolMgr(); m != nil && m.cl != nil {
			inUse = m.nodesInUse() // not the nodes of a decommissioned pool
		}
	}
	for _, n := range c.view().nodes {
		if st.Config.IsMember(n) || inUse != nil && !slices.Contains(inUse, n) {
			continue
		}
		cf := raft.Config{Voters: st.Config.Voters, Learners: append(append([]string(nil), st.Config.Learners...), n)}
		if err := c.raft.ProposeConfig(ctx, cf); err != nil {
			c.log.Debug("adding a node to the metadata group deferred", "node", n, "err", err)
		} else {
			c.log.Info("node added to the metadata group", "node", n)
		}
		return true
	}
	return false
}

// bootNodes returns the nodes of the first drive group: the nodes that form
// the metadata group of a new deployment. Nodes of pools added later start
// without a membership and are added by the leader (addListed).
func (c *cluster) bootNodes(cfg Config) []string {
	groups := groupSizes(cfg, len(c.view().eps))
	last := 0
	for _, e := range c.view().eps[:groups[0]] {
		last = max(last, e.node)
	}
	return c.view().nodes[:last+1]
}

// staticConfig is the Raft membership of a pool given on the command line:
// the first five nodes vote, the others are learners.
func staticConfig(nodes []string) raft.Config {
	var cf raft.Config
	for i, n := range nodes {
		if i < 5 {
			cf.Voters = append(cf.Voters, n)
		} else {
			cf.Learners = append(cf.Learners, n)
		}
	}
	return cf
}

// applyMeta applies one replicated value to the instance.
func (c *cluster) applyMeta(in *Instance, key string, val []byte, info applyInfo) {
	if key == metaPoolsRev {
		if rev, err := strconv.ParseInt(string(val), 10, 64); err == nil && rev > c.rev.Load() {
			go c.reloadPools(in) // reads drives: not on the apply path
		}
		return
	}
	if key != "iam" || len(val) == 0 {
		return
	}
	r := in.iamRepl
	if info.cas && info.proposer == c.selfURL && r != nil && r.ownCommit(info.rev) {
		return // our own change: the local store already has it (or newer)
	}
	if _, err := in.IAM.ImportSealed(val, true); err != nil {
		c.log.Warn("could not apply the replicated IAM state", "err", err)
		return
	}
	if r != nil {
		r.imported(info.rev)
	}
}

// attach connects the instance and applies the metadata replicated so far.
func (c *cluster) attach(in *Instance) {
	c.inst.Store(in)
	if v, ok := c.meta.get("iam"); ok {
		c.applyMeta(in, "iam", v, applyInfo{cas: true, rev: c.meta.committedRev("iam")})
	}
}

// addMember adds a node to the metadata group as a learner (it is promoted
// to voter once it caught up) and records it.
func (c *cluster) addMember(ctx context.Context, node string) error {
	st := c.raft.Status()
	if !st.Config.IsMember(node) {
		cf := st.Config
		cf.Learners = append(append([]string(nil), cf.Learners...), node)
		if err := c.changeConfig(ctx, cf); err != nil {
			return err
		}
	}
	rec, _ := json.Marshal(map[string]any{"url": node, "joined": time.Now().UTC()})
	return c.setMeta(ctx, "members/"+node, rec)
}

// removeMember removes a node from the metadata group.
func (c *cluster) removeMember(ctx context.Context, node string) error {
	st := c.raft.Status()
	if !st.Config.IsMember(node) {
		return fmt.Errorf("%s is not a member", node)
	}
	var cf raft.Config
	for _, v := range st.Config.Voters {
		if v != node {
			cf.Voters = append(cf.Voters, v)
		}
	}
	for _, l := range st.Config.Learners {
		if l != node {
			cf.Learners = append(cf.Learners, l)
		}
	}
	if err := c.changeConfig(ctx, cf); err != nil {
		return err
	}
	return c.deleteMeta(ctx, "members/"+node)
}

// promote turns caught-up learners into voters while fewer than five nodes
// vote (run on every node; only the leader acts).
func (c *cluster) promote(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		st := c.raft.Status()
		if st.State != "leader" {
			continue
		}
		if c.static && c.addListed(ctx, st) {
			continue
		}
		if len(st.Config.Voters) >= 5 || len(st.Config.Learners) == 0 {
			continue
		}
		prog := c.raft.Progress()
		waiting := c.waitingNodes()
		for _, l := range st.Config.Learners {
			if prog[l] < st.Commit || waiting[l] {
				continue
			}
			cf := raft.Config{Voters: append(append([]string(nil), st.Config.Voters...), l)}
			for _, o := range st.Config.Learners {
				if o != l {
					cf.Learners = append(cf.Learners, o)
				}
			}
			if err := c.raft.ProposeConfig(ctx, cf); err != nil {
				c.log.Debug("learner promotion deferred", "node", l, "err", err)
			} else {
				c.log.Info("node promoted to metadata voter", "node", l)
			}
			break
		}
	}
}

func (c *cluster) close() {
	if c.raft != nil {
		c.raft.Stop()
	}
	if c.transport != nil {
		select {
		case <-c.transport.stop:
		default:
			close(c.transport.stop)
		}
	}
}

// HandOver gives the metadata leader's role to another node when this one is
// about to stop (call it while the node still answers RPCs), so that the
// cluster metadata and the text index move on at once instead of after an
// election timeout. No-op on a single server or a node that does not lead.
func (in *Instance) HandOver() {
	if in.cluster != nil && in.cluster.raft != nil {
		in.cluster.handOver()
	}
}

// handOver picks the online voter (not a witness, which never leads) with
// the most of the log, and waits at most a few seconds.
func (c *cluster) handOver() {
	st := c.raft.Status()
	if st.Leader != c.selfURL {
		return
	}
	witness := map[string]bool{}
	if c.meta != nil {
		for _, w := range c.witnessNodes() {
			witness[w] = true
		}
	}
	prog := c.raft.Progress()
	to := ""
	for _, v := range st.Config.Voters {
		if v == c.selfURL || witness[v] || !c.isOnline(v) {
			continue
		}
		if to == "" || prog[v] > prog[to] {
			to = v
		}
	}
	if to == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.raft.TransferLeadership(ctx, to); err != nil {
		c.log.Warn("could not hand the metadata leader's role over before stopping", "to", to, "err", err)
		return
	}
	c.log.Info("metadata leader's role handed over", "to", c.raft.Status().Leader)
}

// clusterAdmin implements admin.Handler.Cluster.
type clusterAdmin struct{ c *cluster }

func (a clusterAdmin) Status(ctx context.Context) map[string]any {
	c := a.c
	st := c.raft.Status()
	members := map[string]json.RawMessage{}
	for k, v := range c.meta.prefix("members/") {
		members[k[len("members/"):]] = v
	}
	var locks [][]string
	if g := c.locker.cur.Load(); g != nil {
		locks = g.nodes
	}
	return map[string]any{
		"self":      c.selfURL,
		"nodes":     c.status(),
		"members":   members,
		"lockNodes": locks,
		"witnesses": c.witnessNodes(),
		"metadata": map[string]any{
			"state": st.State, "leader": st.Leader, "term": st.Term, "commit": st.Commit,
			"applied": st.Applied, "voters": st.Config.Voters, "learners": st.Config.Learners,
		},
	}
}

func (a clusterAdmin) Remove(ctx context.Context, node string) error {
	base := node
	for _, n := range a.c.view().nodes {
		if n == node || n == "https://"+node || n == "http://"+node {
			base = n
		}
	}
	return a.c.removeMember(ctx, base)
}
