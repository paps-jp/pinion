// SPDX-License-Identifier: MIT OR Apache-2.0

package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestExplainPermission(t *testing.T) {
	plain := errors.New("something else")
	if explainPermission(plain) != plain {
		t.Fatal("an unrelated error was changed")
	}
	path := filepath.Join(t.TempDir(), "index", "wal-1.log")
	err := fmt.Errorf("open the key index of bucket b: %w", &fs.PathError{Op: "open", Path: path, Err: fs.ErrPermission})
	got := explainPermission(err)
	if !errors.Is(got, fs.ErrPermission) {
		t.Fatal("the cause is lost")
	}
	msg := got.Error()
	if !strings.Contains(msg, path) {
		t.Fatalf("the file is not named: %s", msg)
	}
	if os.Getuid() < 0 {
		return // Windows
	}
	for _, want := range []string{"runs as user " + strconv.Itoa(os.Getuid()), "belongs to user " + strconv.Itoa(os.Getuid()), "--user 0:0", "chown -R"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("missing %q in:\n%s", want, msg)
		}
	}
}
