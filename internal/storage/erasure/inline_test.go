// SPDX-License-Identifier: MIT OR Apache-2.0

package erasure

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/paps-jp/pinion/internal/storage"
	"github.com/paps-jp/pinion/internal/storage/objmeta"
)

// newInlineRig is a rig with the default inline limit (32 KiB on 4 drives).
func newInlineRig(t *testing.T, n, parity int) *rig {
	t.Helper()
	r := newRig(t, n, parity)
	r.inlineMax = 0
	r.open()
	return r
}

// dataFiles counts the data (shard) files under dir.
func dataFiles(dir string) int {
	n := 0
	filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
		if err == nil && strings.HasPrefix(fi.Name(), "d-") {
			n++
		}
		return nil
	})
	return n
}

func readMetaFile(t *testing.T, r *rig, drive int, bucket, key string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(r.dirs[drive], filepath.FromSlash(objDir(bucket, key)), metaFile))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestInlineSmallObjects(t *testing.T) {
	r := newInlineRig(t, 4, 2)
	ctx := context.Background()
	r.set.MakeBucket(ctx, "b")
	if r.set.inlineMax != 32<<10 {
		t.Fatalf("default inline limit %d", r.set.inlineMax)
	}
	small := random(3000)
	oi := r.put("b", "small", small)
	if oi.Size != 3000 || oi.ETag == "" {
		t.Fatalf("put: %+v", oi)
	}
	for p := range r.dirs {
		if n := dataFiles(r.dirs[p]); n != 0 {
			t.Fatalf("drive %d has %d data files for an inline object", p, n)
		}
		if m := readMetaFile(t, r, p, "b", "small"); !strings.Contains(m, `"v":3`) || !strings.Contains(m, `"inline":`) {
			t.Fatalf("drive %d meta: %.200s", p, m)
		}
	}
	got, err := r.get("b", "small", "", 0, -1)
	if err != nil || !bytes.Equal(got, small) {
		t.Fatalf("get: %v", err)
	}
	if got, err := r.get("b", "small", "", 1000, 10); err != nil || !bytes.Equal(got, small[1000:1010]) {
		t.Fatalf("range: %v", err)
	}
	// Exactly the limit is inline; one byte more is erasure-coded.
	r.put("b", "edge", random(32<<10))
	if dataFiles(r.dirs[0]) != 0 {
		t.Fatal("an object of exactly the limit was not inline")
	}
	big := random(32<<10 + 1)
	r.put("b", "big", big)
	if dataFiles(r.dirs[0]) != 1 {
		t.Fatal("an object over the limit is not in a data file")
	}
	// No inline data; v4 for the CRC-32C shard hashes.
	if m := readMetaFile(t, r, 0, "b", "big"); !strings.Contains(m, `"v":4`) || strings.Contains(m, `"inline"`) {
		t.Fatalf("metadata of a data file: %.100s", m)
	}
	if got, err := r.get("b", "big", "", 0, -1); err != nil || !bytes.Equal(got, big) {
		t.Fatalf("get big: %v", err)
	}
	// Overwriting an erasure-coded object with a small one removes its files.
	r.put("b", "big", []byte("now small"))
	if dataFiles(r.dirs[0]) != 0 {
		t.Fatal("the replaced data file was not removed")
	}
	// Tags rewrite the metadata and keep the data.
	if err := r.set.PutObjectTags(ctx, "b", "small", "", map[string]string{"k": "v"}); err != nil {
		t.Fatal(err)
	}
	if got, err := r.get("b", "small", "", 0, -1); err != nil || !bytes.Equal(got, small) {
		t.Fatalf("get after tagging: %v", err)
	}
	// The data survives a reload and the loss of the parity count of drives.
	r.open()
	r.drives[0].off.Store(true)
	r.drives[3].off.Store(true)
	if got, err := r.get("b", "small", "", 0, -1); err != nil || !bytes.Equal(got, small) {
		t.Fatalf("get with 2 drives down: %v", err)
	}
	// Too few drives to write: a write quorum error, as for data files.
	r.drives[1].off.Store(true)
	if _, err := r.set.PutObject(ctx, "b", "new", bytes.NewReader([]byte("x")), storage.PutOptions{}); !errors.Is(err, storage.ErrWriteQuorum) {
		t.Fatalf("want write quorum error, got %v", err)
	}
}

