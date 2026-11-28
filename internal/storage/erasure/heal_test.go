// SPDX-License-Identifier: MIT OR Apache-2.0

package erasure

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/paps-jp/pinion/internal/storage"
)

func healAll(t *testing.T, s *Set, o storage.HealOptions) map[string]int {
	t.Helper()
	counts := map[string]int{}
	if err := s.Heal(context.Background(), o, func(it storage.HealItem) { counts[it.State]++ }); err != nil {
		t.Fatal(err)
	}
	return counts
}

func corruptShards(t *testing.T, dir string) int {
	n := 0
	filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
		if err == nil && strings.HasPrefix(fi.Name(), "d-") {
			b, _ := os.ReadFile(p)
			b[len(b)-1] ^= 1
			os.WriteFile(p, b, 0o644)
			n++
		}
		return nil
	})
	return n
}

func TestHealRepairsWipedAndCorruptDrives(t *testing.T) {
	r := newRig(t, 4, 2)
	ctx := context.Background()
	r.set.MakeBucket(ctx, "b")
	r.set.PutBucketConfig(ctx, "b", storage.BucketConfig{Versioning: storage.VersioningEnabled})
	data := map[string][]byte{}
	for i, size := range []int{1, 1500, 4321} {
		key := "k" + string(rune('0'+i))
		data[key] = random(size)
		r.put("b", key, data[key])
	}
	r.put("b", "k1", []byte("second version"))

	// Drive 0 loses its bucket directory; drive 1 suffers bitrot.
	os.RemoveAll(filepath.Join(r.dirs[0], "buckets"))
	if corruptShards(t, r.dirs[1]) == 0 {
		t.Fatal("no shard files found")
	}
	// A normal (shallow) dry run sees the wiped drive, a deep one also the bitrot.
	if c := healAll(t, r.set, storage.HealOptions{DryRun: true}); c[storage.HealDamaged] < 4 {
		t.Fatalf("dry run: %v", c)
	}
	// Heal (deep) repairs everything.
	if c := healAll(t, r.set, storage.HealOptions{Deep: true}); c[storage.HealHealed] < 3 || c[storage.HealFailed] > 0 {
		t.Fatalf("heal: %v", c)
	}
	if c := healAll(t, r.set, storage.HealOptions{Deep: true, DryRun: true}); c[storage.HealDamaged] > 0 || c[storage.HealOK] != 3 {
		t.Fatalf("verify after heal: %v", c)
	}
	// The healed drives now carry the data: read with the other two down.
	r.drives[2].off.Store(true)
	r.drives[3].off.Store(true)
	for key, want := range data {
		if key == "k1" {
			want = []byte("second version")
		}
		got, err := r.get("b", key, "", 0, -1)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("%s from healed drives: %v", key, err)
		}
	}
	vs, err := r.set.ListVersions(ctx, "b", "k1")
	if err != nil || len(vs) != 2 {
		t.Fatalf("versions from healed drives: %d %v", len(vs), err)
	}
	got, err := r.get("b", "k1", vs[1].VersionID, 0, -1)
	if err != nil || !bytes.Equal(got, data["k1"]) {
		t.Fatalf("old version from healed drives: %v", err)
	}
}

func TestHealRemovesDangling(t *testing.T) {
	r := newRig(t, 4, 2)
	ctx := context.Background()
	r.set.MakeBucket(ctx, "b")
	r.put("b", "keep", []byte("x"))
	// A write that reached a single drive (crash before quorum).
	dir := objDir("b", "ghost")
	raw := []byte(`{"v":2,"key":"ghost","versions":[{"vid":"null","size":1,"mtime":"2026-11-28T00:00:00Z","parts":[{"n":1,"size":1,"etag":"x","file":"d-1"}],"ec":{"k":2,"m":2,"bs":1000,"dist":[0,1,2,3]}}]}`)
	if err := r.drives[0].WriteFile(ctx, dir+"/meta.json", raw); err != nil {
		t.Fatal(err)
	}
	c := healAll(t, r.set, storage.HealOptions{})
	if c[storage.HealRemoved] != 1 {
		t.Fatalf("heal: %v", c)
	}
	if _, err := os.Stat(filepath.Join(r.dirs[0], filepath.FromSlash(dir))); !os.IsNotExist(err) {
		t.Fatalf("dangling directory still there: %v", err)
	}
	if _, err := r.get("b", "keep", "", 0, -1); err != nil {
		t.Fatal(err)
	}
}

func TestPartialWriteIsQueuedAndHealed(t *testing.T) {
	r := newRig(t, 4, 1) // k=3, write quorum 3: one drive may be down
	ctx := context.Background()
	r.set.MakeBucket(ctx, "b")
	r.drives[3].off.Store(true)
	data := random(2500)
	r.put("b", "k", data)
	if st := r.set.HealStats(); st.Queued != 1 {
		t.Fatalf("queued: %+v", st)
	}
	r.drives[3].off.Store(false)
	r.set.drainQueue(ctx)
	if st := r.set.HealStats(); st.Queued != 0 || st.Healed != 1 {
		t.Fatalf("after drain: %+v", st)
	}
	// Drive 3 now holds a full copy of its shard.
	r.drives[0].off.Store(true)
	got, err := r.get("b", "k", "", 0, -1)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("read using the healed drive: %v", err)
	}
}

func TestCorruptDrive(t *testing.T) {
	r := newRig(t, 4, 2)
	ctx := context.Background()
	r.set.MakeBucket(ctx, "b")
	r.put("b", "a", random(3000))
	r.put("b", "c", random(3000))
	n, err := r.set.CorruptDrive(ctx, 2, 10)
	if err != nil || n != 2 {
		t.Fatalf("corrupt: %d %v", n, err)
	}
	if c := healAll(t, r.set, storage.HealOptions{Deep: true, DryRun: true}); c[storage.HealDamaged] != 2 {
		t.Fatalf("verify: %v", c)
	}
}
