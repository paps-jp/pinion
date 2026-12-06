// SPDX-License-Identifier: MIT OR Apache-2.0

package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/paps-jp/pinion/internal/admin"
	"github.com/paps-jp/pinion/internal/storage"
	"github.com/paps-jp/pinion/internal/storage/drive"
	"github.com/paps-jp/pinion/internal/storage/erasure"
	"github.com/paps-jp/pinion/internal/topology"
)

// A deployment grows by pools: drives added to the command line after the
// existing ones (pinion server /data{1...4} /data{5...8}) become a new pool
// on the next start. Which drives belong to which pool is read from their
// formats, so the existing arguments may be written as before.

// poolRun is one pool of the drive list: drives[start : start+n].
type poolRun struct {
	start, n int
	entry    *erasure.PoolEntry
	fresh    bool
}

// groupSizes returns the argument groups of the drive list (each argument
// with an ellipsis is a group, consecutive plain arguments form one), or
// one group of every drive.
func groupSizes(cfg Config, n int) []int {
	sum := 0
	for _, g := range cfg.DriveGroups {
		sum += g
	}
	if len(cfg.DriveGroups) == 0 || sum != n {
		return []int{n}
	}
	return cfg.DriveGroups
}

// poolPendingError reports a pool layout that is only half written: drives
// of a new pool are formatted but pools.json does not list them yet. In a
// distributed deployment the other nodes wait for the first node, which
// formats the pool and then writes pools.json.
type poolPendingError struct{ msg string }

func (e *poolPendingError) Error() string { return e.msg }

func pending(format string, args ...any) error {
	return &poolPendingError{msg: fmt.Sprintf(format, args...)}
}