func TestInlineVersionsAndKeyLimit(t *testing.T) {
	r := newInlineRig(t, 4, 2)
	ctx := context.Background()
	r.set.MakeBucket(ctx, "b")
	r.set.PutBucketConfig(ctx, "b", storage.BucketConfig{Versioning: storage.VersioningEnabled})
	// 40 versions of 30 KiB: the first ones are inline until the key holds
	// 1 MiB of inline data, the rest go to data files.
	var vids []string
	var bodies [][]byte
	for i := 0; i < 40; i++ {
		body := random(30 << 10)
		bodies = append(bodies, body)
		vids = append(vids, r.put("b", "k", body).VersionID)
	}
	files := dataFiles(r.dirs[0])
	if files == 0 || files == 40 {
		t.Fatalf("%d of 40 versions in data files", files)
	}
	st, err := r.set.readMeta(ctx, "b", "k")
	if err != nil {
		t.Fatal(err)
	}
	if n := objmeta.InlineBytes(st.m); n > objmeta.InlineKeyMax {
		t.Fatalf("%d bytes of inline data in one key", n)
	}
	for i, vid := range vids {
		if got, err := r.get("b", "k", vid, 0, -1); err != nil || !bytes.Equal(got, bodies[i]) {
			t.Fatalf("version %d: %v", i, err)
		}
	}
	// Deleting an inline version and an erasure-coded one.
	for _, vid := range []string{vids[0], vids[39]} {
		if _, err := r.set.DeleteObject(ctx, "b", "k", storage.DeleteOptions{VersionID: vid}); err != nil {
			t.Fatal(err)
		}
	}
	if dataFiles(r.dirs[0]) != files-1 {
		t.Fatalf("data files after deleting: %d, want %d", dataFiles(r.dirs[0]), files-1)
	}
	if got, err := r.get("b", "k", vids[1], 0, -1); err != nil || !bytes.Equal(got, bodies[1]) {
		t.Fatalf("version 1 after deleting: %v", err)
	}
}

func TestInlineHeal(t *testing.T) {
	r := newInlineRig(t, 4, 2)
	ctx := context.Background()
	r.set.MakeBucket(ctx, "b")
	data := random(5000)
	r.put("b", "k", data)
	// Drive 0 loses the key, drive 1's copy is damaged.
	os.RemoveAll(filepath.Join(r.dirs[0], "buckets"))
	p := filepath.Join(r.dirs[1], filepath.FromSlash(objDir("b", "k")), metaFile)
	raw, _ := os.ReadFile(p)
	i := bytes.Index(raw, []byte(`"inline":"`)) + 12
	raw[i] ^= 1
	os.WriteFile(p, raw, 0o644)
	if got, err := r.get("b", "k", "", 0, -1); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("get before healing: %v", err)
	}
	if c := healAll(t, r.set, storage.HealOptions{}); c[storage.HealHealed] == 0 || c[storage.HealFailed] > 0 {
		t.Fatalf("heal: %v", c)
	}
	want := readMetaFile(t, r, 2, "b", "k")
	for p := range r.dirs {
		if got := readMetaFile(t, r, p, "b", "k"); got != want {
			t.Fatalf("drive %d not healed", p)
		}
	}
	// Now any two drives are enough.
	r.drives[2].off.Store(true)
	r.drives[3].off.Store(true)
	if got, err := r.get("b", "k", "", 0, -1); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("get from the healed drives: %v", err)
	}
}

func TestInlineOff(t *testing.T) {
	r := newRig(t, 4, 2) // InlineMax -1
	r.set.MakeBucket(context.Background(), "b")
	r.put("b", "k", []byte("tiny"))
	if dataFiles(r.dirs[0]) != 1 {
		t.Fatal("inline data was not turned off")
	}
	if m := readMetaFile(t, r, 0, "b", "k"); strings.Contains(m, `"inline"`) {
		t.Fatalf("meta: %s", m)
	}
}
