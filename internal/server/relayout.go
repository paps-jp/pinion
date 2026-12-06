// SPDX-License-Identifier: MIT OR Apache-2.0

package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/paps-jp/pinion/internal/storage/drive"
	"github.com/paps-jp/pinion/internal/storage/erasure"
	"github.com/paps-jp/pinion/internal/topology"
)

// A re-layout turns the pools of a deployment, each on the machines it was
// added with, into one pool over every machine, so that the data survives a
// machine like a RAID survives a disk: with N machines, N-1 machines' worth
// of space holds data. The new pool's drives are directories on the disks the
// nodes use already (DISK/.pinion-poolN), its parity is the most drives one
// machine holds in a set, and the old pools are then decommissioned into it,
// all at once so that no object moves twice. The metadata leader runs it; its
// state is in the metadata, so a new leader resumes it.

const metaRelayout = "relayout"

// poolDirPrefix names the directory of a pool made by a re-layout inside a
// disk of a node.
const poolDirPrefix = "/.pinion-pool"

// relayoutState is the re-layout in progress or the last one.
type relayoutState struct {
	ID         string    `json:"id"`
	Phase      string    `json:"phase"` // clean, add, drain, done, canceled
	Endpoints  []string  `json:"endpoints"`
	Parity     int       `json:"parity"`
	Pool       int       `json:"pool"` // the new pool, once added (-1 before)
	Drain      []int     `json:"drain"`
	Rate       int64     `json:"rate,omitempty"` // bytes per second (0: no bound)
	CleanTrash bool      `json:"cleanTrash,omitempty"`
	Cancel     bool      `json:"cancel,omitempty"`
	By         string    `json:"by,omitempty"`
	Started    time.Time `json:"started"`
	Finished   time.Time `json:"finished,omitzero"`
	Error      string    `json:"error,omitempty"`
}

func (s *relayoutState) active() bool {
	return s != nil && (s.Phase == "clean" || s.Phase == "add" || s.Phase == "drain")
}

// RelayoutPlan is what a re-layout would do now.
type RelayoutPlan struct {
	Nodes     []RelayoutNode `json:"nodes"`
	Endpoints []string       `json:"endpoints,omitempty"`
	Drives    int            `json:"drives"`
	SetSize   int            `json:"setSize"`
	Sets      int            `json:"sets"`
	Parity    int            `json:"parity"`
	// Pools are the pools whose data moves into the new pool.
	Pools []int `json:"pools"`
	// Bytes is the data stored now (latest versions; older versions come
	// on top), Used the space it takes on the disks and Need the space it
	// takes after the re-layout.
	Bytes int64 `json:"bytes"`
	Used  int64 `json:"used"`
	Need  int64 `json:"need"`
	// Free is the free space of the disks, each counted once.
	Free int64 `json:"free"`
	// Efficiency is the share of the space that holds data (k/n).
	Efficiency float64 `json:"efficiency"`
	Witnesses  int     `json:"witnesses"`
	// Survives says what a machine that stops leaves: "data" (nothing is
	// lost, the deployment pauses until it is back) or "service" (it keeps
	// serving reads and writes).
	Survives string `json:"survives"`
	// AtRisk is the data that a single machine stopping makes unreadable
	// now.
	AtRisk int64 `json:"atRisk"`
	// Exposed are the pools that a single machine stopping makes
	// unreadable, empty ones included (new data goes to them too).
	Exposed  []int    `json:"exposed,omitempty"`
	Problems []string `json:"problems,omitempty"`
}

// RelayoutNode is one machine in a RelayoutPlan.
type RelayoutNode struct {
	URL    string `json:"url"`
	Drives int    `json:"drives"`
	Total  int64  `json:"total"`
	Free   int64  `json:"free"`
	Used   int64  `json:"used"`   // taken by the pools now
	Need   int64  `json:"need"`   // taken by the new pool
	Writes int64  `json:"writes"` // written during the re-layout
}

// physRoot is the disk a drive path lives on: the drive itself, or the disk
// that holds a pool directory made by an earlier re-layout.
func physRoot(path string) string {
	if i := strings.LastIndex(path, poolDirPrefix); i > 0 {
		if _, err := strconv.Atoi(path[i+len(poolDirPrefix):]); err == nil {
			return path[:i]
		}
	}
	return path
}