// planPools assigns the drives to pools. It returns nil runs for a
// deployment of one pool without a pool registry (the usual layout).
func planPools(ctx context.Context, cfg Config, drives []drive.Drive) ([]poolRun, *erasure.Registry, error) {
	fmts := erasure.ReadFormats(ctx, drives)
	reg, err := erasure.ReadRegistry(ctx, drives)
	if err != nil {
		return nil, nil, err
	}
	dep := ""
	for i, f := range fmts {
		if !f.OK {
			continue
		}
		if dep == "" {
			dep = f.DeploymentID
		} else if f.DeploymentID != dep {
			return nil, nil, fmt.Errorf("%s belongs to deployment %s, other drives to %s; give the drives of one deployment", drives[i], f.DeploymentID, dep)
		}
	}
	if dep == "" && reg == nil {
		// Every drive read is empty. With drives that did not answer, this
		// may be a node of a new pool whose other nodes (and the formatted
		// pools) are not up yet: wait rather than take the drives for a
		// fresh deployment of one pool.
		for i, f := range fmts {
			if f.Err != nil && len(groupSizes(cfg, len(drives))) > 1 {
				return nil, nil, fmt.Errorf("%w: %s is unreachable, so it cannot be told whether the deployment is new: %v",
					erasure.ErrWaitForDrives, drives[i], f.Err)
			}
		}
		return nil, nil, nil // a fresh deployment: one pool of every drive
	}
	// Each group belongs to the pool its formatted drives name.
	var runs []poolRun
	at := 0
	for gi, g := range groupSizes(cfg, len(drives)) {
		anchor, seen := "", 0
		for i := at; i < at+g; i++ {
			f := fmts[i]
			if !f.OK {
				continue
			}
			seen++
			if anchor == "" {
				anchor = f.Anchor
			} else if f.Anchor != anchor {
				return nil, nil, fmt.Errorf("argument %d mixes drives of two pools (%s and %s); give each pool's drives together, in their original order",
					gi+1, drives[at], drives[i])
			}
		}
		switch {
		case anchor != "" && len(runs) > 0 && !runs[len(runs)-1].fresh && runs[len(runs)-1].entry.Anchor == anchor:
			runs[len(runs)-1].n += g // the same pool written as several arguments
		case anchor != "":
			var f erasure.DriveFormat
			for i := at; i < at+g; i++ {
				if fmts[i].OK {
					f = fmts[i]
					break
				}
			}
			runs = append(runs, poolRun{start: at, n: g, entry: &erasure.PoolEntry{Index: f.Pool, Anchor: anchor,
				Drives: f.Drives, SetSize: f.SetSize, Parity: f.Parity, State: erasure.PoolActive}})
		default:
			for i := at; i < at+g; i++ {
				if fmts[i].Err != nil {
					return nil, nil, fmt.Errorf("%w: argument %d: %s is unreachable, so it cannot be told whether its drives form a new pool: %v",
						erasure.ErrWaitForDrives, gi+1, drives[i], fmts[i].Err)
				}
			}
			runs = append(runs, poolRun{start: at, n: g, fresh: true})
		}
		at += g
	}
	fresh := 0
	for _, r := range runs {
		if r.fresh {
			fresh++
		} else if r.n != r.entry.Drives {
			// (pending: in a distributed deployment the first node may be
			// formatting a fresh deployment of several groups as one pool)
			return nil, nil, pending("the pool of %s was formatted with %d drives, but %d were given; give all its drives, in their original order",
				drives[r.start], r.entry.Drives, r.n)
		}
	}
	if fresh == len(runs) {
		return nil, nil, errors.New("no drive of the existing deployment was given")
	}
	if reg == nil {
		if len(runs)-fresh > 1 {
			return nil, nil, pending("the drives hold several pools but no pools.json; give the drives of one deployment")
		}
		if fresh == 0 {
			return nil, nil, nil // one pool, as usual
		}
		for _, r := range runs {
			if !r.fresh {
				e := *r.entry
				e.Index, e.Added = 0, time.Now().UTC()
				reg = &erasure.Registry{DeploymentID: dep, Pools: []erasure.PoolEntry{e}}
			}
		}
	}
	if reg.DeploymentID != dep {
		return nil, nil, fmt.Errorf("pools.json belongs to deployment %s, the drives to %s", reg.DeploymentID, dep)
	}
	present := map[int]bool{}
	for i := range runs {
		if runs[i].fresh {
			continue
		}
		e := regByAnchor(reg, runs[i].entry.Anchor)
		if e == nil {
			return nil, nil, pending("%s belongs to a pool that pools.json does not list", drives[runs[i].start])
		}
		runs[i].entry = e
		present[e.Index] = true
	}
	for _, e := range reg.Pools {
		if !present[e.Index] && e.State != erasure.PoolDecommissioned {
			const msg = "pool %d (%d drives) is missing from the drive list; give the drives of every pool (a pool can only be left out after `pinion admin pool decommission`)"
			if fresh > 0 {
				// (pending: in a distributed deployment the first node may
				// have formatted the empty drives read above and written
				// pools.json since)
				return nil, nil, pending(msg, e.Index, e.Drives)
			}
			return nil, nil, fmt.Errorf(msg, e.Index, e.Drives)
		}
	}
	return runs, reg, nil
}

