// SPDX-License-Identifier: MIT OR Apache-2.0

package cli

import (
	"testing"

	"github.com/paps-jp/pinion/internal/storage/disk"
)

// TestServerClosesStorageOnShutdown: a server with fsync uses the meta log
// (format v4 while it runs) and closes its storage when it stops, which
// checkpoints the log and puts the drive back to v3.
func TestServerClosesStorageOnShutdown(t *testing.T) {
	dir := t.TempDir()
	version := func() int {
		t.Helper()
		f, ok, err := disk.ReadFormat(dir)
		if err != nil || !ok {
			t.Fatalf("format: %v %v", ok, err)
		}
		return f.Version
	}
	// Registered first, so it runs after the server's cleanup stopped it.
	t.Cleanup(func() {
		if v := version(); v != 3 {
			t.Errorf("format after the server stopped: v%d, want v3", v)
		}
	})
	startDevServer(t, testEnv{vars: map[string]string{"PINION_FSYNC": "1"}}, dir)
	if v := version(); v != 4 {
		t.Fatalf("format while the server runs: v%d, want v4", v)
	}
}
