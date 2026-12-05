// SPDX-License-Identifier: MIT OR Apache-2.0

//go:build unix

package disk

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"strings"
	"testing"

	"github.com/paps-jp/pinion/internal/storage"
	"github.com/paps-jp/pinion/internal/topology"
)

// A key index the server may not read is reported, not rebuilt: rebuilding
// would rescan every key of the bucket (and fail the same way).
func TestIndexPermissionIsNotRebuilt(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores file permissions")
	}
	ctx := context.Background()
	root := t.TempDir()
	s := openSet(t, root)
	s.MakeBucket(ctx, "b")
	s.PutObject(ctx, "b", "k", strings.NewReader("data"), storage.PutOptions{})
	s.Close()
	dir := s.indexDir("b")
	before, _ := os.ReadDir(dir)
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o755)
	_, err := Open(root, topology.Drive{}, "", Options{})
	if !errors.Is(err, fs.ErrPermission) || !strings.Contains(err.Error(), "key index of bucket b") {
		t.Fatalf("open with an unreadable index: %v", err)
	}
	os.Chmod(dir, 0o755)
	after, _ := os.ReadDir(dir)
	if len(after) != len(before) {
		t.Fatalf("the index was changed: %d files, before %d", len(after), len(before))
	}
	s = openSet(t, root)
	if got := readAll(t, s, "b", "k"); got != "data" {
		t.Fatalf("after fixing the permission: %q", got)
	}
}
