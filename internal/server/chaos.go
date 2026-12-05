// SPDX-License-Identifier: MIT OR Apache-2.0

package server

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/paps-jp/pinion/internal/storage/drive"
)

// chaosControl implements admin.Chaos on the drives of an erasure pool.
type chaosControl struct{ in *Instance }

// resolve finds a drive by "dK", "K", "nodeN/dK" or its endpoint. It returns
// the node (0-based) and the pool-wide drive index. On a single node, dK is
// the K-th drive of the pool; in a distributed pool it is the K-th drive of
// the node (this node when no node is given).
func (c chaosControl) resolve(spec string) (node, index int, err error) {
	in := c.in
	s := strings.TrimSpace(spec)
	for i, d := range in.driveList() {
		if s == d {
			if in.cluster != nil {
				return in.cluster.view().eps[i].node, i, nil
			}
			return 0, i, nil
		}
	}
	self := 0
	if in.cluster != nil {
		self = in.cluster.self
	}
	node = self
	if n, rest, ok := strings.Cut(s, "/"); ok && strings.HasPrefix(n, "node") {
		v, err := strconv.Atoi(strings.TrimPrefix(n, "node"))
		nodes := 1
		if in.cluster != nil {
			nodes = len(in.cluster.view().nodes)
		}
		if err != nil || v < 1 || v > nodes {
			return 0, 0, fmt.Errorf("unknown node %q (node1..node%d)", n, nodes)
		}
		node, s = v-1, rest
	}
	k, err := strconv.Atoi(strings.TrimPrefix(s, "d"))
	if err != nil || k < 1 {
		return 0, 0, fmt.Errorf("unknown drive %q (use dK, nodeN/dK or an endpoint)", spec)
	}
	if in.cluster == nil {
		if k > len(in.driveList()) {
			return 0, 0, fmt.Errorf("unknown drive %q (d1..d%d)", spec, len(in.driveList()))
		}
		return 0, k - 1, nil
	}
	seen := 0
	for i, e := range in.cluster.view().eps {
		if e.node == node {
			seen++
			if seen == k {
				return node, i, nil
			}
		}
	}
	return 0, 0, fmt.Errorf("node%d has no drive d%d", node+1, k)
}

func (c chaosControl) Apply(ctx context.Context, action, spec string, delay time.Duration, count int) (map[string]any, error) {
	node, i, err := c.resolve(spec)
	if err != nil {
		return nil, err
	}
	in := c.in
	if in.cluster != nil && node != in.cluster.self {
		return in.cluster.forwardChaos(ctx, node, action, in.driveList()[i], delay, count)
	}
	ci, ok := in.localDrives[i]
	if !ok || ci >= len(in.chaos) {
		return nil, fmt.Errorf("drive %s is not on this node", in.driveList()[i])
	}
	d := in.chaos[ci]
	res := map[string]any{"action": action, "drive": c.name(i), "endpoint": in.driveList()[i]}
	switch action {
	case "kill-drive", "kill":
		err = d.SetMode(drive.ChaosOffline, 0)
	case "slow-drive", "slow":
		if delay <= 0 {
			delay = 500 * time.Millisecond
		}
		err = d.SetMode(drive.ChaosSlow, delay)
		res["delay"] = delay.String()
	case "revive":
		err = d.SetMode(drive.ChaosOK, 0)
		for _, s := range in.setList() {
			s.Kick()
		}
	case "corrupt":
		if count <= 0 {
			count = 10
		}
		size := in.erasureInfo().SetSize
		n, cerr := in.setList()[i/size].CorruptDrive(ctx, i%size, count)
		res["corruptedFiles"] = n
		err = cerr
	default:
		return nil, fmt.Errorf("unknown chaos action %q", action)
	}
	if err != nil {
		return nil, err
	}
	mode, _ := d.Mode()
	res["mode"] = mode
	return res, nil
}

// name returns the nodeN/dK name of a pool drive.
func (c chaosControl) name(i int) string {
	in := c.in
	if in.cluster == nil {
		return fmt.Sprintf("node1/d%d", i+1)
	}
	node, k := in.cluster.view().eps[i].node, 0
	for j := 0; j <= i; j++ {
		if in.cluster.view().eps[j].node == node {
			k++
		}
	}
	return fmt.Sprintf("node%d/d%d", node+1, k)
}

// Status lists every drive with its online state; the fault mode is known
// for this node's drives only.
func (c chaosControl) Status(ctx context.Context) []map[string]any {
	in := c.in
	var out []map[string]any
	for i, ds := range in.DriveStatus(ctx) {
		m := map[string]any{"drive": c.name(i), "endpoint": in.driveList()[i], "online": ds.Online}
		if ci, ok := in.localDrives[i]; ok && ci < len(in.chaos) {
			mode, delay := in.chaos[ci].Mode()
			m["mode"] = mode
			if mode == drive.ChaosSlow {
				m["delay"] = delay.String()
			}
		}
		out = append(out, m)
	}
	return out
}
