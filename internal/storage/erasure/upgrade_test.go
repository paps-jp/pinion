// SPDX-License-Identifier: MIT OR Apache-2.0

package erasure

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/paps-jp/pinion/internal/storage"
)

// These tests cover what a node must leave alone while the nodes of a
// cluster restart one by one, possibly running different versions.

func exists(t *testing.T, root, p string) bool {
	t.Helper()
	_, err := os.Stat(filepath.Join(root, filepath.FromSlash(p)))
	return err == nil
}

func writeAt(t *testing.T, root, p string, data []byte, mtime time.Time) {
	t.Helper()
	a := filepath.Join(root, filepath.FromSlash(p))
	if err := os.MkdirAll(filepath.Dir(a), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(a, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(a, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

func TestHealKeepsMetadataItCannotRead(t *testing.T) {
	r := newRig(t, 4, 2)
	ctx := context.Background()
	r.set.MakeBucket(ctx, "b")
	newer := []byte(`{"v":99,"key":"future","versions":[]}`)
	// On every drive, and on a single drive (the others not written yet).
	for _, key := range []string{"future", "future-partial"} {
		dir := objDir("b", key)
		for i := range r.dirs {
			if key == "future-partial" && i > 0 {
				break
			}
			if err := r.drives[i].WriteFile(ctx, dir+"/meta.json", newer); err != nil {
				t.Fatal(err)
			}
			writeAt(t, r.dirs[i], dir+"/d-1", []byte("shard"), time.Now().Add(-2*time.Hour))
		}
	}
	c := healAll(t, r.set, storage.HealOptions{})
	if c[storage.HealRemoved] != 0 || c[storage.HealFailed] != 2 {
		t.Fatalf("heal: %v", c)
	}
	for _, key := range []string{"future", "future-partial"} {
		dir := objDir("b", key)
		if !exists(t, r.dirs[0], dir+"/meta.json") || !exists(t, r.dirs[0], dir+"/d-1") {
			t.Fatalf("%s: heal removed metadata it cannot read", key)
		}
	}
}

func TestHealRemovesOnlyItsOwnUnreferencedFiles(t *testing.T) {
	r := newRig(t, 4, 2)
	ctx := context.Background()
	r.set.MakeBucket(ctx, "b")
	r.put("b", "k", random(3000))
	dir := objDir("b", "k")
	writeAt(t, r.dirs[0], dir+"/d-left-over", []byte("old shard"), time.Now())
	writeAt(t, r.dirs[0], dir+"/x-newer-version", []byte("?"), time.Now())
	c := healAll(t, r.set, storage.HealOptions{})
	if c[storage.HealHealed] != 1 {
		t.Fatalf("heal: %v", c)
	}
	if exists(t, r.dirs[0], dir+"/d-left-over") {
		t.Fatal("unreferenced shard file left")
	}
	if !exists(t, r.dirs[0], dir+"/x-newer-version") {
		t.Fatal("heal removed a file it does not know")
	}
}

func TestHealLeavesAFreshDirectoryWithoutMetadata(t *testing.T) {
	r := newRig(t, 4, 2)
	ctx := context.Background()
	r.set.MakeBucket(ctx, "b")
	// The data of a write whose metadata is not there yet.
	dir := objDir("b", "in-flight")
	for i := range r.dirs {
		writeAt(t, r.dirs[i], dir+"/d-1", []byte("shard"), time.Now())
	}
	if c := healAll(t, r.set, storage.HealOptions{}); c[storage.HealRemoved] != 0 {
		t.Fatalf("heal removed a write in flight: %v", c)
	}
	if !exists(t, r.dirs[0], dir+"/d-1") {
		t.Fatal("data of a write in flight removed")
	}
	// Two hours later it is a leftover.
	r.now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	r.reopen()
	if c := healAll(t, r.set, storage.HealOptions{}); c[storage.HealRemoved] != 1 {
		t.Fatalf("heal of a leftover: %v", c)
	}
	if exists(t, r.dirs[0], dir) {
		t.Fatal("leftover directory still there")
	}
}

func TestHealCopiesTheMetadataBytes(t *testing.T) {
	r := newRig(t, 4, 2)
	ctx := context.Background()
	r.set.MakeBucket(ctx, "b")
	r.put("b", "k", random(3000))
	dir := objDir("b", "k")
	want, err := r.drives[1].ReadFile(ctx, dir+"/meta.json")
	if err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(r.dirs[0], filepath.FromSlash(dir+"/meta.json")))
	if c := healAll(t, r.set, storage.HealOptions{}); c[storage.HealHealed] != 1 {
		t.Fatalf("heal: %v", c)
	}
	got, err := r.drives[0].ReadFile(ctx, dir+"/meta.json")
	if err != nil || string(got) != string(want) {
		t.Fatalf("healed metadata differs from the other copies: %v", err)
	}
}

func TestOpenInClusterKeepsFreshTempFiles(t *testing.T) {
	r := newRig(t, 4, 2)
	r.distributed = true
	old := time.Now().Add(-2 * time.Hour)
	for i := range r.dirs {
		writeAt(t, r.dirs[i], tmpDir+"/up-fresh", []byte("another node is writing"), time.Now())
		writeAt(t, r.dirs[i], tmpDir+"/up-stale", []byte("interrupted"), old)
	}
	r.reopen()
	for i := range r.dirs {
		if !exists(t, r.dirs[i], tmpDir+"/up-fresh") {
			t.Fatalf("drive %d: a write in flight was removed", i)
		}
		if exists(t, r.dirs[i], tmpDir+"/up-stale") {
			t.Fatalf("drive %d: a stale temporary file was kept", i)
		}
	}
	// A single node owns its drives and empties the folder.
	r.distributed = false
	r.reopen()
	if exists(t, r.dirs[0], tmpDir+"/up-fresh") || !exists(t, r.dirs[0], tmpDir+"/.keep") {
		t.Fatal("single node: temporary folder not emptied")
	}
}

func TestOpenKeepsUploadsWhileADriveIsOffline(t *testing.T) {
	r := newRig(t, 4, 2)
	ctx := context.Background()
	r.set.MakeBucket(ctx, "b")
	u, err := r.set.NewMultipartUpload(ctx, "b", "k", storage.PutOptions{})
	if err != nil {
		t.Fatal(err)
	}
	up := uploadDir(u.UploadID) + "/upload.json"
	// Only drive 0 still has the upload: below the read quorum of 2.
	for i := 1; i < 4; i++ {
		os.Remove(filepath.Join(r.dirs[i], filepath.FromSlash(up)))
	}
	r.drives[3].off.Store(true)
	r.reopen()
	if !exists(t, r.dirs[0], up) {
		t.Fatal("upload removed while a drive was offline")
	}
	// With every drive answering, it is a leftover.
	r.drives[3].off.Store(false)
	r.reopen()
	if exists(t, r.dirs[0], up) {
		t.Fatal("leftover upload kept")
	}
}

func TestOpenInClusterKeepsAnUploadBeingCreated(t *testing.T) {
	r := newRig(t, 4, 2)
	ctx := context.Background()
	r.set.MakeBucket(ctx, "b")
	// Another node has written upload.json to one drive so far.
	up := uploadDir("someid") + "/upload.json"
	writeAt(t, r.dirs[0], up, []byte(`{"bucket":"b","key":"k","uploadId":"someid"}`), time.Now())
	r.distributed = true
	r.reopen()
	if !exists(t, r.dirs[0], up) {
		t.Fatal("upload being created was removed")
	}
}
