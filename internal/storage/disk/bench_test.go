// SPDX-License-Identifier: MIT OR Apache-2.0

package disk

import (
	"os"
	"testing"

	"github.com/paps-jp/pinion/internal/storage"
	"github.com/paps-jp/pinion/internal/storage/storagebench"
	"github.com/paps-jp/pinion/internal/topology"
)

// BenchmarkSet runs the shared backend suite on a single-drive set:
//
//	go test -run '^$' -bench Set -benchmem ./internal/storage/disk/
//
// PINION_BENCH_META_LOG=0 syncs each meta.json on its own instead of using the
// meta log of the key index (Linux).
func BenchmarkSet(b *testing.B) {
	storagebench.Run(b, func(b *testing.B, fsync bool) storage.SetBackend {
		s, err := Open(b.TempDir(), topology.Drive{}, "", Options{Fsync: fsync, InlineMax: storagebench.InlineMax(),
			NoMetaLog: os.Getenv("PINION_BENCH_META_LOG") == "0"})
		if err != nil {
			b.Fatal(err)
		}
		b.Cleanup(func() { s.Close() })
		return s
	})
}
