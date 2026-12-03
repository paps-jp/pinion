// SPDX-License-Identifier: MIT OR Apache-2.0

package s3_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/paps-jp/pinion/internal/client"
	"github.com/paps-jp/pinion/internal/server"
	"github.com/paps-jp/pinion/internal/storage/storagebench"
)

// BenchmarkS3 measures whole requests through the HTTP handler: routing,
// SigV4 verification, body checks, the storage backend and the response.
// The client is Pinion's own (internal/client, UNSIGNED-PAYLOAD), which adds
// little CPU of its own. Settings:
//
//	PINION_BENCH_DRIVES=4   drives (default 1; 4 or more form an erasure set)
//	PINION_BENCH_FSYNC=0    disable fsync (default on, like the server)
//	PINION_BENCH_INLINE=0   store small objects in data files (default inline)
//
//	go test -run '^$' -bench S3 -benchmem ./internal/s3/
func BenchmarkS3(b *testing.B) {
	c := startBenchServer(b)
	ctx := context.Background()
	if err := c.MakeBucket(ctx, "bench"); err != nil {
		b.Fatal(err)
	}
	var seq atomic.Int64
	newKey := func() string { return "put/" + strconv.FormatInt(seq.Add(1), 10) }

	for _, size := range storagebench.Sizes {
		data := storagebench.Payload(size)
		b.Run("Put/"+storagebench.SizeName(size), func(b *testing.B) {
			b.SetBytes(int64(size))
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				benchPut(b, c, newKey(), data)
			}
		})
	}
	b.Run("PutParallel/4KiB", func(b *testing.B) {
		data := storagebench.Payload(4 << 10)
		b.SetBytes(int64(len(data)))
		b.ReportAllocs()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				benchPut(b, c, newKey(), data)
			}
		})
	})

	const preload = 16
	for _, size := range storagebench.Sizes {
		data := storagebench.Payload(size)
		prefix := "get/" + storagebench.SizeName(size) + "/"
		for i := 0; i < preload; i++ {
			benchPut(b, c, prefix+strconv.Itoa(i), data)
		}
		b.Run("Get/"+storagebench.SizeName(size), func(b *testing.B) {
			b.SetBytes(int64(size))
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				benchGet(b, c, prefix+strconv.Itoa(i%preload), size)
			}
		})
		b.Run("GetParallel/"+storagebench.SizeName(size), func(b *testing.B) {
			var n atomic.Int64
			b.SetBytes(int64(size))
			b.ReportAllocs()
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					benchGet(b, c, prefix+strconv.FormatInt(n.Add(1)%preload, 10), size)
				}
			})
		})
	}
	b.Run("HeadParallel", func(b *testing.B) {
		var n atomic.Int64
		b.ReportAllocs()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				k := "get/4KiB/" + strconv.FormatInt(n.Add(1)%preload, 10)
				if _, err := c.Stat(ctx, "bench", k); err != nil {
					b.Fatalf("head %s: %v", k, err)
				}
			}
		})
	})

	keys := 5000
	if testing.Short() {
		keys = 1000
	}
	for i := 0; i < keys; i++ {
		benchPut(b, c, fmt.Sprintf("list/obj%05d", i), nil)
	}
	errStop := errors.New("stop")
	b.Run("List/1000", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			got := 0
			err := c.List(ctx, "bench", "list/", "", func(p client.ListPage) error {
				got = len(p.Objects)
				return errStop
			})
			if !errors.Is(err, errStop) || got != 1000 {
				b.Fatalf("list: %d keys, %v", got, err)
			}
		}
	})
}

func startBenchServer(b *testing.B) *client.Client {
	b.Helper()
	n, _ := strconv.Atoi(os.Getenv("PINION_BENCH_DRIVES"))
	drives := []string{b.TempDir()}
	if n > 1 {
		base := b.TempDir()
		drives = nil
		for i := 0; i < n; i++ {
			drives = append(drives, filepath.Join(base, fmt.Sprintf("d%d", i+1)))
		}
	}
	inst, err := server.New(context.Background(), server.Config{
		Drives: drives, RootUser: testAK, RootPassword: testSK, Region: "us-east-1",
		Fsync:     os.Getenv("PINION_BENCH_FSYNC") != "0",
		InlineMax: storagebench.InlineMax(),
		Log:       slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		b.Fatal(err)
	}
	ts := httptest.NewServer(inst.Handler)
	b.Cleanup(ts.Close)
	c, err := client.New(ts.URL, testAK, testSK, "us-east-1")
	if err != nil {
		b.Fatal(err)
	}
	return c
}

func benchPut(b *testing.B, c *client.Client, key string, data []byte) {
	if _, err := c.Put(context.Background(), "bench", key, bytes.NewReader(data), int64(len(data)), ""); err != nil {
		b.Fatalf("put %s: %v", key, err)
	}
}

func benchGet(b *testing.B, c *client.Client, key string, size int) {
	rd, _, err := c.Get(context.Background(), "bench", key)
	if err != nil {
		b.Fatalf("get %s: %v", key, err)
	}
	n, err := io.Copy(io.Discard, rd)
	rd.Close()
	if err != nil || n != int64(size) {
		b.Fatalf("get %s: %d bytes, %v", key, n, err)
	}
}
