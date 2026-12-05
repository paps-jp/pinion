// SPDX-License-Identifier: MIT OR Apache-2.0

package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/paps-jp/pinion/internal/clusterdir"
	"github.com/paps-jp/pinion/internal/storage/drive"
	"github.com/paps-jp/pinion/internal/storage/erasure"
)

// clusterConvert makes a cluster whose first node is this server, with the
// drives it runs with (`pinion cluster init --advertise URL DIR...`). The
// drives are only read: their data, formats and bucket settings stay as they
// are, and the server's users, KMS keys, replication targets and approvals
// move into the cluster metadata when it starts as a cluster node.
func (a *App) clusterConvert(d clusterdir.Dir, advertise string, dirs []string) error {
	base, err := clusterdir.NodeBase(advertise)
	if err != nil {
		return usagef("--advertise: %v", err)
	}
	var paths []string
	var drives []drive.Drive
	for _, p := range dirs {
		if strings.Contains(p, "://") {
			return usagef("give either the endpoints of a new cluster (https://node{1...4}:9000/data{1...4}) or this server's drives (/data{1...4}), not both")
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			return err
		}
		if st, err := os.Stat(abs); err != nil || !st.IsDir() {
			return fmt.Errorf("%s: not a directory; give the drives this server runs with", p)
		}
		l, err := drive.NewLocal(abs, false)
		if err != nil {
			return err
		}
		paths = append(paths, abs)
		drives = append(drives, l)
	}
	in, err := erasure.InspectDrives(a.Ctx, drives)
	switch {
	case errors.Is(err, erasure.ErrSingleDrive):
		return fmt.Errorf("%v.\nA server with one drive keeps every object as a whole file, which a cluster cannot use as a pool. "+
			"Create a cluster on the new machines and copy the data with `pinion migrate` (see \"Turn a single server into a cluster\" in the distributed deployment guide)", err)
	case err != nil:
		return err
	case len(paths) < 2:
		return fmt.Errorf("a cluster node needs at least 2 drives (erasure coding); %s is one", paths[0])
	}
	pool := make([]string, len(paths))
	for i, p := range paths {
		u := filepath.ToSlash(p)
		if !strings.HasPrefix(u, "/") {
			u = "/" + u // C:/data -> /C:/data
		}
		pool[i] = base + u
	}
	var groups []int
	if len(in.Groups) > 1 {
		groups = in.Groups
	}
	tok, err := clusterdir.InitWith(d, advertise, pool, clusterdir.InitOptions{Groups: groups, LocalDrives: paths})
	if err != nil {
		return err
	}
	c, _ := d.Load()
	buckets := 0
	if ents, err := os.ReadDir(filepath.Join(paths[0], "buckets")); err == nil {
		for _, e := range ents {
			if strings.HasPrefix(e.Name(), "bkt-") {
				buckets++
			}
		}
	}
	what := "with empty drives"
	if !in.Empty {
		what = fmt.Sprintf("%d drives, %d pool(s), %d bucket(s)", len(paths), len(in.Groups), buckets)
	}
	a.emit(map[string]any{"clusterId": c.ClusterID, "dir": d.Path, "self": base, "pool": pool, "groups": in.Groups,
		"buckets": buckets, "token": tok, "ca": d.CAFile(), "converted": true},
		fmt.Sprintf("This server (%s) is now node 1 of cluster %s, as %s.\n"+
			"Its data stays on its drives. Its users, KMS keys and replication targets move into the cluster metadata when it starts.\n\n"+
			"1. Restart the server:  pinion server   (the same drive arguments work too)\n"+
			"   S3 is then served over HTTPS with the cluster certificate (unless the server has its own certificate):\n"+
			"   point the applications to %s and have them trust %s.\n"+
			"2. Add machines:        pinion cluster add local --nodes N\n"+
			"   and run the line it prints on each new machine.",
			what, c.ClusterID, base, base, d.CAFile()))
	return nil
}
