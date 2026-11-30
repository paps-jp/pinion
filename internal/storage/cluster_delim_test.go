// SPDX-License-Identifier: MIT OR Apache-2.0

package storage_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/paps-jp/pinion/internal/storage"
	"github.com/paps-jp/pinion/internal/storage/disk"
	"github.com/paps-jp/pinion/internal/topology"
)

// countingSet counts the keys its ListKeys returns.
type countingSet struct {
	storage.SetBackend
	keys int
}

func (c *countingSet) ListKeys(ctx context.Context, bucket, prefix, after string, limit int, includeDeleted bool) ([]storage.ObjectInfo, error) {
	out, err := c.SetBackend.ListKeys(ctx, bucket, prefix, after, limit, includeDeleted)
	c.keys += len(out)
	return out, err
}

// A delimiter listing of folders that hold many keys fetches about one key
// per folder, not a full batch (a batch per folder read every key of a
// takeover bucket's folders from MinIO's xl.meta files).
func TestDelimiterListingFetchesFewKeys(t *testing.T) {
	ctx := context.Background()
	d := topology.Drive{Endpoint: t.TempDir()}
	topo := &topology.Cluster{DeploymentID: "test", Pools: []topology.Pool{{Sets: []topology.Set{{Drives: []topology.Drive{d}, DataShards: 1}}}}}
	ds, err := disk.Open(d.Endpoint, d, "test", disk.Options{})
	if err != nil {
		t.Fatal(err)
	}
	cs := &countingSet{SetBackend: ds}
	c := storage.NewClusterLayer(topo, []storage.SetBackend{cs})
	if err := c.MakeBucket(ctx, "bkt"); err != nil {
		t.Fatal(err)
	}
	const folders, per = 20, 300
	for f := 0; f < folders; f++ {
		for i := 0; i < per; i++ {
			if _, err := c.PutObject(ctx, "bkt", fmt.Sprintf("f%02d/%04d", f, i), strings.NewReader("x"), storage.PutOptions{}); err != nil {
				t.Fatal(err)
			}
		}
	}
	for i := 0; i < 5; i++ {
		if _, err := c.PutObject(ctx, "bkt", fmt.Sprintf("top-%d", i), strings.NewReader("x"), storage.PutOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	cs.keys = 0
	res, err := c.ListObjects(ctx, "bkt", "", "/", "", 1000)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Prefixes) != folders || len(res.Objects) != 5 || res.IsTruncated {
		t.Fatalf("got %d prefixes, %d objects, truncated %v", len(res.Prefixes), len(res.Objects), res.IsTruncated)
	}
	if cs.keys > 4*folders {
		t.Fatalf("listing %d folders fetched %d keys", folders, cs.keys)
	}
	// Paging by prefix still works.
	var got []string
	after := ""
	for {
		res, err := c.ListObjects(ctx, "bkt", "", "/", after, 3)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, res.Prefixes...)
		for _, o := range res.Objects {
			got = append(got, o.Key)
		}
		if !res.IsTruncated {
			break
		}
		after = res.NextMarker
	}
	if len(got) != folders+5 || got[0] != "f00/" || got[len(got)-1] != "top-4" {
		t.Fatalf("paged: %v", got)
	}
	// A folder of plain keys is listed in full.
	res, err = c.ListObjects(ctx, "bkt", "f03/", "/", "", 1000)
	if err != nil || len(res.Objects) != per {
		t.Fatalf("folder: %d objects, %v", len(res.Objects), err)
	}
	vr, err := c.ListObjectVersions(ctx, "bkt", "", "/", "", "", 1000)
	if err != nil || len(vr.Prefixes) != folders || len(vr.Versions) != 5 {
		t.Fatalf("versions: %d prefixes, %d versions, %v", len(vr.Prefixes), len(vr.Versions), err)
	}
}
