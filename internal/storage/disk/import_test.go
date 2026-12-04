// SPDX-License-Identifier: MIT OR Apache-2.0

package disk

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"strings"
	"testing"
	"time"

	"github.com/paps-jp/pinion/internal/storage"
	"github.com/paps-jp/pinion/internal/storage/objmeta"
	"github.com/paps-jp/pinion/internal/topology"
)

func importVersion(vid string, data []byte, parts ...int64) ImportVersion {
	sum := md5.Sum(data)
	v := objmeta.Version{VersionID: vid, Size: int64(len(data)), ETag: hex.EncodeToString(sum[:]), ModTime: time.Unix(1700000000, 0).UTC()}
	if len(parts) == 0 {
		parts = []int64{int64(len(data))}
	}
	for i, n := range parts {
		v.Parts = append(v.Parts, objmeta.PartRef{N: i + 1, Size: n})
	}
	v.Multipart = len(parts) > 1
	return ImportVersion{Version: v, Data: bytes.NewReader(data)}
}

// TestImportInline: imported small single-part versions are stored inside
// meta.json like a PUT's, large and multipart ones in data files, and the
// key's inline data stays within InlineKeyMax.
func TestImportInline(t *testing.T) {
	ctx := context.Background()
	s, err := Open(t.TempDir(), topology.Drive{}, "", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.MakeBucket(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	small, big := randomBytes(1000), randomBytes(int(s.inlineMax)+1)
	mp := randomBytes(3000)
	imp := func(key string, vs ...ImportVersion) {
		t.Helper()
		unlock := s.LockKey("b", key)
		defer unlock()
		if err := s.ImportLocked("b", key, vs); err != nil {
			t.Fatalf("import %s: %v", key, err)
		}
	}

	// One small version: no data file.
	imp("small", importVersion("v1", small))
	if f := objectFiles(t, s, "b", "small"); len(f) != 1 || f[0] != metaFile {
		t.Fatalf("small import left files %v", f)
	}
	if got := readVersion(t, s, "b", "small", "", 0, -1); !bytes.Equal(got, small) {
		t.Fatal("small import reads back differently")
	}

	// Mixed versions: inline, a delete marker, a large one and a multipart
	// one (data files for the last two).
	dm := ImportVersion{Version: objmeta.Version{VersionID: "dm", DeleteMarker: true, ModTime: time.Unix(1700000001, 0).UTC()}}
	imp("mixed", importVersion("v4", small), dm, importVersion("v2", big), importVersion("v1", mp, 1500, 1500))
	if f := objectFiles(t, s, "b", "mixed"); len(f) != 4 {
		t.Fatalf("mixed import: files %v, want meta.json and three data files (one large, two parts)", f)
	}
	for vid, want := range map[string][]byte{"v4": small, "v2": big, "v1": mp} {
		if got := readVersion(t, s, "b", "mixed", vid, 0, -1); !bytes.Equal(got, want) {
			t.Fatalf("mixed %s reads back differently", vid)
		}
	}
	bk, err := s.getBucket("b")
	if err != nil {
		t.Fatal(err)
	}
	m, _, err := s.loadMeta(bk, "mixed")
	if err != nil {
		t.Fatal(err)
	}
	if !m.Versions[0].IsInline() || m.Versions[2].IsInline() || m.Versions[3].IsInline() || !m.LowerHidden {
		t.Fatalf("mixed metadata: %+v", m)
	}
	if m.Versions[3].Parts[0].ETag == "" {
		t.Fatal("multipart part without ETag")
	}

	// Many small versions: inline until the key holds InlineKeyMax.
	var vs []ImportVersion
	n := int(objmeta.InlineKeyMax/s.inlineMax) + 3
	for i := 0; i < n; i++ {
		vs = append(vs, importVersion("v"+strings.Repeat("x", i+1), randomBytes(int(s.inlineMax))))
	}
	imp("many", vs...)
	m, _, err = s.loadMeta(bk, "many")
	if err != nil {
		t.Fatal(err)
	}
	if got := objmeta.InlineBytes(m); got > objmeta.InlineKeyMax {
		t.Fatalf("%d inline bytes, more than %d", got, objmeta.InlineKeyMax)
	}
	if f := objectFiles(t, s, "b", "many"); len(f) < 2 {
		t.Fatalf("no version of a full key went to a data file: %v", f)
	}

	// A source shorter or longer than its metadata says is refused.
	for _, data := range [][]byte{small[:999], append(append([]byte(nil), small...), 1)} {
		iv := importVersion("v1", small)
		iv.Data = bytes.NewReader(data)
		unlock := s.LockKey("b", "bad")
		err := s.ImportLocked("b", "bad", []ImportVersion{iv})
		unlock()
		if err == nil {
			t.Fatalf("an import of %d bytes for %d was accepted", len(data), len(small))
		}
	}

	// A deep heal finds every imported version intact.
	counts := map[string]int{}
	if err := s.Heal(ctx, storage.HealOptions{Deep: true, DryRun: true}, func(it storage.HealItem) { counts[it.State]++ }); err != nil {
		t.Fatal(err)
	}
	if counts[storage.HealOK] != 3 || len(counts) != 1 {
		t.Fatalf("heal after import: %v", counts)
	}
}
