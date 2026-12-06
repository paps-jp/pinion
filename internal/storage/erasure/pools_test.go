// SPDX-License-Identifier: MIT OR Apache-2.0

package erasure

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/paps-jp/pinion/internal/storage"
	"github.com/paps-jp/pinion/internal/storage/drive"
	"github.com/paps-jp/pinion/internal/topology"
)

// sameFree reports the same free space on every drive, so that placement
// by free space does not depend on the disk the tests run on.
type sameFree struct{ drive.Drive }

func (d sameFree) Info(ctx context.Context) (drive.Info, error) {
	info, err := d.Drive.Info(ctx)
	if err == nil {
		info.Total, info.Free = 1<<40, 1<<39
	}
	return info, err
}

func (d sameFree) SetIdentity(path, id string) {
	if i, ok := d.Drive.(interface{ SetIdentity(path, id string) }); ok {
		i.SetIdentity(path, id)
	}
}

// twoPools builds a cluster layer of two pools of one 4-drive set each,
// with the same free space.
func twoPools(t *testing.T) (*storage.ClusterLayer, [2]*Set) {
	t.Helper()
	ctx := context.Background()
	base := t.TempDir()
	var sets [2]*Set
	var eps []string
	dep := topology.NewID()
	for p := 0; p < 2; p++ {
		var ds []drive.Drive
		for i := 0; i < 4; i++ {
			dir := filepath.Join(base, fmt.Sprintf("p%dd%d", p, i))
			l, err := drive.NewLocal(dir, false)
			if err != nil {
				t.Fatal(err)
			}
			ds = append(ds, sameFree{l})
			eps = append(eps, dir)
		}
		if _, err := LoadPoolOptions(ctx, ds, 4, 2, PoolOptions{CanFormat: true, Pool: p, DeploymentID: dep, Version: FormatPools}); err != nil {
			t.Fatal(err)
		}
		s, err := Open(ctx, p, ds, Options{Parity: 2, BlockSize: 1000})
		if err != nil {
			t.Fatal(err)
		}
		sets[p] = s
	}
	topo := topology.NewPools(eps, []topology.PoolSpec{{Drives: 4, SetSize: 4, Parity: 2}, {Drives: 4, SetSize: 4, Parity: 2}}, dep)
	return storage.NewClusterLayer(topo, []storage.SetBackend{sets[0], sets[1]}), sets
}