// relayoutPlan computes the re-layout of the current pools.
func (in *Instance) relayoutPlan(ctx context.Context) (*RelayoutPlan, error) {
	cl := in.cluster
	if cl == nil || in.poolMgr() == nil {
		return nil, fmt.Errorf("%w: a server that runs alone has one machine; add machines first", errPoolState)
	}
	reg, err := in.currentRegistry(ctx)
	if err != nil {
		return nil, err
	}
	stats := map[int]PoolStatus{}
	for _, s := range in.poolMgr().Status(ctx) {
		stats[s.Index] = s
	}
	p := &RelayoutPlan{Witnesses: len(cl.witnessNodes())}
	type disk struct{ node, path, url string }
	var nodes []string
	disks := map[string][]disk{} // node -> its disks, in pool order
	next := 0
	usedOn := map[string]int64{}
	spans := 0 // the machines of the last pool that takes data
	for _, e := range reg.Pools {
		next = max(next, e.Index+1)
		if e.State == erasure.PoolDecommissioned || e.Tier == erasure.TierCold {
			continue // a cold tier stays as it is, on its own disks
		}
		if e.State != erasure.PoolActive {
			p.Problems = append(p.Problems, fmt.Sprintf("pool %d is %s; wait until it is done", e.Index, e.State))
			continue
		}
		p.Pools = append(p.Pools, e.Index)
		st := stats[e.Index]
		used := int64(0)
		if k := st.SetSize - st.Parity; k > 0 {
			used = st.Bytes * int64(st.SetSize) / int64(k)
		}
		p.Bytes += st.Bytes
		p.Used += used
		poolNodes := map[string]int{}
		for _, u := range e.Endpoints {
			base, path, err := endpointBase(u)
			if err != nil {
				continue
			}
			poolNodes[base]++
			if !slices.Contains(nodes, base) {
				nodes = append(nodes, base)
			}
			root := physRoot(path)
			if !slices.ContainsFunc(disks[base], func(d disk) bool { return d.path == root }) {
				disks[base] = append(disks[base], disk{node: base, path: root, url: u})
			}
		}
		for n, c := range poolNodes {
			usedOn[n] += used * int64(c) / int64(len(e.Endpoints))
		}
		if len(poolNodes) == 1 || st.Parity < maxPerNode(e.Endpoints, st.SetSize) {
			p.AtRisk += st.Bytes
			p.Exposed = append(p.Exposed, e.Index)
		}
		spans = len(poolNodes)
	}
	if len(p.Pools) == 0 {
		p.Problems = append(p.Problems, "no pool takes data")
	}
	if len(nodes) < 2 {
		p.Problems = append(p.Problems, "the data is on one machine; add a machine first (`pinion cluster add`)")
	} else if len(p.Pools) == 1 && len(p.Exposed) == 0 && spans == len(nodes) {
		// The pool already spans every machine: a re-layout would rewrite
		// all of it into the same shape.
		p.Problems = append(p.Problems, fmt.Sprintf("pool %d already spans every machine and survives one stopping; nothing to re-lay out (add a machine first)", p.Pools[0]))
	}
	// The new pool: a directory on every disk, the machines interleaved.
	var per []joinedNode
	for _, n := range nodes {
		jn := joinedNode{Node: n}
		for _, d := range disks[n] {
			jn.Drives = append(jn.Drives, n+d.path+poolDirPrefix+strconv.Itoa(next))
		}
		per = append(per, jn)
	}
	p.Endpoints = interleave(per)
	p.Drives = len(p.Endpoints)
	if p.Drives > 0 {
		if size, err := erasure.SetSize(p.Drives); err != nil {
			p.Problems = append(p.Problems, err.Error())
		} else {
			p.SetSize, p.Sets = size, p.Drives/size
			p.Parity = maxPerNode(p.Endpoints, size)
			if p.Parity*2 > size {
				p.Problems = append(p.Problems, fmt.Sprintf("a set of %d drives would hold %d drives of one machine; spread the drives more evenly over the machines", size, p.Parity))
			}
		}
	}
	if k := p.SetSize - p.Parity; k > 0 && p.SetSize > 0 {
		p.Need = p.Bytes * int64(p.SetSize) / int64(k)
		p.Efficiency = float64(k) / float64(p.SetSize)
	}
	for _, n := range nodes {
		rn := RelayoutNode{URL: n, Drives: len(disks[n]), Used: usedOn[n]}
		for _, d := range disks[n] {
			if dr := cl.driveFor(d.url); dr != nil {
				if info, err := dr.Info(ctx); err == nil {
					rn.Total += int64(info.Total)
					rn.Free += int64(info.Free)
				}
			}
		}
		if p.Drives > 0 {
			rn.Need = p.Need * int64(rn.Drives) / int64(p.Drives)
		}
		rn.Writes = rn.Need
		p.Free += rn.Free
		if rn.Need > rn.Free+rn.Used {
			p.Problems = append(p.Problems, fmt.Sprintf("%s needs %s for the new pool but has %s (free and freed)", n, sizeText(rn.Need), sizeText(rn.Free+rn.Used)))
		}
		p.Nodes = append(p.Nodes, rn)
	}
	// Writes need k drives of a set, k+1 when data and parity are equal: a
	// machine stopping leaves enough only when parity is the smaller half,
	// and the metadata and locks keep a majority (three machines, or a
	// witness).
	p.Survives = "data"
	if k := p.SetSize - p.Parity; k != p.Parity && (len(nodes) >= 3 || p.Witnesses > 0) {
		p.Survives = "service"
	}
	return p, nil
}

