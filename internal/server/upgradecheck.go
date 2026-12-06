// SPDX-License-Identifier: MIT OR Apache-2.0

package server

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/paps-jp/pinion/internal/storage/erasure"
)

// UpgradeCheck tells whether the nodes of a distributed deployment can be
// stopped one at a time now (to upgrade them, or for any other
// maintenance) while it keeps serving.
type UpgradeCheck struct {
	// Ready: no check failed. Warnings do not stop it.
	Ready  bool         `json:"ready"`
	Checks []CheckEntry `json:"checks"`
	// Versions is the version each node reported ("" if unknown).
	Versions map[string]string `json:"versions"`
}

// CheckEntry is one check of an UpgradeCheck.
type CheckEntry struct {
	Name string `json:"name"`
	// State: "ok", "warn" (it can go on, but read the detail) or "fail".
	State  string `json:"state"`
	Detail string `json:"detail"`
}

func (u *UpgradeCheck) add(name, state, format string, args ...any) {
	u.Checks = append(u.Checks, CheckEntry{Name: name, State: state, Detail: fmt.Sprintf(format, args...)})
	if state == "fail" {
		u.Ready = false
	}
}

// UpgradeCheck runs the checks (GET /cluster/upgrade-check).
func (a clusterAdmin) UpgradeCheck(ctx context.Context) any {
	return a.c.upgradeCheck(ctx, a.c.inst.Load())
}

func (c *cluster) upgradeCheck(ctx context.Context, in *Instance) *UpgradeCheck {
	u := &UpgradeCheck{Ready: true, Versions: map[string]string{}}
	nodes := c.status()

	// Every node runs: stopping one more would take two away.
	var down []string
	versions := map[string]bool{}
	for _, n := range nodes {
		u.Versions[n.URL] = n.Version
		versions[n.Version] = true
		if !n.Online {
			down = append(down, n.URL)
		}
	}
	if len(down) > 0 {
		u.add("nodes", "fail", "not answering: %s; start them again (or remove them) before stopping another node", strings.Join(down, ", "))
	} else {
		u.add("nodes", "ok", "all %d nodes answer", len(nodes))
	}
	switch {
	case versions[""]:
		u.add("versions", "warn", "a node runs a version that does not report it (v1.0.0-rc.18 or older); new objects use only the formats every node reads until all run this version")
	case len(versions) > 1:
		u.add("versions", "warn", "the nodes run different versions; an upgrade is under way: go on with the nodes still on the old one")
	default:
		u.add("versions", "ok", "every node runs the same version")
	}

	// The metadata (Raft) and the lock service keep a majority when one
	// member stops.
	st := c.raft.Status()
	switch voters := len(st.Config.Voters); {
	case st.Leader == "":
		u.add("metadata", "fail", "no metadata leader; wait until one is elected")
	case voters < 3:
		u.add("metadata", "fail", "%d metadata voter(s): stopping one stops cluster changes and IAM writes; add a third machine or a witness (`pinion cluster add --witness`)", voters)
	default:
		u.add("metadata", "ok", "%d voters; leader %s (it hands its role over when it stops)", voters, st.Leader)
	}
	if g := c.locker.cur.Load(); g != nil {
		worst := ""
		for _, grp := range g.nodes {
			if len(grp) < 3 {
				worst = strings.Join(grp, ", ")
			}
		}
		if worst != "" {
			u.add("locks", "fail", "the lock service is on fewer than three nodes (%s): stopping one stops writes", worst)
		} else {
			u.add("locks", "ok", "the lock service keeps a majority with one node stopped")
		}
	}

	// Each pool keeps serving with the drives of one machine gone.
	if in != nil {
		u.checkPools(ctx, in)
		var queued int64
		for _, s := range in.setList() {
			queued += s.HealStats().Queued
		}
		if queued > 0 {
			u.add("heal", "warn", "%d key(s) wait to be healed on this node; their copies are incomplete: wait a minute and check again", queued)
		} else {
			u.add("heal", "ok", "nothing waits to be healed on this node")
		}
	}
	return u
}

// checkPools checks that stopping any one machine leaves every pool
// readable and writable.
func (u *UpgradeCheck) checkPools(ctx context.Context, in *Instance) {
	type pool struct {
		index, setSize, parity int
		state                  string
		eps                    []string
	}
	var pools []pool
	if reg, err := in.currentRegistry(ctx); err == nil {
		for _, e := range reg.Pools {
			if e.State == erasure.PoolDecommissioned {
				continue
			}
			pools = append(pools, pool{e.Index, e.SetSize, e.Parity, e.State, e.Endpoints})
		}
	} else if info := in.erasureInfo(); info != nil && in.cluster != nil {
		pools = append(pools, pool{0, info.SetSize, info.Parity, erasure.PoolActive, in.cluster.view().list})
	}
	ok := true
	for _, p := range pools {
		if p.state != erasure.PoolActive {
			u.add("pools", "fail", "pool %d is %s; wait until it is done", p.index, p.state)
			ok = false
			continue
		}
		k := p.setSize - p.parity
		write := k
		if k == p.parity {
			write = k + 1
		}
		worst := maxPerNode(p.eps, p.setSize)
		left := p.setSize - worst
		switch {
		case left < k:
			u.add("pools", "fail", "pool %d: a set holds %d of its %d drives on one machine and %d parity: stopping that machine makes its data unreadable (lay the pools out over the machines first: `pinion cluster relayout`)",
				p.index, worst, p.setSize, p.parity)
			ok = false
		case left < write:
			u.add("pools", "fail", "pool %d: with one machine stopped %d of %d drives of a set remain and writes need %d: writes stop until it is back",
				p.index, left, p.setSize, write)
			ok = false
		}
	}
	if ok && len(pools) > 0 {
		var idx []string
		for _, p := range pools {
			idx = append(idx, fmt.Sprint(p.index))
		}
		slices.Sort(idx)
		u.add("pools", "ok", "pools %s stay readable and writable with any one machine stopped", strings.Join(idx, ", "))
	}
}
