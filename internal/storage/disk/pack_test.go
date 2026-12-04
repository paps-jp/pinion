// SPDX-License-Identifier: MIT OR Apache-2.0

package disk

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/paps-jp/pinion/internal/storage"
	"github.com/paps-jp/pinion/internal/storage/objmeta"
	"github.com/paps-jp/pinion/internal/topology"
)

// abandon stops a set as if the process died: no checkpoint, the format
// version stays as it is.
func (s *Set) abandon() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, b := range s.buckets {
		b.idx.Abandon()
	}
}

func formatVersionOf(t *testing.T, root string) int {
	t.Helper()
	f, ok, err := ReadFormat(root)
	if err != nil || !ok {
		t.Fatalf("format: %v %v", ok, err)
	}
	return f.Version
}

// kindOf says where the metadata of a key lives.
func kindOf(t *testing.T, s *Set, bucket, key string) keyKind {
	t.Helper()
	b, err := s.getBucket(bucket)
	if err != nil {
		t.Fatal(err)
	}
	l := s.lockFor(bucket, key)
	l.Lock()
	defer l.Unlock()
	_, kind, err := s.loadMeta(b, key)
	if err != nil {
		t.Fatal(err)
	}
	return kind
}

func dirExists(t *testing.T, dir string) bool {
	t.Helper()
	_, err := os.Stat(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

// packModes are the ways a pack drive runs: without fsync, with the meta
// log (Linux), and syncing each file change on its own.
var packModes = []struct {
	name string
	o    Options
}{
	{"nofsync", Options{Pack: true}},
	{"fsync", Options{Pack: true, Fsync: true}},
	{"nometalog", Options{Pack: true, Fsync: true, NoMetaLog: true}},
}

type packHarness struct {
	t    *testing.T
	root string
	s    *Set
}

func (h *packHarness) open(o Options) {
	h.t.Helper()
	s, err := Open(h.root, topology.Drive{}, "", o)
	if err != nil {
		h.t.Fatal(err)
	}
	h.s = s
	h.t.Cleanup(func() { s.Close() })
}

func (h *packHarness) close() {
	h.t.Helper()
	if err := h.s.Close(); err != nil {
		h.t.Fatal(err)
	}
}

func (h *packHarness) put(bucket, key string, data []byte) storage.ObjectInfo {
	h.t.Helper()
	oi, err := h.s.PutObject(context.Background(), bucket, key, bytes.NewReader(data), storage.PutOptions{ContentType: "text/plain"})
	if err != nil {
		h.t.Fatal(err)
	}
	return oi
}

func (h *packHarness) del(bucket, key, vid string) {
	h.t.Helper()
	if _, err := h.s.DeleteObject(context.Background(), bucket, key, storage.DeleteOptions{VersionID: vid}); err != nil {
		h.t.Fatal(err)
	}
}

// expect checks the latest version of each key (nil: no such object) and
// that the listing holds exactly the keys that exist.
func (h *packHarness) expect(bucket string, want map[string][]byte) {
	h.t.Helper()
	var keys []string
	for k, data := range want {
		if data == nil {
			if _, err := h.s.StatObject(context.Background(), bucket, k, ""); !errors.Is(err, storage.ErrObjectNotFound) {
				h.t.Fatalf("%s/%s: %v, want not found", bucket, k, err)
			}
			continue
		}
		keys = append(keys, k)
		if got := readVersion(h.t, h.s, bucket, k, "", 0, -1); !bytes.Equal(got, data) {
			h.t.Fatalf("%s/%s reads back %d bytes, want %d", bucket, k, len(got), len(data))
		}
	}
	listed, err := h.s.ListKeys(context.Background(), bucket, "", "", 1000, false)
	if err != nil {
		h.t.Fatal(err)
	}
	if len(listed) != len(keys) {
		h.t.Fatalf("%s lists %d keys, want %d: %+v", bucket, len(listed), len(keys), listed)
	}
	for _, oi := range listed {
		if want[oi.Key] == nil || oi.Size != int64(len(want[oi.Key])) {
			h.t.Fatalf("%s lists %s (%d bytes)", bucket, oi.Key, oi.Size)
		}
	}
}

func (h *packHarness) healOK() {
	h.t.Helper()
	err := h.s.Heal(context.Background(), storage.HealOptions{Deep: true}, func(it storage.HealItem) {
		if it.State != storage.HealOK {
			h.t.Errorf("heal %s/%s: %s %s", it.Bucket, it.Key, it.State, it.Detail)
		}
	})
	if err != nil {
		h.t.Fatal(err)
	}
}

// TestPackKeys: on a pack drive a small key lives in the index's log (no
// directory), its versions, tags and delete markers too; a data file moves
// it to a meta.json file for good; everything survives restarts, also
// without Options.Pack (which then makes no new pack keys).
func TestPackKeys(t *testing.T) {
	for _, m := range packModes {
		t.Run(m.name, func(t *testing.T) {
			ctx := context.Background()
			h := &packHarness{t: t, root: t.TempDir()}
			h.open(m.o)
			s := h.s
			if v := formatVersionOf(t, h.root); v != formatVersionPack || !s.pack || !s.packNew {
				t.Fatalf("format v%d, pack %v %v", v, s.pack, s.packNew)
			}
			for _, b := range []string{"u", "v"} {
				if err := s.MakeBucket(ctx, b); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.PutBucketConfig(ctx, "v", storage.BucketConfig{Versioning: storage.VersioningEnabled}); err != nil {
				t.Fatal(err)
			}
			small := randomBytes(3000)
			h.put("u", "small", small)
			h.put("u", "gone", []byte("deleted soon"))
			if kindOf(t, s, "u", "small") != keyPack || dirExists(t, s.objDir("u", "small")) {
				t.Fatal("a small key is not a pack key")
			}
			info, err := s.StatObject(ctx, "u", "small", "")
			if err != nil || info.Size != 3000 || info.ContentType != "text/plain" {
				t.Fatalf("stat: %v %+v", err, info)
			}
			if err := s.PutObjectTags(ctx, "u", "small", "", map[string]string{"a": "b"}); err != nil {
				t.Fatal(err)
			}
			if kindOf(t, s, "u", "small") != keyPack {
				t.Fatal("tags moved a pack key")
			}
			h.del("u", "gone", "")
			h.expect("u", map[string][]byte{"small": small, "gone": nil})

			// Versions and a delete marker stay in the log; a large version
			// moves the key to a file, with its inline versions.
			v1 := h.put("v", "k", []byte("one"))
			h.put("v", "k", []byte("two"))
			h.del("v", "k", "")
			vs, err := s.ListVersions(ctx, "v", "k")
			if err != nil || len(vs) != 3 || !vs[0].DeleteMarker {
				t.Fatalf("versions: %v %+v", err, vs)
			}
			if kindOf(t, s, "v", "k") != keyPack {
				t.Fatal("versions moved a pack key")
			}
			big := randomBytes(int(s.inlineMax) + 1)
			bigV := h.put("v", "k", big)
			if kindOf(t, s, "v", "k") != keyFile || len(objectFiles(t, s, "v", "k")) != 2 {
				t.Fatal("a data file did not move the key to a file")
			}
			if got := readVersion(t, s, "v", "k", v1.VersionID, 0, -1); string(got) != "one" {
				t.Fatalf("an inline version after the move: %q", got)
			}
			h.del("v", "k", bigV.VersionID)
			if kindOf(t, s, "v", "k") != keyFile {
				t.Fatal("a key went back to the log")
			}
			h.expect("v", map[string][]byte{"k": nil}) // the delete marker is the latest
			h.healOK()

			// A restart, then one without Options.Pack.
			h.close()
			h.open(m.o)
			h.expect("u", map[string][]byte{"small": small, "gone": nil})
			if got := readVersion(t, h.s, "v", "k", v1.VersionID, 0, -1); string(got) != "one" {
				t.Fatalf("after a restart: %q", got)
			}
			h.close()
			o := m.o
			o.Pack = false
			h.open(o)
			if v := formatVersionOf(t, h.root); v != formatVersionPack || !h.s.pack || h.s.packNew {
				t.Fatalf("without Pack: format v%d, pack %v %v", v, h.s.pack, h.s.packNew)
			}
			h.put("u", "new", []byte("a file"))
			h.put("u", "small", []byte("still in the log"))
			if kindOf(t, h.s, "u", "new") != keyFile || kindOf(t, h.s, "u", "small") != keyPack {
				t.Fatal("without Pack: wrong kinds")
			}
			h.expect("u", map[string][]byte{"small": []byte("still in the log"), "new": []byte("a file")})
			h.healOK()
			h.close()
			if v := formatVersionOf(t, h.root); v != formatVersionPack {
				t.Fatalf("format v%d after a clean stop", v)
			}
		})
	}
}

// TestPackExistingKeys: turning Pack on keeps the keys a drive has as they
// are (files); only new keys go to the log.
func TestPackExistingKeys(t *testing.T) {
	h := &packHarness{t: t, root: t.TempDir()}
	h.open(Options{Fsync: true})
	if err := h.s.MakeBucket(context.Background(), "b"); err != nil {
		t.Fatal(err)
	}
	old := []byte("an existing small key")
	big := randomBytes(64 << 10)
	h.put("b", "old", old)
	h.put("b", "big", big)
	h.put("b", "renew", []byte("deleted, then new"))
	h.close()
	if v := formatVersionOf(t, h.root); v >= formatVersionPack {
		t.Fatalf("format v%d before Pack", v)
	}

	h.open(Options{Fsync: true, Pack: true})
	if v := formatVersionOf(t, h.root); v != formatVersionPack {
		t.Fatalf("format v%d with Pack", v)
	}
	h.expect("b", map[string][]byte{"old": old, "big": big, "renew": []byte("deleted, then new")})
	if kindOf(t, h.s, "b", "old") != keyFile {
		t.Fatal("an existing key moved")
	}
	h.put("b", "old", []byte("changed"))
	h.put("b", "new", []byte("new"))
	h.del("b", "renew", "")
	h.put("b", "renew", []byte("now in the log"))
	if kindOf(t, h.s, "b", "old") != keyFile || kindOf(t, h.s, "b", "new") != keyPack || kindOf(t, h.s, "b", "renew") != keyPack {
		t.Fatal("wrong kinds")
	}
	want := map[string][]byte{"old": []byte("changed"), "big": big, "new": []byte("new"), "renew": []byte("now in the log")}
	h.expect("b", want)
	h.close()
	h.open(Options{Fsync: true, Pack: true})
	h.expect("b", want)
	h.healOK()
}

// TestPackCrash: a crash loses nothing acknowledged, also the moves from
// the log to a file and back to no key.
func TestPackCrash(t *testing.T) {
	for _, m := range packModes {
		t.Run(m.name, func(t *testing.T) {
			ctx := context.Background()
			h := &packHarness{t: t, root: t.TempDir()}
			h.open(m.o)
			if err := h.s.MakeBucket(ctx, "b"); err != nil {
				t.Fatal(err)
			}
			big := randomBytes(int(h.s.inlineMax) + 1)
			want := map[string][]byte{}
			for i := 0; i < 50; i++ {
				k := string(rune('a'+i%26)) + string(rune('a'+i/26))
				data := randomBytes(100 + i)
				h.put("b", k, data)
				want[k] = data
			}
			h.put("b", "moved", []byte("in the log first"))
			h.put("b", "moved", big)
			want["moved"] = big
			h.put("b", "gone", []byte("x"))
			h.del("b", "gone", "")
			want["gone"] = nil
			h.put("b", "file", big)
			h.del("b", "file", "")
			h.put("b", "file", []byte("in the log now"))
			want["file"] = []byte("in the log now")
			if kindOf(t, h.s, "b", "moved") != keyFile || kindOf(t, h.s, "b", "file") != keyPack {
				t.Fatal("wrong kinds")
			}
			mlog := h.s.mlog
			h.s.abandon()
			if mlog {
				// The meta.json written since the last sync may be lost:
				// the log brings it back.
				if err := os.Remove(filepath.Join(h.s.objDir("b", "moved"), metaFile)); err != nil {
					t.Fatal(err)
				}
			}
			h.open(m.o)
			h.expect("b", want)
			h.healOK()
		})
	}
}

// TestPackRebuild: a pack index that is lost or damaged is rebuilt from the
// log and the meta.json files; deleted keys stay deleted.
func TestPackRebuild(t *testing.T) {
	for _, damage := range []string{"lost", "corrupt"} {
		t.Run(damage, func(t *testing.T) {
			h := &packHarness{t: t, root: t.TempDir()}
			o := Options{Pack: true, Fsync: true}
			h.open(o)
			if err := h.s.MakeBucket(context.Background(), "b"); err != nil {
				t.Fatal(err)
			}
			big := randomBytes(int(h.s.inlineMax) + 1)
			h.put("b", "a", []byte("a"))
			h.put("b", "b", []byte("b"))
			h.put("b", "c", []byte("c"))
			h.put("b", "big", big)
			h.del("b", "b", "")
			h.put("b", "c", big)
			want := map[string][]byte{"a": []byte("a"), "b": nil, "c": big, "big": big}
			h.close()
			manifest := filepath.Join(h.s.indexDir("b"), "manifest.json")
			if damage == "lost" {
				if err := os.Remove(manifest); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(manifest, []byte("{"), 0o644); err != nil {
				t.Fatal(err)
			}
			h.open(o)
			h.expect("b", want)
			if kindOf(t, h.s, "b", "a") != keyPack || kindOf(t, h.s, "b", "c") != keyFile {
				t.Fatal("wrong kinds after the rebuild")
			}
			h.put("b", "d", []byte("d"))
			want["d"] = []byte("d")
			h.close()
			h.open(o)
			h.expect("b", want)
		})
	}
}

// TestPackImport: a key copied from MinIO with inline versions and delete
// markers only is a pack key; one with a data file is a file.
func TestPackImport(t *testing.T) {
	h := &packHarness{t: t, root: t.TempDir()}
	h.open(Options{Pack: true, Fsync: true})
	if err := h.s.MakeBucket(context.Background(), "b"); err != nil {
		t.Fatal(err)
	}
	imp := func(key string, vs ...ImportVersion) {
		t.Helper()
		unlock := h.s.LockKey("b", key)
		defer unlock()
		if err := h.s.ImportLocked("b", key, vs); err != nil {
			t.Fatalf("import %s: %v", key, err)
		}
	}
	small, big := randomBytes(1000), randomBytes(int(h.s.inlineMax)+1)
	imp("small", importVersion("v2", small), ImportVersion{Version: objmeta.Version{VersionID: "dm", DeleteMarker: true}})
	imp("big", importVersion("v1", big))
	if kindOf(t, h.s, "b", "small") != keyPack || dirExists(t, h.s.objDir("b", "small")) {
		t.Fatal("a small import is not a pack key")
	}
	if kindOf(t, h.s, "b", "big") != keyFile {
		t.Fatal("an import with a data file is not a file")
	}
	h.close()
	h.open(Options{Pack: true, Fsync: true})
	if got := readVersion(t, h.s, "b", "small", "v2", 0, -1); !bytes.Equal(got, small) {
		t.Fatal("a small import reads back differently")
	}
	h.expect("b", map[string][]byte{"small": small, "big": big})
	h.healOK()
}

// TestPackWhiteout: a MinIO takeover whiteout is a pack key too.
func TestPackWhiteout(t *testing.T) {
	h := &packHarness{t: t, root: t.TempDir()}
	h.open(Options{Pack: true})
	if err := h.s.MakeBucket(context.Background(), "b"); err != nil {
		t.Fatal(err)
	}
	unlock := h.s.LockKey("b", "hidden")
	err := h.s.HideLowerLocked("b", "hidden")
	unlock()
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := h.s.HasKey("b", "hidden"); err != nil || !ok {
		t.Fatalf("whiteout: %v %v", ok, err)
	}
	if kindOf(t, h.s, "b", "hidden") != keyPack || dirExists(t, h.s.objDir("b", "hidden")) {
		t.Fatal("a whiteout is not a pack key")
	}
	h.close()
	h.open(Options{Pack: true})
	if ok, err := h.s.HasKey("b", "hidden"); err != nil || !ok {
		t.Fatalf("whiteout after a restart: %v %v", ok, err)
	}
}