// maxPerNode is the most drives one machine holds in a set of eps (consecutive
// runs of setSize).
func maxPerNode(eps []string, setSize int) int {
	worst := 0
	for s := 0; setSize > 0 && s+setSize <= len(eps); s += setSize {
		count := map[string]int{}
		for _, u := range eps[s : s+setSize] {
			if base, _, err := endpointBase(u); err == nil {
				count[base]++
				worst = max(worst, count[base])
			}
		}
	}
	return worst
}

func sizeText(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

// relayoutStatus returns the stored re-layout (nil: none).
func (c *cluster) relayoutStatus() *relayoutState {
	raw, ok := c.meta.get(metaRelayout)
	if !ok {
		return nil
	}
	var s relayoutState
	if json.Unmarshal(raw, &s) != nil {
		return nil
	}
	return &s
}

func (c *cluster) saveRelayout(ctx context.Context, s *relayoutState) error {
	raw, _ := json.Marshal(s)
	return c.setMeta(ctx, metaRelayout, raw)
}

// RelayoutOptions are the choices of a re-layout.
type RelayoutOptions struct {
	Rate       int64 // bytes per second (0: no bound)
	CleanTrash bool  // expire the trash first, so that less is moved
}

// StartRelayout records a re-layout; the metadata leader runs it.
func (in *Instance) StartRelayout(ctx context.Context, o RelayoutOptions, by string) (*RelayoutPlan, error) {
	cl := in.cluster
	if cl == nil || cl.raft == nil {
		return nil, fmt.Errorf("%w: a server that runs alone has one machine; add machines first", errPoolState)
	}
	if s := cl.relayoutStatus(); s.active() {
		return nil, fmt.Errorf("%w: a re-layout is running (%s)", errPoolState, s.Phase)
	}
	p, err := in.relayoutPlan(ctx)
	if err != nil {
		return nil, err
	}
	if len(p.Problems) > 0 {
		return p, fmt.Errorf("%w: %s", errPoolInput, strings.Join(p.Problems, "; "))
	}
	s := &relayoutState{ID: topology.NewID(), Phase: "add", Endpoints: p.Endpoints, Parity: p.Parity, Pool: -1, Drain: p.Pools,
		Rate: o.Rate, CleanTrash: o.CleanTrash, By: by, Started: time.Now().UTC()}
	if o.CleanTrash {
		s.Phase = "clean"
	}
	if err := cl.saveRelayout(ctx, s); err != nil {
		return nil, err
	}
	in.log().Info("re-layout started", "drives", p.Drives, "setSize", p.SetSize, "parity", p.Parity, "pools", p.Pools, "by", by)
	return p, nil
}

// CancelRelayout stops a re-layout: the data moved so far stays in the new
// pool, the rest stays where it is.
func (in *Instance) CancelRelayout(ctx context.Context) error {
	cl := in.cluster
	if cl == nil {
		return fmt.Errorf("%w: no re-layout runs", errPoolNotFound)
	}
	s := cl.relayoutStatus()
	if !s.active() {
		return fmt.Errorf("%w: no re-layout runs", errPoolNotFound)
	}
	s.Cancel = true
	return cl.saveRelayout(ctx, s)
}

// SetRelayoutRate changes the bound of a running re-layout.
func (in *Instance) SetRelayoutRate(ctx context.Context, rate int64) error {
	cl := in.cluster
	s := cl.relayoutStatus()
	if !s.active() {
		return fmt.Errorf("%w: no re-layout runs", errPoolNotFound)
	}
	s.Rate = max(rate, 0)
	return cl.saveRelayout(ctx, s)
}

// leadRelayout runs the re-layout on the metadata leader.
func (in *Instance) leadRelayout(ctx context.Context) {
	cl := in.cluster
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	leading := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		st := cl.raft.Status()
		s := cl.relayoutStatus()
		if st.State != "leader" || !s.active() {
			if leading {
				in.Layer.SetDrainRate(0)
				leading = false
			}
			continue
		}
		leading = true
		in.Layer.SetDrainRate(s.Rate)
		if err := in.relayoutStep(ctx, s); err != nil && ctx.Err() == nil {
			in.log().Warn("re-layout step failed; retrying", "phase", s.Phase, "err", err)
			s.Error = err.Error()
			_ = cl.saveRelayout(ctx, s)
		}
	}
}