func readAll(t *testing.T, c *storage.ClusterLayer, bucket, key, vid string) []byte {
	t.Helper()
	o, err := c.OpenObject(context.Background(), bucket, key, vid)
	if err != nil {
		t.Fatalf("open %s %s: %v", key, vid, err)
	}
	defer o.Close()
	r, err := o.Reader(0, o.Info().Stored())
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestPoolsPlacementAndDrain(t *testing.T) {
	ctx := context.Background()
	c, sets := twoPools(t)
	if err := c.MakeBucket(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	if err := c.UpdateBucketConfig(ctx, "b", func(cfg *storage.BucketConfig) error {
		cfg.Versioning = storage.VersioningEnabled
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	put := func(key, body string, o storage.PutOptions) storage.ObjectInfo {
		t.Helper()
		oi, err := c.PutObject(ctx, "b", key, bytes.NewReader([]byte(body)), o)
		if err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
		return oi
	}
	// Keys spread over both pools, each in exactly one.
	in := [2]int{}
	for i := 0; i < 40; i++ {
		k := fmt.Sprintf("k%02d", i)
		put(k, "v1-"+k, storage.PutOptions{})
		a, b := sets[0].Contains("b", k), sets[1].Contains("b", k)
		if a == b {
			t.Fatalf("%s: in pool 0 %v, pool 1 %v", k, a, b)
		}
		if a {
			in[0]++
		} else {
			in[1]++
		}
	}
	if in[0] == 0 || in[1] == 0 {
		var free []string
		for p, s := range sets {
			for _, d := range s.drives {
				_, err := d.Info(ctx)
				free = append(free, fmt.Sprintf("pool %d %s: %v", p, d, err))
			}
			free = append(free, fmt.Sprintf("pool %d: %d bytes free", p, s.FreeBytes(ctx)))
		}
		t.Fatalf("all keys in one pool: %v\n%s", in, strings.Join(free, "\n"))
	}
	// A new version stays with the key.
	var k0 string
	for i := 0; i < 40; i++ {
		if k := fmt.Sprintf("k%02d", i); sets[0].Contains("b", k) {
			k0 = k
			break
		}
	}
	first, _ := c.StatObject(ctx, "b", k0, "")
	put(k0, "v2-"+k0, storage.PutOptions{})
	if sets[1].Contains("b", k0) {
		t.Fatal("the new version went to the other pool")
	}
	// Object Lock and a delete marker on pool-0 keys.
	var locked, gone string
	for i := 0; i < 40 && (locked == "" || gone == ""); i++ {
		k := fmt.Sprintf("k%02d", i)
		if k == k0 || !sets[0].Contains("b", k) {
			continue
		}
		if locked == "" {
			locked = k
		} else {
			gone = k
		}
	}
	until := time.Now().Add(24 * time.Hour).UTC().Truncate(time.Second)
	if err := c.PutObjectLock(ctx, "b", locked, "", storage.LockUpdate{Retention: &storage.Retention{Mode: storage.LockGovernance, Until: until}, SetRetention: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.DeleteObject(ctx, "b", gone, storage.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	before := map[string][]storage.ObjectInfo{}
	for i := 0; i < 40; i++ {
		k := fmt.Sprintf("k%02d", i)
		vs, err := c.ListVersions(ctx, "b", k)
		if err != nil {
			t.Fatal(err)
		}
		before[k] = vs
	}
	// A multipart upload on pool 0, completed while draining.
	up, err := c.NewMultipartUpload(ctx, "b", k0+"-mp", storage.PutOptions{})
	if err != nil {
		t.Fatal(err)
	}
	upPool := 0
	if _, err := sets[1].GetUpload(ctx, "b", k0+"-mp", up.UploadID); err == nil {
		upPool = 1
	}

	// Decommission pool 0: writes to its keys move them first.
	c.SetDraining(0, true)
	put(k0, "v3-"+k0, storage.PutOptions{})
	if sets[0].Contains("b", k0) || !sets[1].Contains("b", k0) {
		t.Fatal("writing to a key of a draining pool did not move it")
	}
	if vs, _ := c.ListVersions(ctx, "b", k0); len(vs) != 3 || vs[2].VersionID != first.VersionID {
		t.Fatalf("versions after the move: %+v", vs)
	}
	p, err := c.PutObjectPart(ctx, "b", k0+"-mp", up.UploadID, 1, bytes.NewReader([]byte("multipart")), storage.PartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.CompleteMultipartUpload(ctx, "b", k0+"-mp", up.UploadID, []storage.CompletePart{{Number: 1, ETag: p.ETag}}, storage.PutOptions{}); err != nil {
		t.Fatal(err)
	}
	_ = upPool

	var reports int
	dctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	pr, err := c.DrainPool(dctx, 0, storage.DrainProgress{}, func(storage.DrainProgress) error { reports++; return nil })
	if err != nil {
		t.Fatalf("drain: %v (%+v)", err, pr)
	}
	if pr.Failed != 0 || pr.Moved == 0 || reports == 0 {
		t.Fatalf("drain progress: %+v", pr)
	}
	if keys, _ := sets[0].ListKeys(ctx, "b", "", "", 100, true); len(keys) != 0 {
		t.Fatalf("pool 0 still holds %d keys", len(keys))
	}
	// Every version is unchanged, with its data.
	for k, want := range before {
		got, err := c.ListVersions(ctx, "b", k)
		if err != nil {
			t.Fatal(err)
		}
		if k == k0 {
			got = got[1:] // v3 was added
		}
		if len(got) != len(want) {
			t.Fatalf("%s: %d versions, want %d", k, len(got), len(want))
		}
		for i := range want {
			g, w := got[i], want[i]
			if g.VersionID != w.VersionID || g.ETag != w.ETag || !g.ModTime.Equal(w.ModTime) || g.DeleteMarker != w.DeleteMarker || g.Size != w.Size {
				t.Fatalf("%s version %d: %+v, want %+v", k, i, g, w)
			}
			if !w.DeleteMarker {
				if body := readAll(t, c, "b", k, w.VersionID); len(body) != int(w.Size) || string(body[:3]) != "v"+string(body[1])+"-" {
					t.Fatalf("%s %s: %q", k, w.VersionID, body)
				}
			}
		}
	}
	oi, err := c.StatObject(ctx, "b", locked, "")
	if err != nil || oi.Retention == nil || !oi.Retention.Until.Equal(until) {
		t.Fatalf("retention after the move: %v %+v", err, oi.Retention)
	}
	if _, err := c.DeleteObject(ctx, "b", locked, storage.DeleteOptions{VersionID: oi.VersionID}); err == nil {
		t.Fatal("the moved version lost its Object Lock")
	}
	if body := readAll(t, c, "b", k0+"-mp", ""); string(body) != "multipart" {
		t.Fatalf("multipart: %q", body)
	}
	// New keys go to the active pool only.
	put("new", "fresh", storage.PutOptions{})
	if !sets[1].Contains("b", "new") {
		t.Fatal("a new key went to the draining pool")
	}
}

func TestPoolsListingDedup(t *testing.T) {
	ctx := context.Background()
	c, sets := twoPools(t)
	if err := c.MakeBucket(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	// The same key in both pools (an interrupted move).
	for _, s := range sets {
		if _, err := s.PutObject(ctx, "b", "dup", bytes.NewReader([]byte("x")), storage.PutOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := c.PutObject(ctx, "b", "other", bytes.NewReader([]byte("y")), storage.PutOptions{}); err != nil {
		t.Fatal(err)
	}
	res, err := c.ListObjects(ctx, "b", "", "", "", 100)
	if err != nil || len(res.Objects) != 2 || res.Objects[0].Key != "dup" || res.Objects[1].Key != "other" {
		t.Fatalf("list: %v %+v", err, res.Objects)
	}
	vr, err := c.ListObjectVersions(ctx, "b", "", "", "", "", 100)
	if err != nil || len(vr.Versions) != 2 {
		t.Fatalf("versions: %v %+v", err, vr.Versions)
	}
	// A drain removes the leftover copy instead of moving it.
	c.SetDraining(0, true)
	if _, err := c.DrainPool(ctx, 0, storage.DrainProgress{}, func(storage.DrainProgress) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if sets[0].Contains("b", "dup") || !sets[1].Contains("b", "dup") {
		t.Fatal("the duplicate was not resolved")
	}
}

// A move off a draining pool stops after its copy, leaving the key in both
// pools. Canceling the decommission settles such keys first, so that reads
// do not switch to the copy in the pool once it takes data again. Copies
// that differ (as a server without the settling check could leave) are not
// guessed at: the cancel is refused and both stay.
func TestCanceledDecommissionSettles(t *testing.T) {
	ctx := context.Background()
	c, sets := twoPools(t)
	if err := c.MakeBucket(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	if err := c.UpdateBucketConfig(ctx, "b", func(cfg *storage.BucketConfig) error {
		cfg.Versioning = storage.VersioningEnabled
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	firsts := map[string]string{}
	for _, key := range []string{"same", "differ"} {
		for _, body := range []string{"v1", "v2"} {
			info, err := sets[0].PutObject(ctx, "b", key, bytes.NewReader([]byte(body)), storage.PutOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if firsts[key] == "" {
				firsts[key] = info.VersionID
			}
		}
	}
	c.SetDraining(0, true)
	// A write moves each key off the draining pool; the move stops after
	// the copy, as a crash would.
	stop := fmt.Errorf("stopped after the copy")
	for _, key := range []string{"same", "differ"} {
		testAfterCopy = func() error { return stop }
		_, err := c.PutObject(ctx, "b", key, bytes.NewReader([]byte("v3")), storage.PutOptions{})
		testAfterCopy = nil
		if err == nil || !strings.Contains(err.Error(), stop.Error()) {
			t.Fatalf("interrupted move of %s: %v", key, err)
		}
	}
	// A server without the settling check deleted a version of "differ"
	// from the copy reads use (the pool taking data).
	if _, err := sets[1].DeleteObject(ctx, "b", "differ", storage.DeleteOptions{VersionID: firsts["differ"]}); err != nil {
		t.Fatal(err)
	}
	count := func(key string) int {
		vs, err := c.ListVersions(ctx, "b", key)
		if err != nil {
			t.Fatal(err)
		}
		return len(vs)
	}
	// "same" is settled: its copy in the draining pool goes. "differ" is
	// not guessed at, and the cancel is refused.
	n, err := c.SettlePool(ctx, 0)
	if n != 1 || err == nil || !strings.Contains(err.Error(), "b/differ") {
		t.Fatalf("settle: %d %v", n, err)
	}
	if sets[0].Contains("b", "same") || count("same") != 2 {
		t.Fatalf("same: in pool 0 %v, %d versions", sets[0].Contains("b", "same"), count("same"))
	}
	if !sets[0].Contains("b", "differ") || !sets[1].Contains("b", "differ") {
		t.Fatal("a differing copy was removed")
	}
	// While the pool drains, reads keep the copy they used.
	if vs, _ := c.ListVersions(ctx, "b", "differ"); len(vs) != 1 || vs[0].VersionID == firsts["differ"] {
		t.Fatalf("differ while draining: %+v", vs)
	}
}

// Writers keep changing keys while the pool drains: no write is lost and
// no key stays behind.
func TestPoolsDrainUnderWrites(t *testing.T) {
	ctx := context.Background()
	c, sets := twoPools(t)
	if err := c.MakeBucket(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	if err := c.UpdateBucketConfig(ctx, "b", func(cfg *storage.BucketConfig) error {
		cfg.Versioning = storage.VersioningEnabled
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	const keys, writers, rounds = 60, 4, 15
	for i := 0; i < keys; i++ {
		if _, err := c.PutObject(ctx, "b", fmt.Sprintf("k%02d", i), bytes.NewReader([]byte("0")), storage.PutOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	c.SetDraining(0, true)
	done := make(chan error, writers)
	for w := 0; w < writers; w++ {
		go func(w int) {
			for r := 1; r <= rounds; r++ {
				for i := w; i < keys; i += writers {
					if _, err := c.PutObject(ctx, "b", fmt.Sprintf("k%02d", i), bytes.NewReader([]byte(fmt.Sprint(r))), storage.PutOptions{}); err != nil {
						done <- err
						return
					}
				}
			}
			done <- nil
		}(w)
	}
	dctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	if _, err := c.DrainPool(dctx, 0, storage.DrainProgress{}, func(storage.DrainProgress) error { return nil }); err != nil {
		t.Fatal(err)
	}
	for w := 0; w < writers; w++ {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < keys; i++ {
		k := fmt.Sprintf("k%02d", i)
		if sets[0].Contains("b", k) {
			t.Fatalf("%s is still on the drained pool", k)
		}
		vs, err := c.ListVersions(ctx, "b", k)
		if err != nil || len(vs) != rounds+1 {
			t.Fatalf("%s: %d versions (%v), want %d", k, len(vs), err, rounds+1)
		}
		if got := readAll(t, c, "b", k, ""); string(got) != fmt.Sprint(rounds) {
			t.Fatalf("%s: latest %q", k, got)
		}
	}
}
