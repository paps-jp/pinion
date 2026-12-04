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

	ec "github.com/paps-jp/pinion/internal/erasure"
	"github.com/paps-jp/pinion/internal/storage"
)

// shardFileSize returns the size of the shard files of key on drive 0.
func shardFileSize(t *testing.T, r *rig, key string) int64 {
	t.Helper()
	dir := filepath.Join(r.dirs[0], filepath.FromSlash(objDir("b", key)))
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), "d-") {
			fi, err := e.Info()
			if err != nil {
				t.Fatal(err)
			}
			return fi.Size()
		}
	}
	t.Fatalf("no shard file for %s", key)
	return 0
}

// TestBitrotHashNewObjects: new shard files carry a CRC-32C per block, the
// metadata says so (v4), and with SHA256 set they keep the format older
// builds read (v2, 32-byte hashes).
func TestBitrotHashNewObjects(t *testing.T) {
	for _, tc := range []struct {
		sha256 bool
		hash   ec.Hash
		meta   string
	}{
		{false, ec.HashCRC32C, `"hash":"crc32c"`},
		{true, ec.HashSHA256, ""},
	} {
		r := newRig(t, 4, 2)
		r.sha256 = tc.sha256
		r.open()
		ctx := context.Background()
		r.set.MakeBucket(ctx, "b")
		data := random(4321)
		r.put("b", "k", data)
		m := readMetaFile(t, r, 0, "b", "k")
		if tc.meta != "" && (!strings.Contains(m, tc.meta) || !strings.Contains(m, `"v":4`)) {
			t.Fatalf("sha256=%v: metadata %s", tc.sha256, m)
		}
		if tc.meta == "" && (strings.Contains(m, `"hash"`) || !strings.Contains(m, `"v":2`)) {
			t.Fatalf("sha256=%v: metadata %s", tc.sha256, m)
		}
		want := ec.Layout{Size: int64(len(data)), K: 2, BlockSize: 1000, Hash: tc.hash}.ShardFileSize()
		if got := shardFileSize(t, r, "k"); got != want {
			t.Fatalf("sha256=%v: shard file of %d bytes, want %d", tc.sha256, got, want)
		}
		if got, err := r.get("b", "k", "", 100, 3000); err != nil || !bytes.Equal(got, data[100:3100]) {
			t.Fatalf("sha256=%v: read back: %v", tc.sha256, err)
		}
	}
}

// TestBitrotHashMixed: objects written with SHA-256 stay readable, are
// healed with SHA-256 and keep it when their metadata changes, next to new
// CRC-32C objects; bitrot is detected in both.
func TestBitrotHashMixed(t *testing.T) {
	r := newRig(t, 4, 2)
	r.sha256 = true
	r.open()
	ctx := context.Background()
	if err := r.set.MakeBucket(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	old, fresh := random(5000), random(6000)
	r.put("b", "old", old)
	oldSize := shardFileSize(t, r, "old")

	// Upgrade: the same drives, CRC-32C for new objects.
	r.sha256 = false
	r.open()
	r.put("b", "new", fresh)
	if !strings.Contains(readMetaFile(t, r, 0, "b", "new"), `"hash":"crc32c"`) {
		t.Fatal("new object not written with CRC-32C")
	}
	// A metadata change keeps the old object's hash.
	if err := r.set.PutObjectTags(ctx, "b", "old", "", map[string]string{"a": "b"}); err != nil {
		t.Fatal(err)
	}
	if m := readMetaFile(t, r, 0, "b", "old"); strings.Contains(m, `"hash"`) {
		t.Fatalf("tagging changed the old object's hash: %s", m)
	}

	// Bitrot on one drive, a wiped drive: reads rebuild, healing repairs
	// both objects in their own format.
	if corruptShards(t, r.dirs[1]) != 2 {
		t.Fatal("expected two shard files")
	}
	for key, want := range map[string][]byte{"old": old, "new": fresh} {
		if got, err := r.get("b", key, "", 0, -1); err != nil || !bytes.Equal(got, want) {
			t.Fatalf("%s with bitrot: %v", key, err)
		}
	}
	os.RemoveAll(filepath.Join(r.dirs[0], "buckets"))
	if c := healAll(t, r.set, storage.HealOptions{Deep: true}); c[storage.HealHealed] < 2 || c[storage.HealFailed] > 0 {
		t.Fatalf("heal: %v", c)
	}
	if c := healAll(t, r.set, storage.HealOptions{Deep: true, DryRun: true}); c[storage.HealOK] != 2 {
		t.Fatalf("verify after heal: %v", c)
	}
	if got := shardFileSize(t, r, "old"); got != oldSize {
		t.Fatalf("healed old shard file of %d bytes, want %d (SHA-256)", got, oldSize)
	}
	// Read from the healed drives only.
	r.drives[2].off.Store(true)
	r.drives[3].off.Store(true)
	for key, want := range map[string][]byte{"old": old, "new": fresh} {
		if got, err := r.get("b", key, "", 0, -1); err != nil || !bytes.Equal(got, want) {
			t.Fatalf("%s from the healed drives: %v", key, err)
		}
	}
}

// TestBitrotHashUnknown: a block hash this build does not know is refused
// rather than misread.
func TestBitrotHashUnknown(t *testing.T) {
	r := newRig(t, 4, 2)
	ctx := context.Background()
	r.set.MakeBucket(ctx, "b")
	r.put("b", "k", random(3000))
	for i := range r.dirs {
		p := filepath.Join(r.dirs[i], filepath.FromSlash(objDir("b", "k")), metaFile)
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		os.WriteFile(p, bytes.Replace(raw, []byte(`"hash":"crc32c"`), []byte(`"hash":"blake9"`), 1), 0o644)
	}
	if _, err := r.get("b", "k", "", 0, -1); !errors.Is(err, storage.ErrUnsupportedFormat) {
		t.Fatalf("read with an unknown hash: %v", err)
	}
}