// relayoutStep moves the re-layout s one step on.
func (in *Instance) relayoutStep(ctx context.Context, s *relayoutState) error {
	cl, m := in.cluster, in.poolMgr()
	save := func() error {
		s.Error = ""
		return cl.saveRelayout(ctx, s)
	}
	if s.Cancel {
		for _, idx := range s.Drain {
			if e := m.entry(idx); e != nil && e.State == erasure.PoolDecommissioning {
				if err := m.Cancel(ctx, idx); err != nil && !errors.Is(err, errPoolState) {
					return err
				}
			}
		}
		s.Phase, s.Finished = "canceled", time.Now().UTC()
		in.Layer.SetDrainRate(0)
		in.log().Info("re-layout canceled; the data moved stays in the new pool", "pool", s.Pool)
		return save()
	}
	switch s.Phase {
	case "clean":
		if in.Scanner != nil {
			st := in.Scanner.ScanOnce(ctx, time.Now())
			in.log().Info("re-layout: expired data removed before moving", "stats", fmt.Sprintf("%+v", st))
		}
		s.Phase = "add"
		return save()
	case "add":
		if err := in.AddPoolParity(ctx, s.Endpoints, s.Parity); err != nil {
			return err
		}
		reg, err := in.currentRegistry(ctx)
		if err != nil {
			return err
		}
		for _, e := range reg.Pools {
			if slices.Equal(e.Endpoints, s.Endpoints) {
				s.Pool = e.Index
			}
		}
		s.Phase = "drain"
		return save()
	case "drain":
		// Every old pool drains at once: the new pool is then the only one
		// that takes data, and no object is moved twice.
		done := true
		for _, idx := range s.Drain {
			e := m.entry(idx)
			switch {
			case e == nil || e.State == erasure.PoolDecommissioned:
			case e.State == erasure.PoolActive:
				if err := m.Decommission(ctx, idx); err != nil {
					return err
				}
				done = false
			default:
				done = false
			}
		}
		if !done {
			return nil
		}
		s.Phase, s.Finished = "done", time.Now().UTC()
		in.Layer.SetDrainRate(0)
		in.log().Info("re-layout done: the data is in one pool over every machine", "pool", s.Pool)
		return save()
	}
	return nil
}

// relayoutAdmin adapts the re-layout to the admin API.
type relayoutAdmin struct{ in *Instance }

func (a relayoutAdmin) Status(ctx context.Context) (any, error) {
	p, err := a.in.relayoutPlan(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"plan": p}
	if s := a.in.cluster.relayoutStatus(); s != nil {
		st := map[string]any{"id": s.ID, "phase": s.Phase, "pool": s.Pool, "pools": s.Drain, "rate": s.Rate, "cleanTrash": s.CleanTrash,
			"started": s.Started, "error": s.Error, "by": s.By}
		if !s.Finished.IsZero() {
			st["finished"] = s.Finished
		}
		var moved, bytes, failed int64
		for _, ps := range a.in.poolMgr().Status(ctx) {
			if slices.Contains(s.Drain, ps.Index) && ps.Decommission != nil {
				moved += ps.Decommission.Moved
				bytes += ps.Decommission.Bytes
				failed += ps.Decommission.Failed
			}
		}
		st["moved"], st["movedBytes"], st["failed"] = moved, bytes, failed
		out["relayout"] = st
	}
	return out, nil
}

