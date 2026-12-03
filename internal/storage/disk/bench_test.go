// SPDX-License-Identifier: MIT OR Apache-2.0

package disk

import (
	"testing"

	"github.com/paps-jp/pinion/internal/storage"
	"github.com/paps-jp/pinion/internal/storage/storagebench"
	"github.com/paps-jp/pinion/internal/topology"
)

// BenchmarkSet runs the shared backend suite on a single-drive set:
//
//	go test -run '^$' -bench Set -benchmem ./internal/storage/disk/
func BenchmarkSet(b *testing.B) {
	storagebench.Run(b, func(b *testing.B, fsync bool) storage.SetBackend {
		s, err := Open(b.TempDir(), topology.Drive{}, "", Options{Fsync: fsync, InlineMax: storagebench.InlineMax()})
		if err != nil {
			b.Fatal(err)
		}
		b.Cleanup(func() { s.Close() })
		return s
	})
}