// planPools is planPools for a distributed deployment. Only the first node
// formats a new pool and writes pools.json; the others wait until it has,
// and every node waits for drives it cannot reach yet.
func (c *cluster) planPools(ctx context.Context, cfg Config, drives []drive.Drive) ([]poolRun, *erasure.Registry, error) {
	last := time.Time{}
	for {
		if err := c.checkPeers(ctx); err != nil {
			return nil, nil, err
		}
		runs, reg, err := planPools(ctx, cfg, drives)
		var pe *poolPendingError
		var reason string
		switch {
		case err == nil && c.self != 0 && hasFresh(runs):
			reason = "the first node has not formatted the new pool yet"
		case err == nil && c.ownsAdding(reg):
			// A node of a pool being added serves once every node has the
			// pool: the others then tell it about every change, so the
			// indexes it loads now stay current.
			c.rev.Store(reg.Revision)
			reason = "the other nodes are opening the new pool"
		case err == nil:
			return runs, reg, nil
		case errors.Is(err, erasure.ErrWaitForDrives), c.self != 0 && errors.As(err, &pe):
			reason = err.Error()
		default:
			return nil, nil, err
		}
		if time.Since(last) > 5*time.Second {
			last = time.Now()
			c.log.Info("waiting for the other nodes", "reason", reason)
		}
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// ownsAdding reports whether this node has drives in a pool being added.
func (c *cluster) ownsAdding(reg *erasure.Registry) bool {
	if reg == nil {
		return false
	}
	for _, e := range reg.Pools {
		if e.State != erasure.PoolAdding {
			continue
		}
		for _, n := range c.nodesOf(e.Endpoints) {
			if n == c.selfURL {
				return true
			}
		}
	}
	return false
}

func hasFresh(runs []poolRun) bool {
	for _, r := range runs {
		if r.fresh {
			return true
		}
	}
	return false
}

func regByAnchor(reg *erasure.Registry, anchor string) *erasure.PoolEntry {
	for i := range reg.Pools {
		if reg.Pools[i].Anchor == anchor {
			return &reg.Pools[i]
		}
	}
	return nil
}

// openPools opens a deployment of several pools (cl is nil on a single
// server).
func openPools(ctx context.Context, cfg Config, lay *layout, drives []drive.Drive, runs []poolRun, reg *erasure.Registry, cl *cluster) error {
	log := cfg.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	added := false
	for i := range runs {
		r := &runs[i]
		if !r.fresh {
			continue
		}
		setSize, err := erasure.SetSize(r.n)
		if err != nil {
			return fmt.Errorf("new pool of %s: %w", drives[r.start], err)
		}
		parity := cfg.Parity
		if parity == 0 {
			parity = erasure.DefaultParity(setSize)
		}
		next := 0
		for _, e := range reg.Pools {
			next = max(next, e.Index+1)
		}
		pf, err := erasure.LoadPoolOptions(ctx, drives[r.start:r.start+r.n], setSize, parity,
			erasure.PoolOptions{CanFormat: true, Pool: next, DeploymentID: reg.DeploymentID, Version: erasure.FormatPools})
		if err != nil {
			return fmt.Errorf("format the new pool of %s: %w", drives[r.start], err)
		}
		reg.Pools = append(reg.Pools, erasure.PoolEntry{Index: next, Anchor: pf.Layout.Sets[0][0], Drives: r.n, SetSize: setSize,
			Parity: parity, State: erasure.PoolActive, Added: time.Now().UTC()})
		r.entry, r.fresh = &reg.Pools[len(reg.Pools)-1], false
		// Appending may move the entries: point every run at them again.
		for j := range runs {
			if !runs[j].fresh && j != i {
				runs[j].entry = regByAnchor(reg, runs[j].entry.Anchor)
			}
		}
		added = true
		log.Info("pool added", "pool", next, "drives", r.n, "sets", r.n/setSize, "setSize", setSize, "parity", parity, "first", drives[r.start].String())
	}
	if added {
		if err := erasure.SetFormatVersion(ctx, drives, erasure.FormatPools); err != nil {
			return err
		}
		if err := erasure.WriteRegistry(ctx, drives, reg); err != nil {
			return err
		}
	}
	info := &ErasureInfo{}
	var specs []topology.PoolSpec
	var backends []storage.SetBackend
	var ids []int
	var draining, cold, retired []bool
	si := 0
	for _, r := range runs {
		e := r.entry
		parity := e.Parity
		if cfg.Parity != 0 {
			parity = cfg.Parity
		}
		pd := drives[r.start : r.start+r.n]
		var pf *erasure.PoolFormat
		var err error
		if cl != nil {
			pf, err = cl.loadPool(ctx, pd, e.SetSize, parity)
		} else {
			pf, err = erasure.LoadPool(ctx, pd, e.SetSize, parity)
		}
		if err != nil {
			return fmt.Errorf("pool %d: %w", e.Index, err)
		}
		if cfg.Parity == 0 {
			parity = pf.Layout.Parity
		}
		for _, i := range pf.Fresh {
			if _, local := lay.localDrives[r.start+i]; local {
				info.FreshDrives = append(info.FreshDrives, lay.endpoints[r.start+i])
			}
		}
		for _, i := range pf.Offline {
			log.Warn("drive offline at startup", "pool", e.Index, "drive", lay.endpoints[r.start+i])
		}
		for s := 0; s < r.n/e.SetSize; s++ {
			o := erasure.Options{Parity: parity, Log: cfg.Log, InlineMax: cfg.InlineMax, SHA256: cfg.BitrotSHA256}
			if cl != nil {
				// si is the set's position on this node; the name is the
				// same on every node (a node started without a
				// decommissioned pool numbers the sets after it lower).
				idx, name := si, setName(e.Index, s)
				o.Distributed = true
				o.Locker = cl.locker
				o.MetaVersion = cl.metaVersion
				o.Name = name
				o.OnChange = func(bucket, key string) { cl.notify(idx, name, bucket, key) }
			}
			set, err := erasure.Open(ctx, si, pd[s*e.SetSize:(s+1)*e.SetSize], o)
			if err != nil {
				return fmt.Errorf("open pool %d set %d: %w", e.Index, s+1, err)
			}
			lay.sets = append(lay.sets, set)
			backends = append(backends, set)
			si++
		}
		specs = append(specs, topology.PoolSpec{Drives: r.n, SetSize: e.SetSize, Parity: parity})
		ids = append(ids, e.Index)
		draining = append(draining, e.State != erasure.PoolActive)
		cold = append(cold, e.Tier == erasure.TierCold)
		retired = append(retired, e.State == erasure.PoolDecommissioned)
		info.Pools = append(info.Pools, PoolInfo{Index: e.Index, Drives: r.n, Sets: r.n / e.SetSize, SetSize: e.SetSize, Parity: parity, State: e.State})
		if e.State == erasure.PoolDecommissioned {
			log.Warn("pool is decommissioned; remove its drives from the command line", "pool", e.Index, "first", lay.endpoints[r.start])
		}
	}
	info.Sets, info.SetSize, info.Parity = si, specs[0].SetSize, specs[0].Parity
	topo := topology.NewPools(lay.endpoints, specs, reg.DeploymentID)
	lay.layer = storage.NewClusterLayer(topo, backends)
	lay.layer.ConfigurePools(storage.PoolOptions{IDs: ids, Draining: draining, Cold: cold})
	for p, e := range retired {
		if e {
			lay.layer.SetRetired(p, true) // decommissioned: empty, left out of lookups
		}
	}
	if cl != nil {
		lay.layer.SetLocker(cl.locker) // a key's writers on every node, across pools
	}
	if n, err := lay.layer.SyncBuckets(ctx); err != nil {
		return fmt.Errorf("create the buckets on the new pool: %w", err)
	} else if n > 0 {
		log.Info("buckets created on new sets", "count", n)
	}
	lay.erasure = info
	if cl != nil {
		cl.rev.Store(reg.Revision)
		cl.applyLocks(reg)
	}
	lay.pools = &poolManager{reg: reg, drives: drives, layer: lay.layer, log: log, roots: lay.roots, runs: runs, cancel: map[int]context.CancelFunc{},
		distributed: cl != nil, cl: cl}
	return nil
}

// PoolInfo describes one pool for /info and the banner.
type PoolInfo struct {
	Index   int    `json:"index"`
	Drives  int    `json:"drives"`
	Sets    int    `json:"sets"`
	SetSize int    `json:"setSize"`
	Parity  int    `json:"parity"`
	State   string `json:"state"`
}

// poolManager runs decommissions and keeps pools.json up to date.
type poolManager struct {
	mu     sync.Mutex
	reg    *erasure.Registry
	drives []drive.Drive
	layer  *storage.ClusterLayer
	log    *slog.Logger
	roots  []string
	runs   []poolRun
	cancel map[int]context.CancelFunc // running decommissions by pool index
	base   context.Context
	wg     sync.WaitGroup
	// distributed is set in a distributed deployment, where the metadata
	// leader writes pools.json and runs the decommissions (cl).
	distributed bool
	cl          *cluster
}

// PoolStatus is one pool in the admin API.
type PoolStatus struct {
	Index        int                       `json:"index"`
	State        string                    `json:"state"`
	Present      bool                      `json:"present"`
	Drives       int                       `json:"drives"`
	SetSize      int                       `json:"setSize"`
	Parity       int                       `json:"parity"`
	First        string                    `json:"first,omitempty"` // first drive
	Added        time.Time                 `json:"added"`
	Objects      int64                     `json:"objects"`
	Bytes        int64                     `json:"bytes"`
	Decommission *erasure.DecommissionInfo `json:"decommission,omitempty"`
	// Tier is "cold" for a pool of the cold tier.
	Tier string `json:"tier,omitempty"`
	// Endpoints are the drives of a pool this node runs with.
	Endpoints []string `json:"endpoints,omitempty"`
	// KeepDrives marks a decommissioned pool whose disks hold a pool in use
	// (a re-layout puts it in directories of the same disks): its drives
	// must stay.
	KeepDrives bool `json:"keepDrives,omitempty"`
}

// position returns the layer position of pool index (-1: not present).
func (m *poolManager) position(index int) int {
	for i := 0; i < m.layer.Pools(); i++ {
		if m.layer.PoolID(i) == index {
			return i
		}
	}
	return -1
}

// Status reports every pool.
func (m *poolManager) Status(ctx context.Context) []PoolStatus {
	m.mu.Lock()
	reg := *m.reg
	reg.Pools = append([]erasure.PoolEntry(nil), m.reg.Pools...)
	for i, e := range reg.Pools {
		// A running decommission updates its progress in place.
		if e.Decommission != nil {
			d := *e.Decommission
			reg.Pools[i].Decommission = &d
		}
	}
	// The runs' entries change under the lock (mutate), so the first
	// drive of each pool is found while it is held.
	first := make(map[string]string, len(m.runs))
	eps := make(map[string][]string, len(m.runs))
	for _, r := range m.runs {
		if r.entry != nil {
			first[r.entry.Anchor] = m.drives[r.start].String()
			for i := r.start; i < r.start+r.n && i < len(m.drives); i++ {
				eps[r.entry.Anchor] = append(eps[r.entry.Anchor], m.drives[i].String())
			}
		}
	}
	m.mu.Unlock()
	// The disks of the pools in use, as node URL + path, so that a local
	// drive (/data1) and the same drive named by URL compare equal.
	self := ""
	if m.cl != nil {
		self = m.cl.selfURL
	}
	disk := func(ep string) string {
		if strings.HasPrefix(ep, "/") {
			ep = self + ep
		}
		return physRoot(ep)
	}
	drivesOf := func(e erasure.PoolEntry) []string {
		if l := eps[e.Anchor]; len(l) > 0 {
			return l
		}
		return e.Endpoints
	}
	inUse := map[string]bool{}
	for _, e := range reg.Pools {
		if e.State != erasure.PoolDecommissioned {
			for _, ep := range drivesOf(e) {
				inUse[disk(ep)] = true
			}
		}
	}
	var out []PoolStatus
	// The pools the last re-layout drained: their disks hold its pool even
	// when their drives are no longer listed (a pool of the command line).
	drained := map[int]bool{}
	if m.cl != nil && m.cl.meta != nil {
		if s := m.cl.relayoutStatus(); s != nil {
			for _, p := range s.Drain {
				drained[p] = true
			}
		}
	}
	for _, e := range reg.Pools {
		st := PoolStatus{Index: e.Index, State: e.State, Drives: e.Drives, SetSize: e.SetSize, Parity: e.Parity, Added: e.Added, Decommission: e.Decommission,
			Tier: e.Tier, Endpoints: eps[e.Anchor]}
		if e.State == erasure.PoolDecommissioned {
			st.KeepDrives = drained[e.Index]
			for _, ep := range drivesOf(e) {
				st.KeepDrives = st.KeepDrives || inUse[disk(ep)]
			}
		}
		if p := m.position(e.Index); p >= 0 {
			st.Present = true
			st.First = first[e.Anchor]
			bs, _ := m.layer.ListBuckets(ctx)
			for _, s := range m.layer.PoolSets(p) {
				u, ok := s.(storage.UsageReporter)
				if !ok {
					continue
				}
				for _, b := range bs {
					o, n, err := u.BucketUsage(b.Name)
					if err == nil {
						st.Objects += o
						st.Bytes += n
					}
				}
			}
		}
		out = append(out, st)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Index < out[j].Index })
	return out
}

// save writes pools.json (m.mu held).
func (m *poolManager) saveLocked(ctx context.Context) error {
	if err := erasure.WriteRegistry(ctx, m.drives, m.reg); err != nil {
		return err
	}
	if m.cl != nil {
		m.cl.rev.Store(m.reg.Revision) // peers catch up from the revision this node reports
	}
	return nil
}

// start resumes the decommissions recorded in pools.json.
func (m *poolManager) start(ctx context.Context) {
	m.mu.Lock()
	m.base = ctx
	if m.cl != nil {
		m.mu.Unlock()
		go m.leadDecommissions(ctx) // the metadata leader runs them
		return
	}
	var resume []int
	for _, e := range m.reg.Pools {
		if e.State == erasure.PoolDecommissioning && m.position(e.Index) >= 0 {
			resume = append(resume, e.Index)
		}
	}
	m.mu.Unlock()
	for _, i := range resume {
		m.log.Info("resuming the decommission of a pool", "pool", i)
		m.run(i)
	}
}

// Decommission starts draining pool index.
func (m *poolManager) Decommission(ctx context.Context, index int) error {
	m.mu.Lock()
	e := m.reg.Entry(index)
	if e == nil || m.position(index) < 0 {
		m.mu.Unlock()
		return fmt.Errorf("%w: no pool %d is present", errPoolNotFound, index)
	}
	switch e.State {
	case erasure.PoolDecommissioning:
		m.mu.Unlock()
		return nil
	case erasure.PoolDecommissioned:
		m.mu.Unlock()
		return fmt.Errorf("%w: pool %d is already decommissioned; remove its drives from the command line", errPoolState, index)
	}
	active := 0
	for _, o := range m.reg.Pools {
		if o.State == erasure.PoolActive && m.position(o.Index) >= 0 {
			active++
		}
	}
	if active < 2 {
		m.mu.Unlock()
		return fmt.Errorf("%w: pool %d is the last pool taking data; add a pool first", errPoolState, index)
	}
	e.State = erasure.PoolDecommissioning
	e.Decommission = &erasure.DecommissionInfo{Started: time.Now().UTC()}
	m.layer.SetDraining(m.position(index), true)
	if err := m.saveLocked(ctx); err != nil {
		e.State, e.Decommission = erasure.PoolActive, nil
		m.layer.SetDraining(m.position(index), false)
		m.mu.Unlock()
		return err
	}
	m.mu.Unlock()
	m.announce(ctx) // the other nodes stop placing keys on the pool
	m.log.Info("pool decommission started", "pool", index)
	m.run(index)
	return nil
}

// announce tells the other nodes of a distributed deployment that
// pools.json changed.
func (m *poolManager) announce(ctx context.Context) {
	if m.cl != nil {
		m.cl.announcePools(ctx, m.cl.rev.Load())
	}
}

// mutate changes pools.json under the manager's lock and writes it to
// drives (nil: the drives of every pool). Entries may be appended: the
// runs follow them.
func (m *poolManager) mutate(ctx context.Context, drives []drive.Drive, fn func(reg *erasure.Registry) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	anchors := make([]string, len(m.runs))
	for i, r := range m.runs {
		anchors[i] = r.entry.Anchor
	}
	if err := fn(m.reg); err != nil {
		return err
	}
	for i := range m.runs {
		m.runs[i].entry = regByAnchor(m.reg, anchors[i])
	}
	if drives == nil {
		drives = m.drives
	}
	if err := erasure.WriteRegistry(ctx, drives, m.reg); err != nil {
		return err
	}
	if m.cl != nil {
		m.cl.rev.Store(m.reg.Revision)
	}
	return nil
}

// Cancel stops a decommission: the pool takes new data again (the keys
// moved stay where they are). Before it does, the keys an interrupted move
// left both in the pool and in another one are settled, so that reads keep
// the copy they used; when that fails, the decommission goes on.
func (m *poolManager) Cancel(ctx context.Context, index int) error {
	m.mu.Lock()
	e := m.reg.Entry(index)
	if e == nil || e.State != erasure.PoolDecommissioning {
		m.mu.Unlock()
		return fmt.Errorf("%w: pool %d is not being decommissioned", errPoolState, index)
	}
	stopped := false
	if c := m.cancel[index]; c != nil {
		c()
		delete(m.cancel, index)
		stopped = true
	}
	m.mu.Unlock()
	if p := m.position(index); p >= 0 {
		n, err := m.layer.SettlePool(ctx, p)
		if n > 0 {
			m.log.Info("removed copies left by interrupted moves", "pool", index, "keys", n)
		}
		if err != nil {
			if stopped {
				m.run(index)
			}
			return fmt.Errorf("%w: cannot cancel the decommission of pool %d yet: %v; it goes on", errPoolState, index, err)
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	e = m.reg.Entry(index)
	if e == nil || e.State != erasure.PoolDecommissioning {
		return fmt.Errorf("%w: pool %d is not being decommissioned", errPoolState, index)
	}
	e.State = erasure.PoolActive
	if p := m.position(index); p >= 0 {
		m.layer.SetDraining(p, false)
	}
	m.log.Info("pool decommission canceled", "pool", index)
	if err := m.saveLocked(ctx); err != nil {
		return err
	}
	go m.announce(context.Background())
	return nil
}

var (
	errPoolNotFound = admin.ErrNoSuchPool
	errPoolState    = admin.ErrPoolConflict
)

// poolsAdmin adapts the pool manager to the admin API.
type poolsAdmin struct {
	m  *poolManager
	in *Instance
}

func (p poolsAdmin) Status(ctx context.Context) any { return p.m.Status(ctx) }
func (p poolsAdmin) Decommission(ctx context.Context, index int) error {
	return p.in.poolOp(ctx, poolOp{Op: "decommission", Index: index})
}
func (p poolsAdmin) Cancel(ctx context.Context, index int) error {
	return p.in.poolOp(ctx, poolOp{Op: "cancel", Index: index})
}

// SetTier puts a pool in the cold tier ("cold") or takes it out ("").
func (p poolsAdmin) SetTier(ctx context.Context, index int, tier string) error {
	return p.in.poolOp(ctx, poolOp{Op: "tier", Index: index, Tier: tier})
}

// SetTier records the tier of pool index and applies it: a cold pool takes
// new keys only when no other pool can, and the keys a lifecycle Transition
// moves.
func (m *poolManager) SetTier(ctx context.Context, index int, tier string) error {
	if tier != "" && tier != erasure.TierCold {
		return fmt.Errorf("%w: unknown tier %q", errPoolInput, tier)
	}
	m.mu.Lock()
	e := m.reg.Entry(index)
	if e == nil || m.position(index) < 0 {
		m.mu.Unlock()
		return fmt.Errorf("%w: no pool %d is present", errPoolNotFound, index)
	}
	if e.Tier == tier {
		m.mu.Unlock()
		return nil
	}
	if tier == erasure.TierCold {
		others := 0
		for _, o := range m.reg.Pools {
			if o.Index != index && o.State == erasure.PoolActive && o.Tier != erasure.TierCold {
				others++
			}
		}
		if others == 0 {
			m.mu.Unlock()
			return fmt.Errorf("%w: pool %d is the last pool of the standard tier; new objects would go to the cold tier", errPoolState, index)
		}
	}
	old := e.Tier
	e.Tier = tier
	m.layer.SetCold(m.position(index), tier == erasure.TierCold)
	if err := m.saveLocked(ctx); err != nil {
		e.Tier = old
		m.layer.SetCold(m.position(index), old == erasure.TierCold)
		m.mu.Unlock()
		return err
	}
	m.mu.Unlock()
	m.announce(ctx)
	m.log.Info("pool tier changed", "pool", index, "tier", map[bool]string{true: "cold", false: "standard"}[tier == erasure.TierCold])
	return nil
}

// Add adds a pool to a running distributed deployment.
func (p poolsAdmin) Add(ctx context.Context, endpoints []string) error {
	return p.in.poolOp(ctx, poolOp{Op: "add", Endpoints: endpoints})
}

// run drains pool index in the background.
func (m *poolManager) run(index int) {
	m.mu.Lock()
	base := m.base
	if base == nil {
		base = context.Background()
	}
	ctx, cancel := context.WithCancel(base)
	m.cancel[index] = cancel
	m.mu.Unlock()
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		defer cancel()
		m.mu.Lock()
		e := m.reg.Entry(index)
		d := *e.Decommission
		m.mu.Unlock()
		from := storage.DrainProgress{Bucket: d.Bucket, After: d.After, Pass: d.Pass, Moved: d.Moved, Bytes: d.Bytes}
		report := func(p storage.DrainProgress) error {
			m.mu.Lock()
			defer m.mu.Unlock()
			e := m.reg.Entry(index)
			if e.State != erasure.PoolDecommissioning {
				return context.Canceled
			}
			e.Decommission.Bucket, e.Decommission.After, e.Decommission.Pass = p.Bucket, p.After, p.Pass
			e.Decommission.Moved, e.Decommission.Bytes, e.Decommission.Failed = p.Moved, p.Bytes, p.Failed
			e.Decommission.LastError, e.Decommission.Uploads = p.Err, p.Uploads
			return m.saveLocked(ctx)
		}
		pos := m.position(index)
		pr, err := m.layer.DrainPool(ctx, pos, from, report)
		if err != nil {
			if !errors.Is(err, context.Canceled) {
				m.log.Error("pool decommission stopped; it resumes at the next start", "pool", index, "err", err)
			}
			return
		}
		m.mu.Lock()
		e = m.reg.Entry(index)
		e.State = erasure.PoolDecommissioned
		m.layer.SetRetired(pos, true)
		e.Decommission.Finished = time.Now().UTC()
		e.Decommission.Bucket, e.Decommission.After = "", ""
		err = m.saveLocked(ctx)
		delete(m.cancel, index)
		m.mu.Unlock()
		if err != nil {
			m.log.Error("save pools.json", "err", err)
		}
		if m.cl != nil {
			m.log.Info("pool decommissioned", "pool", index, "moved", pr.Moved, "bytes", pr.Bytes)
			m.finishDistributed(ctx, index)
			return
		}
		m.handOverState(index)
		m.log.Info("pool decommissioned: remove its drives from the command line and restart",
			"pool", index, "moved", pr.Moved, "bytes", pr.Bytes)
	}()
}

// handOverState copies the server state kept on the first drive
// (.pinion.sys: IAM, configuration, event queues) to the first drive of the
// next pool when the first drive belongs to the decommissioned pool, so
// that the server finds it there once the pool's drives are removed.
func (m *poolManager) handOverState(index int) {
	if len(m.roots) == 0 {
		return
	}
	var from, to string
	m.mu.Lock()
	for _, r := range m.runs {
		if r.entry == nil || r.start >= len(m.roots) {
			continue
		}
		if r.start == 0 && r.entry.Index == index {
			from = m.roots[0]
		} else if to == "" && r.entry.Index != index && r.entry.State == erasure.PoolActive {
			to = m.roots[r.start]
		}
	}
	m.mu.Unlock()
	if from == "" || to == "" {
		return
	}
	src, dst := filepath.Join(from, ".pinion.sys"), filepath.Join(to, ".pinion.sys")
	skip := map[string]bool{"format.json": true, "pools.json": true, "tmp": true}
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if rel == "." {
			return nil
		}
		if top := filepath.ToSlash(rel); skip[top] {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		return copyFile(p, filepath.Join(dst, rel))
	})
	if err != nil {
		m.log.Error("copy the server state to the next pool; copy .pinion.sys/config by hand before removing the drives", "from", src, "to", dst, "err", err)
		return
	}
	m.log.Info("server state copied to the next pool", "from", src, "to", dst)
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.Create(dst + ".tmp")
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Rename(dst+".tmp", dst)
}

// stop waits for the decommission workers after the context ended.
func (m *poolManager) stop() { m.wg.Wait() }
