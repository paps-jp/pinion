// SPDX-License-Identifier: MIT OR Apache-2.0

package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/paps-jp/pinion/internal/clusterdir"
	"github.com/paps-jp/pinion/internal/storage/drive"
	"github.com/paps-jp/pinion/internal/storage/erasure"
)

func TestClusterInitConvertsServer(t *testing.T) {
	base := t.TempDir()
	env := testEnv{vars: map[string]string{"PINION_CONFIG_DIR": t.TempDir()}}
	var dirs []string
	var drives []drive.Drive
	for i := 1; i <= 4; i++ {
		d := filepath.Join(base, fmt.Sprintf("data%d", i))
		l, err := drive.NewLocal(d, false)
		if err != nil {
			t.Fatal(err)
		}
		dirs, drives = append(dirs, d), append(drives, l)
	}
	if _, err := erasure.LoadPool(context.Background(), drives, 4, 2); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dirs[0], "buckets", "bkt-photos"), 0o755); err != nil {
		t.Fatal(err)
	}
	cdir := filepath.Join(t.TempDir(), "cluster")
	pattern := filepath.Join(base, "data{1...4}")
	code, out, errs := run(t, env, "cluster", "init", "--cluster-dir", cdir, "--advertise", "https://node1:9000", pattern)
	if code != 0 {
		t.Fatalf("cluster init: %s", errs)
	}
	for _, want := range []string{"4 drives, 1 pool(s), 1 bucket(s)", "node 1 of cluster", "https://node1:9000", "ca.crt", "pinion cluster add local --nodes N"} {
		if !strings.Contains(out, want) {
			t.Fatalf("output lacks %q:\n%s", want, out)
		}
	}
	c, err := clusterdir.Dir{Path: cdir}.Load()
	if err != nil {
		t.Fatal(err)
	}
	if !c.Converted || len(c.Pool) != 4 || !strings.HasPrefix(c.Pool[0], "https://node1:9000/") || len(c.Groups) != 0 || len(c.LocalDrives) != 4 {
		t.Fatalf("cluster.json: %+v", c)
	}
	if !strings.HasSuffix(c.Pool[3], filepath.ToSlash(dirs[3])) {
		t.Fatalf("endpoint %s is not drive %s", c.Pool[3], dirs[3])
	}
	// The arguments the server ran with stand for the cluster's list; others
	// do not.
	if !sameDrives([]string{pattern}, c.LocalDrives) || !sameDrives(dirs, c.LocalDrives) {
		t.Fatal("the server's own drive arguments are not recognized")
	}
	if sameDrives(dirs[:3], c.LocalDrives) || sameDrives([]string{dirs[1], dirs[0], dirs[2], dirs[3]}, c.LocalDrives) {
		t.Fatal("other drive arguments are taken for the server's")
	}

	// A second init is refused (the cluster directory exists).
	if code, _, _ := run(t, env, "cluster", "init", "--cluster-dir", cdir, "--advertise", "https://node1:9000", pattern); code == 0 {
		t.Fatal("a second init succeeded")
	}
	// A single-drive server cannot be converted; the message says what to
	// do instead.
	single := filepath.Join(base, "single")
	if err := os.MkdirAll(filepath.Join(single, ".pinion.sys"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(single, ".pinion.sys", "format.json"), []byte(`{"format":"pinion","version":2,"deploymentId":"d","driveId":"x"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, errs = run(t, env, "cluster", "init", "--cluster-dir", filepath.Join(t.TempDir(), "c2"), "--advertise", "https://node1:9000", single)
	if code == 0 || !strings.Contains(errs, "pinion migrate") {
		t.Fatalf("single drive: %d %s", code, errs)
	}
	// Endpoints and paths are not mixed.
	code, _, errs = run(t, env, "cluster", "init", "--cluster-dir", filepath.Join(t.TempDir(), "c3"), "--advertise", "https://node1:9000", dirs[0], "https://node2:9000/data")
	if code == 0 || !strings.Contains(errs, "not both") {
		t.Fatalf("mixed: %d %s", code, errs)
	}
}
