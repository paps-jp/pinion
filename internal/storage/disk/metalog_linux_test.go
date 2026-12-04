// SPDX-License-Identifier: MIT OR Apache-2.0

package disk

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/paps-jp/pinion/internal/storage"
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

// walHasLog reports whether a bucket's WAL still holds meta log records.
func walHasLog(t *testing.T, s *Set, bucket string) bool {
	t.Helper()
	ents, err := os.ReadDir(s.indexDir(bucket))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if !strings.HasPrefix(e.Name(), "wal-") {
			continue
		}
		raw, _ := os.ReadFile(filepath.Join(s.indexDir(bucket), e.Name()))
		if bytes.HasPrefix(raw, []byte("PNMLOG1\n")) && len(raw) > len("PNMLOG1\n") {
			return true
		}
	}
	return false
}

// TestMetaLogCrash: with Fsync on Linux, metadata changes go through the
// meta log. A crash that loses the meta.json files written since the last
// sync (or leaves them empty, or keeps a removed key) loses nothing that
// was acknowledged: the next start replays the log.
func TestMetaLogCrash(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	open := func(o Options) *Set {
		t.Helper()
		o.Fsync = true
		s, err := Open(root, topology.Drive{}, "", o)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := open(Options{})
	if !s.mlog || formatVersionOf(t, root) != formatVersionLog {
		t.Fatalf("meta log %v, format v%d", s.mlog, formatVersionOf(t, root))
	}
	if err := s.MakeBucket(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	put := func(k string, data []byte) {
		t.Helper()
		if _, err := s.PutObject(ctx, "b", k, bytes.NewReader(data), storage.PutOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	small := []byte("small object, stored inside meta.json")
	big := randomBytes(300 << 10) // a data file
	put("inline", []byte("first"))
	put("inline", small)
	put("big", big)
	if err := s.PutObjectTags(ctx, "b", "big", "", map[string]string{"t": "1"}); err != nil {
		t.Fatal(err)
	}
	put("gone", []byte("to be deleted"))
	goneDir := s.objDir("b", "gone")
	goneMeta, err := os.ReadFile(filepath.Join(goneDir, metaFile))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeleteObject(ctx, "b", "gone", storage.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if !walHasLog(t, s, "b") {
		t.Fatal("no meta log records in the WAL")
	}
	s.abandon()

	// What the crash took: the files written without fsync.
	if err := os.Remove(filepath.Join(s.objDir("b", "inline"), metaFile)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.objDir("b", "big"), metaFile), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(goneDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(goneDir, metaFile), goneMeta, 0o644); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(goneDir, "d-leftover"), []byte("x"), 0o644)

	s = open(Options{})
	if got := readAll(t, s, "b", "inline"); got != string(small) {
		t.Fatalf("inline after the crash: %q", got)
	}
	if got := readAll(t, s, "b", "big"); got != string(big) {
		t.Fatal("big object after the crash differs")
	}
	if oi, err := s.StatObject(ctx, "b", "big", ""); err != nil || oi.Tags["t"] != "1" {
		t.Fatalf("tags after the crash: %v %v", oi.Tags, err)
	}
	if _, err := s.StatObject(ctx, "b", "gone", ""); !errors.Is(err, storage.ErrObjectNotFound) {
		t.Fatalf("deleted object after the crash: %v", err)
	}
	if _, err := os.Stat(goneDir); !os.IsNotExist(err) {
		t.Fatalf("the deleted key's directory is back: %v", err)
	}
	keys, err := s.ListKeys(ctx, "b", "", "", 10, false)
	if err != nil || len(keys) != 2 {
		t.Fatalf("listing after the crash: %v %v", keys, err)
	}
	// Opening did not wait for a file system sync: the replayed records
	// stay until a checkpoint (here Close) has synced.
	if !walHasLog(t, s, "b") {
		t.Fatal("the replay dropped the log before a sync")
	}

	// A clean stop leaves a drive an older build opens (v3, key records).
	put("late", []byte("late"))
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if v := formatVersionOf(t, root); v != formatVersion {
		t.Fatalf("format after a clean stop: v%d", v)
	}
	if walHasLog(t, s, "b") {
		t.Fatal("Close left meta log records")
	}

	// A crash, then a start with the meta log off: the log is replayed
	// all the same, and the drive is back to v3.
	s = open(Options{})
	put("late", []byte("later"))
	s.abandon()
	os.Remove(filepath.Join(s.objDir("b", "late"), metaFile))
	s = open(Options{NoMetaLog: true})
	defer s.Close()
	if got := readAll(t, s, "b", "late"); got != "later" {
		t.Fatalf("late after the crash: %q", got)
	}
	if v := formatVersionOf(t, root); v != formatVersion {
		t.Fatalf("format with the meta log off: v%d", v)
	}
}

// TestMetaLogDowngradeGuard: while a server uses the meta log, the drive
// is v4, which builds without the replay refuse.
func TestMetaLogDowngradeGuard(t *testing.T) {
	root := t.TempDir()
	s, err := Open(root, topology.Drive{}, "", Options{Fsync: true})
	if err != nil {
		t.Fatal(err)
	}
	s.abandon()
	f, _, _ := ReadFormat(root)
	if f.Version != formatVersionLog {
		t.Fatalf("format v%d while running", f.Version)
	}
	f.Version = formatVersionLog + 1
	if err := writeFormat(root, f); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(root, topology.Drive{}, "", Options{Fsync: true}); !errors.Is(err, storage.ErrUnsupportedFormat) {
		t.Fatalf("open a newer format: %v", err)
	}
}
