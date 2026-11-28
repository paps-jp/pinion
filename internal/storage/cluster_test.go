// SPDX-License-Identifier: MIT OR Apache-2.0

package storage_test

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/paps-jp/pinion/internal/storage"
	"github.com/paps-jp/pinion/internal/storage/disk"
	"github.com/paps-jp/pinion/internal/topology"
)

// newCluster builds a 1-pool cluster with n single-drive sets. This is the
// multi-set layout planned for P2, run with P0 backends, to exercise
// placement and cross-set listing today.
func newCluster(t *testing.T, n int) *storage.ClusterLayer {
	topo := &topology.Cluster{DeploymentID: "test", Pools: []topology.Pool{{}}}
	var sets []storage.SetBackend
	for i := 0; i < n; i++ {
		d := topology.Drive{Set: i, Endpoint: t.TempDir()}
		topo.Pools[0].Sets = append(topo.Pools[0].Sets, topology.Set{Index: i, Drives: []topology.Drive{d}, DataShards: 1})
		s, err := disk.Open(d.Endpoint, d, "test", disk.Options{})
		if err != nil {
			t.Fatal(err)
		}
		sets = append(sets, s)
	}
	return storage.NewClusterLayer(topo, sets)
}

func TestMultiSetListing(t *testing.T) {
	ctx := context.Background()
	c := newCluster(t, 4)
	if err := c.MakeBucket(ctx, "bkt"); err != nil {
		t.Fatal(err)
	}
	var all []string
	for i := 0; i < 200; i++ {
		k := fmt.Sprintf("p%d/obj-%03d", i%7, i)
		all = append(all, k)
		if _, err := c.PutObject(ctx, "bkt", k, strings.NewReader("x"), storage.PutOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	sort.Strings(all)
	used := map[int]bool{}
	for _, k := range all {
		_, s := c.Topology().Locate("bkt", k)
		used[s] = true
	}
	if len(used) != 4 {
		t.Fatalf("placement used %d of 4 sets", len(used))
	}
	// Paged listing returns every key exactly once, in order.
	var got []string
	after := ""
	for {
		res, err := c.ListObjects(ctx, "bkt", "", "", after, 13)
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range res.Objects {
			got = append(got, o.Key)
		}
		if !res.IsTruncated {
			break
		}
		after = res.NextMarker
	}
	if strings.Join(got, ",") != strings.Join(all, ",") {
		t.Fatalf("paged listing mismatch: got %d keys", len(got))
	}
	res, err := c.ListObjects(ctx, "bkt", "", "/", "", 1000)
	if err != nil || len(res.Prefixes) != 7 || len(res.Objects) != 0 {
		t.Fatalf("delimiter: %v %v", res.Prefixes, err)
	}
	if err := c.DeleteBucket(ctx, "bkt"); err != storage.ErrBucketNotEmpty {
		t.Fatalf("delete non-empty: %v", err)
	}
	for _, k := range all {
		if _, err := c.DeleteObject(ctx, "bkt", k, storage.DeleteOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.DeleteBucket(ctx, "bkt"); err != nil {
		t.Fatal(err)
	}
}
