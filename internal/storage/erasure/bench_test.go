// SPDX-License-Identifier: MIT OR Apache-2.0

package erasure

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/paps-jp/pinion/internal/storage"
	"github.com/paps-jp/pinion/internal/storage/drive"
	"github.com/paps-jp/pinion/internal/storage/storagebench"
)

// benchDrives is the set size of the erasure benchmarks: 4 drives (EC:2), or
// PINION_BENCH_DRIVES. All drives are directories on the same disk, so the
// numbers show the CPU and file-system cost of the erasure path, not the
// bandwidth of separate disks.
func benchDrives() int {
	if n, _ := strconv.Atoi(os.Getenv("PINION_BENCH_DRIVES")); n >= 2 {
		return n
	}
	return 4
}

func openBenchSet(b *testing.B, fsync bool, n int) (*Set, []*flaky) {
	b.Helper()
	ctx := context.Background()
	base := b.TempDir()
	ds := make([]drive.Drive, n)
	fs := make([]*flaky, n)
	for i := range ds {
		l, err := drive.NewLocal(filepath.Join(base, fmt.Sprintf("d%d", i+1)), fsync)
		if err != nil {
			b.Fatal(err)
		}
		fs[i] = &flaky{Drive: l}
		ds[i] = fs[i]
	}
	parity := DefaultParity(n)
	if _, err := LoadPool(ctx, ds, n, parity); err != nil {
		b.Fatal(err)
	}
	// PINION_BENCH_BITROT_HASH=sha256 measures the older block hash.
	sha := os.Getenv("PINION_BENCH_BITROT_HASH") == "sha256"
	s, err := Open(ctx, 0, ds, Options{Parity: parity, InlineMax: storagebench.InlineMax(), SHA256: sha})
	if err != nil {
		b.Fatal(err)
	}
	return s, fs
}

// BenchmarkSet runs the shared backend suite on an erasure set:
//
//	go test -run '^$' -bench Set -benchmem ./internal/storage/erasure/
func BenchmarkSet(b *testing.B) {
	n := benchDrives()
	b.Run(fmt.Sprintf("EC%d+%d", n-DefaultParity(n), DefaultParity(n)), func(b *testing.B) {
		storagebench.Run(b, func(b *testing.B, fsync bool) storage.SetBackend {
			s, _ := openBenchSet(b, fsync, n)
			return s
		})
	})
}

// BenchmarkStatSlowDrive measures the latency of one HEAD at a time while
// one drive answers 1 ms late: a read answers once the vote is decided, so
// it does not wait for that drive.
func BenchmarkStatSlowDrive(b *testing.B) {
	s, fs := openBenchSet(b, false, benchDrives())
	ctx := context.Background()
	if err := s.MakeBucket(ctx, "bench"); err != nil {
		b.Fatal(err)
	}
	const keys = 100
	data := storagebench.Payload(4 << 10)
	for i := 0; i < keys; i++ {
		if _, err := s.PutObject(ctx, "bench", "k"+strconv.Itoa(i), bytes.NewReader(data), storage.PutOptions{}); err != nil {
			b.Fatal(err)
		}
	}
	fs[0].slow.Store(int64(time.Millisecond))
	defer fs[0].slow.Store(0)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := s.StatObject(ctx, "bench", "k"+strconv.Itoa(i%keys), ""); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkGetDegraded reads whole objects with one drive offline, so the
// keys whose data shard sits on that drive are reconstructed from parity.
func BenchmarkGetDegraded(b *testing.B) {
	n := benchDrives()
	for _, size := range []int{64 << 10, 1 << 20, 16 << 20} {
		b.Run(storagebench.SizeName(size), func(b *testing.B) {
			s, fs := openBenchSet(b, false, n)
			ctx := context.Background()
			if err := s.MakeBucket(ctx, "bench"); err != nil {
				b.Fatal(err)
			}
			data := storagebench.Payload(size)
			const keys = 16
			for i := 0; i < keys; i++ {
				if _, err := s.PutObject(ctx, "bench", "k"+strconv.Itoa(i), bytes.NewReader(data), storage.PutOptions{}); err != nil {
					b.Fatal(err)
				}
			}
			fs[0].off.Store(true)
			b.SetBytes(int64(size))
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				o, err := s.OpenObject(ctx, "bench", "k"+strconv.Itoa(i%keys), "")
				if err != nil {
					b.Fatal(err)
				}
				r, err := o.Reader(0, int64(size))
				if err != nil {
					b.Fatal(err)
				}
				if got, err := io.Copy(io.Discard, r); err != nil || got != int64(size) {
					b.Fatalf("read %d: %v", got, err)
				}
				r.Close()
				o.Close()
			}
		})
	}
}
