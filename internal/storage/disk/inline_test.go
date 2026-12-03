// SPDX-License-Identifier: MIT OR Apache-2.0

package disk

import (
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/paps-jp/pinion/internal/storage"
	"github.com/paps-jp/pinion/internal/storage/objmeta"
	"github.com/paps-jp/pinion/internal/topology"
)

func randomBytes(n int) []byte {
	b := make([]byte, n)
	rand.Read(b)
	return b
}

// objectFiles lists the files of a key's object directory.
func objectFiles(t *testing.T, s *Set, bucket, key string) []string {
	t.Helper()
	ents, err := os.ReadDir(s.objDir(bucket, key))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
	}
	return names
}

func readVersion(t *testing.T, s *Set, bucket, key, vid string, off, n int64) []byte {
	t.Helper()
	o, err := s.OpenObject(context.Background(), bucket, key, vid)
	if err != nil {
		t.Fatal(err)
	}
	if n < 0 {
		n = o.Info().Size - off
	}
	r, err := o.Reader(off, n)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	data, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestInlineSmallObjects(t *testing.T) {
	ctx := context.Background()
	s := openSet(t, t.TempDir())
	if s.inlineMax != 32<<10 {
		t.Fatalf("default inline limit %d", s.inlineMax)
	}
	s.MakeBucket(ctx, "b")
	small := randomBytes(3000)
	if _, err := s.PutObject(ctx, "b", "small", bytes.NewReader(small), storage.PutOptions{ContentType: "text/plain"}); err != nil {
		t.Fatal(err)
	}
	if f := objectFiles(t, s, "b", "small"); len(f) != 1 || f[0] != metaFile {
		t.Fatalf("files of an inline object: %v", f)
	}
	raw, _ := os.ReadFile(filepath.Join(s.objDir("b", "small"), metaFile))
	if !strings.Contains(string(raw), `"v":3`) {
		t.Fatalf("meta: %.100s", raw)
	}
	if got := readVersion(t, s, "b", "small", "", 0, -1); !bytes.Equal(got, small) {
		t.Fatal("content differs")
	}
	if got := readVersion(t, s, "b", "small", "", 100, 50); !bytes.Equal(got, small[100:150]) {
		t.Fatal("range differs")
	}
	info, err := s.StatObject(ctx, "b", "small", "")
	if err != nil || info.Size != 3000 || info.ContentType != "text/plain" {
		t.Fatalf("stat: %v %+v", err, info)
	}
	// Over the limit: a data file and v2 metadata.
	big := randomBytes(32<<10 + 1)
	s.PutObject(ctx, "b", "big", bytes.NewReader(big), storage.PutOptions{})
	if f := objectFiles(t, s, "b", "big"); len(f) != 2 {
		t.Fatalf("files of a big object: %v", f)
	}
	raw, _ = os.ReadFile(filepath.Join(s.objDir("b", "big"), metaFile))
	if !strings.Contains(string(raw), `"v":2`) {
		t.Fatalf("meta: %.100s", raw)
	}
	// Replacing it with a small object removes the data file.
	s.PutObject(ctx, "b", "big", strings.NewReader("small now"), storage.PutOptions{})
	if f := objectFiles(t, s, "b", "big"); len(f) != 1 {
		t.Fatalf("files after replacing: %v", f)
	}
	// Tags keep the data, and everything survives a restart.
	if err := s.PutObjectTags(ctx, "b", "small", "", map[string]string{"a": "b"}); err != nil {
		t.Fatal(err)
	}
	s = openSet(t, s.Root())
	if got := readVersion(t, s, "b", "small", "", 0, -1); !bytes.Equal(got, small) {
		t.Fatal("content differs after a restart")
	}
	if got := readAll(t, s, "b", "big"); got != "small now" {
		t.Fatalf("big: %q", got)
	}
	// A shallow heal finds nothing wrong.
	bad := 0
	s.Heal(ctx, storage.HealOptions{Deep: true}, func(it storage.HealItem) {
		if it.State != storage.HealOK {
			bad++
		}
	})
	if bad != 0 {
		t.Fatalf("%d keys reported by heal", bad)
	}
}

func TestInlineKeyLimit(t *testing.T) {
	ctx := context.Background()
	s := openSet(t, t.TempDir())
	s.MakeBucket(ctx, "b")
	s.PutBucketConfig(ctx, "b", storage.BucketConfig{Versioning: storage.VersioningEnabled})
	var vids []string
	var bodies [][]byte
	for i := 0; i < 40; i++ {
		body := randomBytes(30 << 10)
		oi, err := s.PutObject(ctx, "b", "k", bytes.NewReader(body), storage.PutOptions{})
		if err != nil {
			t.Fatal(err)
		}
		vids, bodies = append(vids, oi.VersionID), append(bodies, body)
	}
	files := len(objectFiles(t, s, "b", "k")) - 1
	if files == 0 || files == 40 {
		t.Fatalf("%d of 40 versions in data files", files)
	}
	m, err := readMeta(s.objDir("b", "k"))
	if err != nil {
		t.Fatal(err)
	}
	if n := objmeta.InlineBytes(m); n > objmeta.InlineKeyMax {
		t.Fatalf("%d bytes of inline data in one key", n)
	}
	for i, vid := range vids {
		if got := readVersion(t, s, "b", "k", vid, 0, -1); !bytes.Equal(got, bodies[i]) {
			t.Fatalf("version %d differs", i)
		}
	}
	for _, vid := range []string{vids[0], vids[39]} {
		if _, err := s.DeleteObject(ctx, "b", "k", storage.DeleteOptions{VersionID: vid}); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(objectFiles(t, s, "b", "k")) - 1; n != files-1 {
		t.Fatalf("data files after deleting: %d, want %d", n, files-1)
	}
}

func TestInlineCorruptionAndOff(t *testing.T) {
	ctx := context.Background()
	s := openSet(t, t.TempDir())
	s.MakeBucket(ctx, "b")
	s.PutObject(ctx, "b", "k", strings.NewReader("hello inline"), storage.PutOptions{})
	p := filepath.Join(s.objDir("b", "k"), metaFile)
	raw, _ := os.ReadFile(p)
	i := bytes.Index(raw, []byte(`"inline":"`)) + 12
	raw[i] ^= 1
	os.WriteFile(p, raw, 0o644)
	if _, err := s.OpenObject(ctx, "b", "k", ""); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("damaged inline data: %v", err)
	}
	damaged := 0
	s.Heal(ctx, storage.HealOptions{}, func(it storage.HealItem) {
		if it.State == storage.HealDamaged {
			damaged++
		}
	})
	if damaged != 1 {
		t.Fatalf("heal reported %d damaged keys", damaged)
	}

	off, err := Open(t.TempDir(), topology.Drive{}, "", Options{InlineMax: -1})
	if err != nil {
		t.Fatal(err)
	}
	off.MakeBucket(ctx, "b")
	off.PutObject(ctx, "b", "k", strings.NewReader("tiny"), storage.PutOptions{})
	if f := objectFiles(t, off, "b", "k"); len(f) != 2 {
		t.Fatalf("inline data was not turned off: %v", f)
	}
}
