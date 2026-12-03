// SPDX-License-Identifier: MIT OR Apache-2.0

package disk

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/paps-jp/pinion/internal/storage"
	"github.com/paps-jp/pinion/internal/topology"
)

func openSet(t *testing.T, dir string) *Set {
	t.Helper()
	s, err := Open(dir, topology.Drive{}, "", Options{})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func readAll(t *testing.T, s *Set, b, k string) string {
	t.Helper()
	o, err := s.OpenObject(context.Background(), b, k, "")
	if err != nil {
		t.Fatal(err)
	}
	r, err := o.Reader(0, o.Info().Size)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	data, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestKeysThatCollideOnFilesystems(t *testing.T) {
	ctx := context.Background()
	s := openSet(t, t.TempDir())
	if err := s.MakeBucket(ctx, "bkt"); err != nil {
		t.Fatal(err)
	}
	// These keys would clash as file names (case-insensitive file systems,
	// file vs directory, Windows reserved names and characters).
	keys := []string{"a", "a/b", "A", "CON", "aux.txt", "x:y*z?\"<>|", "trailing. ", "../escape", "dir/", "dir//double"}
	for i, k := range keys {
		if _, err := s.PutObject(ctx, "bkt", k, strings.NewReader(fmt.Sprint(i)), storage.PutOptions{}); err != nil {
			t.Fatalf("put %q: %v", k, err)
		}
	}
	for i, k := range keys {
		if got := readAll(t, s, "bkt", k); got != fmt.Sprint(i) {
			t.Fatalf("key %q = %q, want %d", k, got, i)
		}
	}
	// Reopen and check that the index is rebuilt from disk.
	s2 := openSet(t, s.Root())
	objs, err := s2.ListKeys(ctx, "bkt", "", "", 100, false)
	if err != nil || len(objs) != len(keys) {
		t.Fatalf("after reopen: %d objects, %v", len(objs), err)
	}
}

func TestConcurrentOverwrites(t *testing.T) {
	ctx := context.Background()
	s := openSet(t, t.TempDir())
	s.MakeBucket(ctx, "bkt")
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			body := bytes.Repeat([]byte{byte('a' + i)}, 40000) // larger than inline data
			if _, err := s.PutObject(ctx, "bkt", "same", bytes.NewReader(body), storage.PutOptions{}); err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	got := readAll(t, s, "bkt", "same")
	if len(got) != 40000 || strings.Trim(got, got[:1]) != "" {
		t.Fatalf("torn write: %d bytes", len(got))
	}
	// Only one data file may remain after the startup GC.
	s2 := openSet(t, s.Root())
	ents, _ := os.ReadDir(s2.objDir("bkt", "same"))
	if len(ents) != 2 { // meta.json + one data file
		t.Fatalf("object dir has %d entries", len(ents))
	}
}

func TestConditionalPutRace(t *testing.T) {
	ctx := context.Background()
	s := openSet(t, t.TempDir())
	s.MakeBucket(ctx, "bkt")
	var wg sync.WaitGroup
	var mu sync.Mutex
	wins := 0
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.PutObject(ctx, "bkt", "lock", strings.NewReader("x"), storage.PutOptions{IfNoneMatch: "*"})
			if err == nil {
				mu.Lock()
				wins++
				mu.Unlock()
			} else if !errors.Is(err, storage.ErrPreconditionFailed) {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if wins != 1 {
		t.Fatalf("If-None-Match: * allowed %d writers", wins)
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("checksum mismatch") }

func TestFailedBodyDoesNotCommit(t *testing.T) {
	ctx := context.Background()
	s := openSet(t, t.TempDir())
	s.MakeBucket(ctx, "bkt")
	s.PutObject(ctx, "bkt", "k", strings.NewReader("good"), storage.PutOptions{})
	bad := io.MultiReader(strings.NewReader("partial"), errReader{})
	if _, err := s.PutObject(ctx, "bkt", "k", bad, storage.PutOptions{}); err == nil {
		t.Fatal("expected error")
	}
	if got := readAll(t, s, "bkt", "k"); got != "good" {
		t.Fatalf("object replaced by a failed upload: %q", got)
	}
	tmp, _ := os.ReadDir(filepath.Join(s.Root(), sysDirName, "tmp"))
	if len(tmp) != 0 {
		t.Fatalf("temporary files left behind: %d", len(tmp))
	}
}

func TestFormatGuards(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, ".minio.sys"), 0o755)
	if _, err := Open(dir, topology.Drive{}, "", Options{}); !errors.Is(err, ErrMinIOData) {
		t.Fatalf("MinIO data: %v", err)
	}
	dir2 := t.TempDir()
	openSet(t, dir2)
	f, _, _ := ReadFormat(dir2)
	raw := fmt.Sprintf(`{"format":"pinion","version":%d,"deploymentId":%q}`, topology.FormatVersion+1, f.DeploymentID)
	os.WriteFile(filepath.Join(dir2, sysDirName, "format.json"), []byte(raw), 0o644)
	if _, err := Open(dir2, topology.Drive{}, "", Options{}); !errors.Is(err, storage.ErrUnsupportedFormat) {
		t.Fatalf("newer format: %v", err)
	}
}
