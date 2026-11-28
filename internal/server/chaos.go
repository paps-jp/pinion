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

// resolve finds a drive by "dK", "K", "nodeN/dK" or its endpoint, and returns
// its pool-wide index.
func (c chaosControl) resolve(spec string) (int, error) {
	in := c.in
	s := strings.TrimSpace(spec)
	if node, rest, ok := strings.Cut(s, "/"); ok && strings.HasPrefix(node, "node") {
		if node != "node1" {
			return 0, fmt.Errorf("unknown node %q: this server is a single node (node1)", node)
		}
		s = rest
	}
	for i, d := range in.Drives {
		if s == d {
			return i, nil
		}
	}
	n, err := strconv.Atoi(strings.TrimPrefix(s, "d"))
	if err != nil || n < 1 || n > len(in.Drives) {
		return 0, fmt.Errorf("unknown drive %q (use d1..d%d, node1/dK or an endpoint)", spec, len(in.Drives))
	}
	return n - 1, nil
}

func (c chaosControl) Apply(ctx context.Context, action, spec string, delay time.Duration, count int) (map[string]any, error) {
	i, err := c.resolve(spec)
	if err != nil {
		return nil, err
	}
	in := c.in
	d := in.chaos[i]
	res := map[string]any{"action": action, "drive": fmt.Sprintf("node1/d%d", i+1), "endpoint": in.Drives[i]}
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
	case "corrupt":
		if count <= 0 {
			count = 10
		}
		size := in.Erasure.SetSize
		n, cerr := in.sets[i/size].CorruptDrive(ctx, i%size, count)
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

func (c chaosControl) Status(ctx context.Context) []map[string]any {
	in := c.in
	online := map[string]bool{}
	for _, ds := range in.DriveStatus(ctx) {
		online[ds.Endpoint] = ds.Online
	}
	out := make([]map[string]any, len(in.chaos))
	for i, d := range in.chaos {
		mode, delay := d.Mode()
		m := map[string]any{"drive": fmt.Sprintf("node1/d%d", i+1), "endpoint": in.Drives[i], "mode": mode, "online": online[in.Drives[i]]}
		if mode == drive.ChaosSlow {
			m["delay"] = delay.String()
		}
		out[i] = m
	}
	return out
}
