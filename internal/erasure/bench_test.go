// SPDX-License-Identifier: MIT OR Apache-2.0

package erasure

import (
	"bytes"
	"fmt"
	"io"
	"math/rand"
	"testing"
)

// Erasure codec and shard stream benchmarks. Run them with
//
//	go test -run '^$' -bench . -benchmem ./internal/erasure/
//
// and compare runs with benchstat (docs/performance.md).

// benchGeometries are the data+parity layouts the default storage classes
// produce for common set sizes (format.go): 4, 6, 12 and 16 drives.
var benchGeometries = []struct{ k, m int }{{2, 2}, {4, 2}, {8, 4}, {12, 4}}

func randomBlock(n int) []byte {
	b := make([]byte, n)
	rand.New(rand.NewSource(1)).Read(b)
	return b
}

// BenchmarkCodecEncode measures the Reed–Solomon parity computation for one
// default-sized block (bytes/s counts the data bytes).
func BenchmarkCodecEncode(b *testing.B) {
	for _, g := range benchGeometries {
		b.Run(fmt.Sprintf("%d+%d", g.k, g.m), func(b *testing.B) {
			c, err := New(g.k, g.m)
			if err != nil {
				b.Fatal(err)
			}
			shards := c.Split(randomBlock(BlockSize))
			b.SetBytes(BlockSize)
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if err := c.Encode(shards); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkCodecReconstruct measures rebuilding the data of one block with
// as many data shards missing as there are parity shards (the worst case).
func BenchmarkCodecReconstruct(b *testing.B) {
	for _, g := range benchGeometries {
		b.Run(fmt.Sprintf("%d+%d", g.k, g.m), func(b *testing.B) {
			c, err := New(g.k, g.m)
			if err != nil {
				b.Fatal(err)
			}
			shards := c.Split(randomBlock(BlockSize))
			if err := c.Encode(shards); err != nil {
				b.Fatal(err)
			}
			b.SetBytes(BlockSize)
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				cp := append([][]byte(nil), shards...)
				for j := 0; j < g.m; j++ {
					cp[j] = nil
				}
				if err := c.ReconstructData(cp); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// streamSize is the object size used by the stream benchmarks.
const streamSize = 64 << 20

// BenchmarkEncodeStream measures the whole write-side pipeline of one object:
// block reads, MD5, Reed–Solomon and the per-block SHA-256 bitrot hashes,
// writing the shard files to io.Discard.
func BenchmarkEncodeStream(b *testing.B) {
	data := randomBlock(streamSize)
	for _, g := range benchGeometries {
		b.Run(fmt.Sprintf("%d+%d", g.k, g.m), func(b *testing.B) {
			c, err := New(g.k, g.m)
			if err != nil {
				b.Fatal(err)
			}
			ws := make([]io.Writer, g.k+g.m)
			for i := range ws {
				ws[i] = io.Discard
			}
			b.SetBytes(streamSize)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if _, err := c.EncodeStream(bytes.NewReader(data), ws, BlockSize, g.k, HashCRC32C); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkDecodeStream measures the read-side pipeline (hash checks and,
// when degraded, reconstruction) over shard files held in memory.
func BenchmarkDecodeStream(b *testing.B) {
	data := randomBlock(streamSize)
	for _, g := range benchGeometries {
		c, err := New(g.k, g.m)
		if err != nil {
			b.Fatal(err)
		}
		bufs := make([]*bytes.Buffer, g.k+g.m)
		ws := make([]io.Writer, g.k+g.m)
		for i := range bufs {
			bufs[i] = &bytes.Buffer{}
			ws[i] = bufs[i]
		}
		if _, err := c.EncodeStream(bytes.NewReader(data), ws, BlockSize, g.k+g.m, HashCRC32C); err != nil {
			b.Fatal(err)
		}
		files := make([][]byte, len(bufs))
		for i, buf := range bufs {
			files[i] = buf.Bytes()
		}
		open := func(shard int, off, n int64) (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(files[shard][off : off+n])), nil
		}
		layout := Layout{Size: streamSize, K: g.k, BlockSize: BlockSize, Hash: HashCRC32C}
		for _, degraded := range []bool{false, true} {
			name := fmt.Sprintf("%d+%d/healthy", g.k, g.m)
			var skip []bool
			if degraded {
				name = fmt.Sprintf("%d+%d/degraded", g.k, g.m)
				skip = make([]bool, g.k+g.m)
				for j := 0; j < g.m; j++ {
					skip[j] = true
				}
			}
			b.Run(name, func(b *testing.B) {
				b.SetBytes(streamSize)
				b.ReportAllocs()
				for i := 0; i < b.N; i++ {
					rd, err := c.NewReader(ReadOptions{Layout: layout, Length: streamSize, Open: open, Skip: skip})
					if err != nil {
						b.Fatal(err)
					}
					if n, err := io.Copy(io.Discard, rd); err != nil || n != streamSize {
						b.Fatalf("read %d: %v", n, err)
					}
					rd.Close()
				}
			})
		}
	}
}
