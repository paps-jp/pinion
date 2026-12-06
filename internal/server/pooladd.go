// SPDX-License-Identifier: MIT OR Apache-2.0

package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/paps-jp/pinion/internal/admin"
	"github.com/paps-jp/pinion/internal/rpc"
	"github.com/paps-jp/pinion/internal/storage"
	"github.com/paps-jp/pinion/internal/storage/drive"
	"github.com/paps-jp/pinion/internal/storage/erasure"
)

// A pool is added to a running distributed deployment in two steps, so that
// no key is written to two pools while the nodes switch over:
//
//  1. The node that runs AddPool formats the new drives and writes pools.json
//     with the pool in state "adding". Every node opens the pool (Raft tells
//     them; a node that was down reads pools.json when it starts) and places
//     no new key on it, but already takes the key lock across pools.
//  2. Once every node reports the new revision, the pool becomes "active"
//     and takes new keys.
//
// The nodes of the new pool run before it is added: they are started with
// the endpoint list of the deployment followed by their own drives and wait
// until the pool is formatted.

// poolAddWait bounds how long AddPool waits for every node to open the pool.
var poolAddWait = 2 * time.Minute

// AddPool adds the drives urls (http(s)://node/path) as a new pool.
func (in *Instance) AddPool(ctx context.Context, urls []string) error {
	return in.AddPoolParity(ctx, urls, 0)
}

