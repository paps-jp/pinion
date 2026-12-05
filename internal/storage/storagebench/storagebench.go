// SPDX-License-Identifier: MIT OR Apache-2.0

// Package storagebench is a benchmark suite shared by the storage backends,
// so the single-drive and erasure sets are measured with the same workloads.
// It is only imported from _test.go files.
package storagebench

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"math/rand"
	"os"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/paps-jp/pinion/internal/storage"
)

// Open returns a new, empty backend in a temporary directory. fsync selects
// durable writes (the server default) or not (--dev).
type Open func(b *testing.B, fsync bool) storage.SetBackend

// Sizes are the object sizes of the PUT and GET benchmarks: small objects
// (CI artefacts, metadata), the inline-candidate boundary, one erasure block
// and a large object.
var Sizes = []int{4 << 10, 16 << 10, 64 << 10, 1 << 20, 16 << 20}

// InlineMax is the backends' inline limit for the benchmarks: the default,
// or off with PINION_BENCH_INLINE=0 (to compare with data files).
func InlineMax() int64 {
	if os.Getenv("PINION_BENCH_INLINE") == "0" {
		return -1
	}
	return 0
}

const bucket = "bench"

// SizeName formats a size as 4KiB, 1MiB, ...
func SizeName(n int) string {
	switch {
	case n >= 1<<20 && n%(1<<20) == 0:
		return strconv.Itoa(n>>20) + "MiB"
	case n >= 1<<10 && n%(1<<10) == 0:
		return strconv.Itoa(n>>10) + "KiB"
	}
	return strconv.Itoa(n) + "B"
}

// Payload returns n deterministic random bytes.
func Payload(n int) []byte {
	b := make([]byte, n)
	rand.New(rand.NewSource(int64(n))).Read(b)
	return b
}

func newBackend(b *testing.B, open Open, fsync bool) storage.SetBackend {
	b.Helper()
	s := open(b, fsync)
	if err := s.MakeBucket(context.Background(), bucket); err != nil {
		b.Fatal(err)
	}
	return s
}

func put(b *testing.B, s storage.SetBackend, key string, data []byte) {
	if _, err := s.PutObject(context.Background(), bucket, key, bytes.NewReader(data), storage.PutOptions{}); err != nil {
		b.Fatalf("put %s: %v", key, err)
	}
}

func get(b *testing.B, s storage.SetBackend, key string, size int) {
	o, err := s.OpenObject(context.Background(), bucket, key, "")
	if err != nil {
		b.Fatalf("open %s: %v", key, err)
	}
	defer o.Close()
	r, err := o.Reader(0, o.Info().Size)
	if err != nil {
		b.Fatalf("reader %s: %v", key, err)
	}
	n, err := io.Copy(io.Discard, r)
	r.Close()
	if err != nil || n != int64(size) {
		b.Fatalf("get %s: %d bytes, %v", key, n, err)
	}
}

// Run runs the suite:
//
//	Put/<size>/{fsync,nosync}   new keys, one writer
//	PutParallel/4KiB/fsync      new keys, GOMAXPROCS writers (group commit)
//	Get/<size>                  whole-object reads, one reader
//	GetParallel/<size>          whole-object reads, GOMAXPROCS readers
//	Stat                        HEAD of small objects, GOMAXPROCS callers
//	List/1000                   one ListObjects page over 10,000 keys
func Run(b *testing.B, open Open) {
	b.Run("Put", func(b *testing.B) {
		for _, size := range Sizes {
			data := Payload(size)
			for _, fsync := range []bool{true, false} {
				name := SizeName(size) + "/nosync"
				if fsync {
					name = SizeName(size) + "/fsync"
				}
				b.Run(name, func(b *testing.B) {
					s := newBackend(b, open, fsync)
					b.SetBytes(int64(size))
					b.ReportAllocs()
					b.ResetTimer()
					for i := 0; i < b.N; i++ {
						put(b, s, "k"+strconv.Itoa(i), data)
					}
				})
			}
		}
	})
	b.Run("PutParallel/4KiB/fsync", func(b *testing.B) {
		data := Payload(4 << 10)
		s := newBackend(b, open, true)
		var seq atomic.Int64
		b.SetBytes(int64(len(data)))
		b.ReportAllocs()
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				put(b, s, "k"+strconv.FormatInt(seq.Add(1), 10), data)
			}
		})
	})
	const preload = 16
	for _, parallel := range []bool{false, true} {
		name := "Get"
		if parallel {
			name = "GetParallel"
		}
		b.Run(name, func(b *testing.B) {
			for _, size := range Sizes {
				b.Run(SizeName(size), func(b *testing.B) {
					s := newBackend(b, open, false)
					data := Payload(size)
					for i := 0; i < preload; i++ {
						put(b, s, "k"+strconv.Itoa(i), data)
					}
					b.SetBytes(int64(size))
					b.ReportAllocs()
					b.ResetTimer()
					if !parallel {
						for i := 0; i < b.N; i++ {
							get(b, s, "k"+strconv.Itoa(i%preload), size)
						}
						return
					}
					var seq atomic.Int64
					b.RunParallel(func(pb *testing.PB) {
						for pb.Next() {
							get(b, s, "k"+strconv.FormatInt(seq.Add(1)%preload, 10), size)
						}
					})
				})
			}
		})
	}
	b.Run("Stat", func(b *testing.B) {
		s := newBackend(b, open, false)
		const keys = 1000
		data := Payload(4 << 10)
		for i := 0; i < keys; i++ {
			put(b, s, "k"+strconv.Itoa(i), data)
		}
		var seq atomic.Int64
		b.ReportAllocs()
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				k := "k" + strconv.FormatInt(seq.Add(1)%keys, 10)
				if _, err := s.StatObject(context.Background(), bucket, k, ""); err != nil {
					b.Fatalf("stat %s: %v", k, err)
				}
			}
		})
	})
	b.Run("List/1000", func(b *testing.B) {
		s := newBackend(b, open, false)
		keys := 10000
		if testing.Short() {
			keys = 2000 // CI smoke runs
		}
		for i := 0; i < keys; i++ {
			put(b, s, fmt.Sprintf("dir%02d/obj%05d", i%20, i), nil)
		}
		// Start each page after a different directory, leaving at least
		// 1000 keys behind it (each directory holds keys/20 of them).
		starts := 20 * (keys - 1000) / keys
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			after := fmt.Sprintf("dir%02d/", i%starts)
			got, err := s.ListKeys(context.Background(), bucket, "", after, 1000, false)
			if err != nil || len(got) != 1000 {
				b.Fatalf("list: %d keys, %v", len(got), err)
			}
		}
	})
}