func (a relayoutAdmin) Start(ctx context.Context, rate int64, cleanTrash bool, by string) (any, error) {
	p, err := a.in.StartRelayout(ctx, RelayoutOptions{Rate: rate, CleanTrash: cleanTrash}, by)
	return p, err
}

func (a relayoutAdmin) Cancel(ctx context.Context) error { return a.in.CancelRelayout(ctx) }

func (a relayoutAdmin) SetRate(ctx context.Context, rate int64) error {
	return a.in.SetRelayoutRate(ctx, rate)
}

// entry returns a copy of the registry entry of pool index (nil: none).
func (m *poolManager) entry(index int) *erasure.PoolEntry {
	m.mu.Lock()
	defer m.mu.Unlock()
	if e := m.reg.Entry(index); e != nil {
		c := *e
		return &c
	}
	return nil
}

// registryOnDisk returns the newest pools.json on the drives of eps that
// this machine can read (nil: none).
func registryOnDisk(eps []string) *erasure.Registry {
	var reg *erasure.Registry
	for _, u := range eps {
		_, path, err := endpointBase(u)
		if err != nil {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(pathDir(path), ".pinion.sys", "pools.json"))
		if err != nil {
			continue
		}
		var r erasure.Registry
		if json.Unmarshal(raw, &r) == nil && (reg == nil || r.Revision > reg.Revision) {
			reg = &r
		}
	}
	return reg
}

// decommissioned returns the drives of the pools reg marks decommissioned.
func decommissioned(reg *erasure.Registry) map[string]bool {
	gone := map[string]bool{}
	if reg == nil {
		return gone
	}
	for _, e := range reg.Pools {
		if e.State == erasure.PoolDecommissioned {
			for _, u := range e.Endpoints {
				gone[u] = true
			}
		}
	}
	return gone
}

// goneEndpoints returns the drives of decommissioned pools: from the pool
// manager once the node runs, from pools.json on its drives before.
func (c *cluster) goneEndpoints() map[string]bool {
	if in := c.inst.Load(); in != nil {
		if m := in.poolMgr(); m != nil {
			m.mu.Lock()
			defer m.mu.Unlock()
			return decommissioned(m.reg)
		}
	}
	// Before it runs: pools.json on this node's own drives (another node's
	// drive path names a disk here only by chance; a joining node's drives
	// hold none yet, and its peers name the pools then).
	var own []string
	for _, e := range c.view().eps {
		if e.node == c.self {
			own = append(own, e.url)
		}
	}
	return decommissioned(registryOnDisk(own))
}

// withoutEndpoints returns list without the endpoints in gone.
func withoutEndpoints(list []string, gone map[string]bool) []string {
	if len(gone) == 0 {
		return list
	}
	out := make([]string, 0, len(list))
	for _, u := range list {
		if !gone[u] {
			out = append(out, u)
		}
	}
	return out
}

// dropDecommissioned removes from a node's endpoint list the pools that
// pools.json (the newest copy on the drives this machine can read) marks
// decommissioned.
func dropDecommissioned(eps []string, groups []int) ([]string, []int) {
	gone := decommissioned(registryOnDisk(eps))
	if len(gone) == 0 || len(groups) == 0 {
		return eps, groups
	}
	var outEps []string
	var outGroups []int
	at := 0
	for _, g := range groups {
		if at+g > len(eps) {
			return eps, groups
		}
		part := eps[at : at+g]
		at += g
		if gone[part[0]] {
			continue
		}
		outEps = append(outEps, part...)
		outGroups = append(outGroups, g)
	}
	if len(outEps) == 0 {
		return eps, groups
	}
	return outEps, outGroups
}

// witnessNodes returns the nodes that only vote and hold locks (no drives).
func (c *cluster) witnessNodes() []string {
	var out []string
	for k := range c.meta.prefix(metaWitness) {
		out = append(out, strings.TrimPrefix(k, metaWitness))
	}
	slices.Sort(out)
	return out
}

// metaWitness lists the witness nodes (metaWitness + node URL).
const metaWitness = "witness/"

// driveFor returns the drive of endpoint url (nil: unknown).
func (c *cluster) driveFor(url string) drive.Drive {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.driveOf[url]
}
