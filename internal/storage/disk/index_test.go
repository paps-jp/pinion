// SPDX-License-Identifier: MIT OR Apache-2.0

package disk

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/paps-jp/pinion/internal/storage"
	"github.com/paps-jp/pinion/internal/topology"
)

// TestKeyIndexPersists: keys are served from the on-disk index after a
// restart, and a damaged or missing index is rebuilt from meta.json.
func TestKeyIndexPersists(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	open := func() *Set {
		t.Helper()
		s, err := Open(root, topology.Drive{}, "", Options{})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := open()
	if err := s.MakeBucket(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		k := fmt.Sprintf("k%02d", i)
		if _, err := s.PutObject(ctx, "b", k, strings.NewReader(k), storage.PutOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	for _, k := range []string{"k03", "k07"} {
		if _, err := s.DeleteObject(ctx, "b", k, storage.DeleteOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	keys := func(s *Set, stage string) {
		t.Helper()
		got, err := s.ListKeys(ctx, "b", "", "", 100, false)
		if err != nil {
			t.Fatalf("%s: %v", stage, err)
		}
		var ks []string
		for _, o := range got {
			ks = append(ks, o.Key)
		}
		if strings.Join(ks, ",") != "k00,k01,k02,k04,k05,k06,k08,k09" {
			t.Fatalf("%s: keys %v", stage, ks)
		}
		if objs, bytes, _ := s.BucketUsage("b"); objs != 8 || bytes != 24 {
			t.Fatalf("%s: usage %d %d", stage, objs, bytes)
		}
		if f := s.Format(); f.Version != formatVersion {
			t.Fatalf("%s: format v%d", stage, f.Version)
		}
	}
	keys(s, "running")
	s.Close()
	s = open()
	keys(s, "reopened")
	s.Close()

	// A damaged run file: the index is rebuilt from meta.json.
	runs, _ := filepath.Glob(filepath.Join(root, "buckets", "bkt-b", "index", "run-*.idx"))
	for _, r := range runs {
		os.WriteFile(r, []byte("garbage"), 0o644)
	}
	if len(runs) == 0 {
		// Nothing flushed yet: damage the manifest instead.
		os.WriteFile(filepath.Join(root, "buckets", "bkt-b", "index", "manifest.json"), []byte("{"), 0o644)
	}
	s = open()
	keys(s, "rebuilt after damage")
	s.Close()

	// No index at all (a drive written by format v2).
	os.RemoveAll(filepath.Join(root, "buckets", "bkt-b", "index"))
	s = open()
	keys(s, "indexed from scratch")
	s.Close()
}
