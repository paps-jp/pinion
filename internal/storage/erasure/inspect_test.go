// SPDX-License-Identifier: MIT OR Apache-2.0

package erasure

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/paps-jp/pinion/internal/storage/drive"
	"github.com/paps-jp/pinion/internal/topology"
)

func TestInspectDrives(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	open := func(names ...string) []drive.Drive {
		t.Helper()
		var ds []drive.Drive
		for _, n := range names {
			l, err := drive.NewLocal(filepath.Join(base, n), false)
			if err != nil {
				t.Fatal(err)
			}
			ds = append(ds, l)
		}
		return ds
	}
	names := func(prefix string, n int) []string {
		var out []string
		for i := 1; i <= n; i++ {
			out = append(out, fmt.Sprintf("%s%d", prefix, i))
		}
		return out
	}

	// Empty drives: a new deployment.
	if in, err := InspectDrives(ctx, open(names("e", 4)...)); err != nil || !in.Empty {
		t.Fatalf("empty: %+v %v", in, err)
	}

	// One pool of 4 drives.
	p0 := names("a", 4)
	pf, err := LoadPool(ctx, open(p0...), 4, 2)
	if err != nil {
		t.Fatal(err)
	}
	in, err := InspectDrives(ctx, open(p0...))
	if err != nil || in.Empty || in.DeploymentID != pf.DeploymentID || fmt.Sprint(in.Groups) != "[4]" || fmt.Sprint(in.PoolIndex) != "[0]" {
		t.Fatalf("one pool: %+v %v", in, err)
	}
	// Another order is refused, as the server refuses it.
	if _, err := InspectDrives(ctx, open("a2", "a1", "a3", "a4")); err == nil || !strings.Contains(err.Error(), "order") {
		t.Fatalf("order: %v", err)
	}
	// A missing drive of the pool.
	if _, err := InspectDrives(ctx, open("a1", "a2", "a3")); err == nil {
		t.Fatal("three of four drives accepted")
	}
	// Empty and formatted drives mixed.
	if _, err := InspectDrives(ctx, open("a1", "a2", "a3", "a4", "e1", "e2", "e3", "e4")); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Fatalf("mixed: %v", err)
	}

	// A second pool, as `pinion admin pool add` makes it.
	p1 := names("b", 2)
	if _, err := LoadPoolOptions(ctx, open(p1...), 2, 1, PoolOptions{CanFormat: true, Pool: 1, DeploymentID: pf.DeploymentID, Version: formatPools}); err != nil {
		t.Fatal(err)
	}
	all := open(append(append([]string{}, p0...), p1...)...)
	reg := &Registry{DeploymentID: pf.DeploymentID, Pools: []PoolEntry{
		{Index: 0, Anchor: pf.Layout.Sets[0][0], Drives: 4, SetSize: 4, Parity: 2, State: PoolActive},
		{Index: 1, Drives: 2, SetSize: 2, Parity: 1, State: PoolActive},
	}}
	if err := WriteRegistry(ctx, all, reg); err != nil {
		t.Fatal(err)
	}
	if in, err := InspectDrives(ctx, all); err != nil || fmt.Sprint(in.Groups) != "[4 2]" || fmt.Sprint(in.PoolIndex) != "[0 1]" {
		t.Fatalf("two pools: %+v %v", in, err)
	}
	// Leaving out a pool that holds data is refused.
	if _, err := InspectDrives(ctx, open(p0...)); err == nil || !strings.Contains(err.Error(), "pool 1 is missing") {
		t.Fatalf("missing pool: %v", err)
	}

	// Another deployment.
	other := names("o", 2)
	if _, err := LoadPool(ctx, open(other...), 2, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := InspectDrives(ctx, open(append(append([]string{}, p0...), other...)...)); err == nil || !strings.Contains(err.Error(), "deployment") {
		t.Fatalf("other deployment: %v", err)
	}

	// A single-drive deployment (the disk backend writes a format without
	// an erasure layout).
	single := filepath.Join(base, "single")
	if err := os.MkdirAll(filepath.Join(single, ".pinion.sys"), 0o755); err != nil {
		t.Fatal(err)
	}
	f := fmt.Sprintf(`{"format":"pinion","version":2,"deploymentId":%q,"driveId":%q}`, topology.NewID(), topology.NewID())
	if err := os.WriteFile(filepath.Join(single, ".pinion.sys", "format.json"), []byte(f), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := InspectDrives(ctx, open("single")); !errors.Is(err, ErrSingleDrive) {
		t.Fatalf("single drive: %v", err)
	}
}
