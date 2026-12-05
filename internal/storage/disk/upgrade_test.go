// SPDX-License-Identifier: MIT OR Apache-2.0

package disk

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/paps-jp/pinion/internal/storage"
	"github.com/paps-jp/pinion/internal/topology"
)

// A drive written by P0 (format v1, meta.json v1) must open with P1, be
// upgraded to format v2, and keep serving the object.
func TestOpenP0Drive(t *testing.T) {
	root := t.TempDir()
	write := func(p, s string) {
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(root, ".pinion.sys", "format.json"),
		`{"format":"pinion","version":1,"deploymentId":"dep1","driveId":"d1","pool":0,"set":0,"drive":0,"created":"2026-11-28T00:00:00Z"}`)
	write(filepath.Join(root, "buckets", "bkt-old", "bucket.json"), `{"v":1,"name":"old","created":"2026-11-28T00:00:00Z"}`)
	sum := sha256.Sum256([]byte("legacy.txt"))
	h := hex.EncodeToString(sum[:])
	dir := filepath.Join(root, "buckets", "bkt-old", "objects", h[:2], h)
	m5 := md5.Sum([]byte("p0 data"))
	etag := hex.EncodeToString(m5[:])
	write(filepath.Join(dir, "d-abc"), "p0 data")
	write(filepath.Join(dir, "meta.json"), `{"v":1,"key":"legacy.txt","size":7,"etag":"`+etag+
		`","mtime":"2026-11-28T00:00:00Z","contentType":"text/plain","parts":[{"n":1,"size":7,"etag":"`+etag+`","file":"d-abc"}]}`)

	s, err := Open(root, topology.Drive{}, "", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if s.Format().Version != formatVersion {
		t.Fatalf("format not upgraded: %d", s.Format().Version)
	}
	f, _, _ := ReadFormat(root)
	if f.Version != formatVersion {
		t.Fatalf("format.json on disk is v%d", f.Version)
	}
	ctx := context.Background()
	info, err := s.StatObject(ctx, "old", "legacy.txt", "")
	if err != nil || info.VersionID != storage.NullVersionID || info.ContentType != "text/plain" {
		t.Fatalf("stat: %v %+v", err, info)
	}
	if got := readAll(t, s, "old", "legacy.txt"); got != "p0 data" {
		t.Fatalf("content %q", got)
	}
	// Enabling versioning keeps the P0 object as the "null" version.
	s.PutBucketConfig(ctx, "old", storage.BucketConfig{Versioning: storage.VersioningEnabled})
	if _, err := s.PutObject(ctx, "old", "legacy.txt", strings.NewReader("p1 data"), storage.PutOptions{}); err != nil {
		t.Fatal(err)
	}
	vs, _ := s.ListVersions(ctx, "old", "legacy.txt")
	if len(vs) != 2 || vs[1].VersionID != storage.NullVersionID {
		t.Fatalf("versions: %+v", vs)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "meta.json"))
	// v3: the new version is small and stored inline.
	if !strings.Contains(string(raw), `"v":3`) {
		t.Fatalf("meta not rewritten as v3: %s", raw)
	}
}