// AddPoolParity is AddPool with the parity of the new pool (0: the server's
// default for its set size).
func (in *Instance) AddPoolParity(ctx context.Context, urls []string, parity int) error {
	cl := in.cluster
	if cl == nil {
		return fmt.Errorf("%w: a single server adds a pool when it is restarted with the new drives after the existing ones", errPoolState)
	}
	if len(urls) == 0 {
		return fmt.Errorf("%w: no drive given", errPoolInput)
	}
	setSize, err := erasure.SetSize(len(urls))
	if err != nil {
		return fmt.Errorf("%w: %v", errPoolInput, err)
	}
	for _, u := range urls {
		if _, _, err := endpointBase(u); err != nil {
			return fmt.Errorf("%w: %v", errPoolInput, err)
		}
	}
	in.addMu.Lock()
	defer in.addMu.Unlock()
	reg, err := in.currentRegistry(ctx)
	if err != nil {
		return err
	}
	var entry *erasure.PoolEntry
	for i := range reg.Pools {
		if reg.Pools[i].State != erasure.PoolAdding {
			continue
		}
		if !slices.Equal(reg.Pools[i].Endpoints, urls) {
			return fmt.Errorf("%w: pool %d is being added; add it again with the same drives to finish it", errPoolState, reg.Pools[i].Index)
		}
		entry = &reg.Pools[i]
	}
	if entry == nil {
		known := map[string]bool{}
		for _, d := range in.driveList() {
			known[d] = true
		}
		for _, u := range urls {
			if known[u] {
				return fmt.Errorf("%w: %s is already a drive of the deployment", errPoolInput, u)
			}
		}
	}
	drives, err := cl.addEndpoints(urls, in.cfg.Fsync)
	if err != nil {
		return err
	}
	if err := cl.checkPeers(ctx); err != nil {
		return err
	}
	if err := cl.prepareDrives(ctx, urls); err != nil {
		return err
	}
	for _, n := range cl.nodesOf(urls) {
		if !cl.isOnline(n) {
			return fmt.Errorf("%w: node %s does not answer; start it with the endpoint list of the deployment followed by its drives first", errPoolState, n)
		}
	}
	for _, d := range drives {
		if _, err := d.Info(ctx); err != nil {
			return fmt.Errorf("%w: drive %s does not answer (is its node started with it?): %v", errPoolState, d, err)
		}
	}
	all := append(append([]drive.Drive(nil), in.drivesOfPools()...), drives...)
	if entry == nil {
		next := 0
		for _, e := range reg.Pools {
			next = max(next, e.Index+1)
		}
		if parity == 0 {
			parity = in.cfg.Parity
		}
		if parity == 0 {
			parity = erasure.DefaultParity(setSize)
		}
		pf, err := erasure.LoadPoolOptions(ctx, drives, setSize, parity,
			erasure.PoolOptions{CanFormat: true, Pool: next, DeploymentID: reg.DeploymentID, Version: erasure.FormatPools})
		if err != nil {
			return fmt.Errorf("format the new pool: %w", err)
		}
		if pf.DeploymentID != reg.DeploymentID {
			return fmt.Errorf("%w: the drives belong to deployment %s, this one is %s", errPoolInput, pf.DeploymentID, reg.DeploymentID)
		}
		added := erasure.PoolEntry{Index: next, Anchor: pf.Layout.Sets[0][0], Drives: len(urls), SetSize: setSize,
			Parity: pf.Layout.Parity, State: erasure.PoolAdding, Added: time.Now().UTC(), Endpoints: urls}
		entry = &added
		if err := erasure.SetFormatVersion(ctx, all, erasure.FormatPools); err != nil {
			return err
		}
		err = in.poolMgr().mutate(ctx, all, func(r *erasure.Registry) error {
			for i := range r.Pools { // record the endpoints of every pool
				if e := reg.Entry(r.Pools[i].Index); e != nil && len(r.Pools[i].Endpoints) == 0 {
					r.Pools[i].Endpoints = e.Endpoints
				}
			}
			r.Pools = append(r.Pools, added)
			return nil
		})
		if err != nil {
			return err
		}
		in.log().Info("pool formatted; the nodes are opening it", "pool", next, "drives", len(urls), "setSize", setSize, "parity", pf.Layout.Parity)
	}
	index := entry.Index
	if err := in.reloadPools(ctx, true); err != nil {
		return err
	}
	cl.announcePools(ctx, cl.rev.Load())
	if err := cl.waitRevs(ctx, cl.rev.Load(), poolAddWait); err != nil {
		return fmt.Errorf("%w: pool %d is formatted but %v; run the same addition again to finish it", errPoolState, index, err)
	}
	// Step 2: every node has the pool; it takes new keys from now on.
	err = in.poolMgr().mutate(ctx, all, func(r *erasure.Registry) error {
		if e := r.Entry(index); e != nil {
			e.State = erasure.PoolActive
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := in.reloadPools(ctx, true); err != nil {
		return err
	}
	cl.announcePools(ctx, cl.rev.Load())
	// The other nodes place keys on the pool once they read the new state
	// (a node that misses the announcement catches up at its next ping).
	_ = cl.waitRevs(ctx, cl.rev.Load(), 10*time.Second)
	in.log().Info("pool added", "pool", index, "drives", len(urls))
	return nil
}

var errPoolInput = admin.ErrPoolInvalid

func (in *Instance) log() *slog.Logger {
	if in.cfg.Log != nil {
		return in.cfg.Log
	}
	return slog.New(slog.DiscardHandler)
}

// drivesOfPools returns the drives of every pool.
func (in *Instance) drivesOfPools() []drive.Drive {
	in.topoMu.RLock()
	defer in.topoMu.RUnlock()
	return in.poolDrives
}

// currentRegistry returns a copy of the pools as this node knows them, with
// the endpoints of every pool.
func (in *Instance) currentRegistry(ctx context.Context) (*erasure.Registry, error) {
	m := in.poolMgr()
	if m == nil {
		return nil, fmt.Errorf("%w: this deployment has no pool manager", errPoolState)
	}
	eps := in.driveList()
	m.mu.Lock()
	defer m.mu.Unlock()
	reg := *m.reg
	reg.Pools = append([]erasure.PoolEntry(nil), m.reg.Pools...)
	for i := range reg.Pools {
		e := &reg.Pools[i]
		if e.Decommission != nil {
			d := *e.Decommission
			e.Decommission = &d
		}
		if len(e.Endpoints) == 0 {
			for _, r := range m.runs {
				if r.entry != nil && r.entry.Anchor == e.Anchor && r.start+r.n <= len(eps) {
					e.Endpoints = append([]string(nil), eps[r.start:r.start+r.n]...)
				}
			}
		}
	}
	return &reg, nil
}

// reloadPools reads pools.json and opens the pools this node does not run
// yet, and takes the states of the others (adding, active).
func (in *Instance) reloadPools(ctx context.Context, force bool) error {
	cl := in.cluster
	if cl == nil {
		return nil
	}
	in.reloadMu.Lock()
	defer in.reloadMu.Unlock()
	reg, err := erasure.ReadRegistry(ctx, in.drivesOfPools())
	if err != nil || reg == nil {
		return err
	}
	if reg.Revision <= cl.rev.Load() && !force {
		return nil
	}
	cl.applyLocks(reg)
	layer := in.Layer
	present := map[int]int{}
	for p := 0; p < layer.Pools(); p++ {
		present[layer.PoolID(p)] = p
	}
	entries := append([]erasure.PoolEntry(nil), reg.Pools...)
	sort.Slice(entries, func(i, j int) bool { return entries[i].Index < entries[j].Index })
	for _, e := range entries {
		if p, ok := present[e.Index]; ok {
			layer.SetDraining(p, e.State != erasure.PoolActive)
			layer.SetCold(p, e.Tier == erasure.TierCold)
			if e.State == erasure.PoolDecommissioned {
				layer.SetRetired(p, true)
			}
			continue
		}
		if e.State == erasure.PoolDecommissioned || len(e.Endpoints) == 0 {
			continue
		}
		if err := in.openAddedPool(ctx, e); err != nil {
			return fmt.Errorf("open pool %d: %w", e.Index, err)
		}
	}
	in.topoMu.Lock()
	m := in.pools
	drives, eps := in.poolDrives, in.Drives
	in.topoMu.Unlock()
	m.mu.Lock()
	old := m.runs
	m.reg, m.drives = reg, drives
	m.runs = nil
	for _, r := range old {
		if e := regByAnchor(reg, r.entry.Anchor); e != nil {
			m.runs = append(m.runs, poolRun{start: r.start, n: r.n, entry: e})
		}
	}
	for i := range reg.Pools {
		e := &reg.Pools[i]
		if len(e.Endpoints) == 0 || slices.ContainsFunc(m.runs, func(r poolRun) bool { return r.entry == e }) {
			continue
		}
		if at := slices.Index(eps, e.Endpoints[0]); at >= 0 {
			m.runs = append(m.runs, poolRun{start: at, n: len(e.Endpoints), entry: e})
		}
	}
	m.mu.Unlock()
	cl.rev.Store(reg.Revision)
	drop := map[string]bool{}
	for _, e := range reg.Pools {
		if e.State == erasure.PoolDecommissioned {
			for _, u := range e.Endpoints {
				drop[u] = true
			}
		}
	}
	cl.saveTopologyWithout(drop) // cluster.json: a restart leaves decommissioned pools out
	return nil
}

// openAddedPool opens a pool added while this node runs.
func (in *Instance) openAddedPool(ctx context.Context, e erasure.PoolEntry) error {
	cl := in.cluster
	drives, err := cl.addEndpoints(e.Endpoints, in.cfg.Fsync)
	if err != nil {
		return err
	}
	var pf *erasure.PoolFormat
	deadline := time.Now().Add(30 * time.Second)
	for {
		pf, err = erasure.LoadPoolOptions(ctx, drives, e.SetSize, e.Parity, erasure.PoolOptions{})
		if err == nil || !errors.Is(err, erasure.ErrWaitForDrives) || time.Now().After(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	if err != nil {
		return err
	}
	parity := pf.Layout.Parity
	base := len(in.setList())
	var sets []*erasure.Set
	var backends []storage.SetBackend
	for s := 0; s < len(drives)/e.SetSize; s++ {
		idx, name := base+s, setName(e.Index, s)
		o := erasure.Options{Parity: parity, Log: in.cfg.Log, InlineMax: in.cfg.InlineMax, SHA256: in.cfg.BitrotSHA256,
			Distributed: true, Locker: cl.locker, MetaVersion: cl.metaVersion, Name: name, OnChange: func(bucket, key string) { cl.notify(idx, name, bucket, key) }}
		set, err := erasure.Open(ctx, idx, drives[s*e.SetSize:(s+1)*e.SetSize], o)
		if err != nil {
			return fmt.Errorf("open set %d: %w", s+1, err)
		}
		sets = append(sets, set)
		backends = append(backends, set)
	}
	layer := in.Layer
	if err := layer.AddPool(e.Index, e.Endpoints, e.SetSize, parity, backends); err != nil {
		return err
	}
	layer.SetDraining(layer.Pools()-1, e.State != erasure.PoolActive)
	layer.SetCold(layer.Pools()-1, e.Tier == erasure.TierCold)
	if _, err := layer.SyncBuckets(ctx); err != nil {
		return fmt.Errorf("create the buckets on the new pool: %w", err)
	}
	in.topoMu.Lock()
	in.sets = append(append([]*erasure.Set(nil), in.sets...), sets...)
	in.Drives = append(append([]string(nil), in.Drives...), e.Endpoints...)
	in.poolDrives = append(append([]drive.Drive(nil), in.poolDrives...), drives...)
	info := *in.Erasure
	if len(info.Pools) == 0 {
		info.Pools = []PoolInfo{{Index: 0, Drives: len(in.Drives) - len(e.Endpoints), Sets: info.Sets, SetSize: info.SetSize, Parity: info.Parity, State: erasure.PoolActive}}
	} else {
		info.Pools = append([]PoolInfo(nil), info.Pools...)
	}
	info.Pools = append(info.Pools, PoolInfo{Index: e.Index, Drives: len(e.Endpoints), Sets: len(sets), SetSize: e.SetSize, Parity: parity, State: e.State})
	info.Sets += len(sets)
	in.Erasure = &info
	runCtx, every := in.runCtx, in.healEvery
	all := in.sets
	in.topoMu.Unlock()
	cl.setSets(ctx, all)
	cl.saveTopology()
	if runCtx != nil {
		for _, s := range sets {
			s.StartHealing(runCtx, every, false)
		}
	}
	in.log().Info("pool opened", "pool", e.Index, "drives", len(e.Endpoints), "state", e.State)
	return nil
}

// reloadPools runs Instance.reloadPools in the background workers, logging
// failures (the next ping or announcement retries).
func (c *cluster) reloadPools(in *Instance) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := in.reloadPools(ctx, false); err != nil {
		c.log.Warn("could not open the pools added to the deployment; retrying", "err", err)
	}
}

// extendFromRegistry adds the pools that pools.json lists but the endpoint
// list does not (pools added while this node was down) to the drives and
// the argument groups.
func (c *cluster) extendFromRegistry(ctx context.Context, cfg Config, drives []drive.Drive) ([]drive.Drive, []int, error) {
	groups := append([]int(nil), groupSizes(cfg, len(drives))...)
	reg, err := erasure.ReadRegistry(ctx, drives)
	if err != nil || reg == nil {
		return drives, cfg.DriveGroups, nil // planPools reports what it needs
	}
	known := map[string]bool{}
	for _, u := range c.view().list {
		known[u] = true
	}
	entries := append([]erasure.PoolEntry(nil), reg.Pools...)
	sort.Slice(entries, func(i, j int) bool { return entries[i].Index < entries[j].Index })
	added := false
	for _, e := range entries {
		if e.State == erasure.PoolDecommissioned || len(e.Endpoints) == 0 || known[e.Endpoints[0]] {
			continue
		}
		nd, err := c.addEndpoints(e.Endpoints, cfg.Fsync)
		if err != nil {
			return nil, nil, err
		}
		drives = append(drives, nd...)
		groups = append(groups, len(e.Endpoints))
		added = true
		if len(c.standby) > 0 {
			c.log.Info("the new pool with this node's drives is formatted", "pool", e.Index, "drives", len(e.Endpoints))
		} else {
			c.log.Info("pool added while this node was down", "pool", e.Index, "drives", len(e.Endpoints))
		}
	}
	if !added {
		return drives, cfg.DriveGroups, nil
	}
	return drives, groups, nil
}

// nodesOf returns the nodes of the drives urls.
// prepareDrives has the nodes that are members already serve their drives
// among urls (new directories on their disks) before the pool is formatted.
// Nodes waiting to be added serve theirs from the start.
func (c *cluster) prepareDrives(ctx context.Context, urls []string) error {
	raw, _ := json.Marshal(urls)
	for _, n := range c.nodesOf(urls) {
		if n == c.selfURL {
			continue
		}
		cl := c.clientFor(n)
		if cl == nil {
			continue
		}
		if _, err := cl.Unary(ctx, mPrepareDrives, raw); err != nil {
			var e *rpc.Error
			if errors.As(err, &e) && e.Code == rpc.Unimplemented {
				continue // an older build: the drive check below reports it
			}
			return fmt.Errorf("%w: node %s cannot serve its drives of the new pool: %v", errPoolState, n, err)
		}
	}
	return nil
}

func (c *cluster) nodesOf(urls []string) []string {
	var out []string
	for _, u := range urls {
		if b, _, err := endpointBase(u); err == nil && !slices.Contains(out, b) {
			out = append(out, b)
		}
	}
	return out
}

// isOnline reports whether node answered the last ping (this node is).
func (c *cluster) isOnline(node string) bool {
	if node == c.selfURL {
		return true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, n := range c.view().nodes {
		if n == node && i < len(c.online) {
			return c.online[i]
		}
	}
	return false
}

const metaPoolsRev = "pools/rev"

// announcePools tells the other nodes that pools.json changed (they read it
// when the value is applied).
func (c *cluster) announcePools(ctx context.Context, rev int64) {
	if c.raft == nil {
		return
	}
	if err := c.setMeta(ctx, metaPoolsRev, []byte(strconv.FormatInt(rev, 10))); err != nil {
		c.log.Warn("could not announce the new pools; the nodes read pools.json at their next check", "err", err)
	}
}

// waitRevs waits until every online node runs pools.json revision rev.
func (c *cluster) waitRevs(ctx context.Context, rev int64, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		_ = c.checkPeers(ctx)
		revs := c.peerRevs()
		var behind []string
		for _, n := range c.view().nodes {
			if n == c.selfURL {
				continue
			}
			// A node that is down opens the pool from pools.json when it
			// starts again.
			if r, ok := revs[n]; ok && r < rev {
				behind = append(behind, n)
			}
		}
		if len(behind) == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("these nodes have not opened it: %s", strings.Join(behind, ", "))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}
