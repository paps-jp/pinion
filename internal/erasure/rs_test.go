// SPDX-License-Identifier: MIT OR Apache-2.0

package erasure

import (
	"bytes"
	"crypto/md5"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"testing"
)

func TestGF(t *testing.T) {
	for a := 1; a < 256; a++ {
		if mul(byte(a), inv(byte(a))) != 1 {
			t.Fatalf("inverse of %d", a)
		}
	}
	// Distributivity spot check.
	r := rand.New(rand.NewSource(1))
	for i := 0; i < 10000; i++ {
		a, b, c := byte(r.Intn(256)), byte(r.Intn(256)), byte(r.Intn(256))
		if mul(a, b^c) != mul(a, b)^mul(a, c) {
			t.Fatal("not distributive")
		}
	}
}

// subsets calls fn with every subset of n elements of size k.
func subsets(n, k int, fn func([]int)) {
	var rec func(start int, cur []int)
	rec = func(start int, cur []int) {
		if len(cur) == k {
			fn(cur)
			return
		}
		for i := start; i < n; i++ {
			rec(i+1, append(cur, i))
		}
	}
	rec(0, nil)
}

func TestReconstructAllErasures(t *testing.T) {
	r := rand.New(rand.NewSource(2))
	for _, km := range [][2]int{{1, 1}, {2, 1}, {2, 2}, {3, 2}, {4, 2}, {4, 4}, {6, 3}, {8, 4}, {12, 4}} {
		k, m := km[0], km[1]
		c, err := New(k, m)
		if err != nil {
			t.Fatal(err)
		}
		data := make([]byte, 1000+r.Intn(1000))
		r.Read(data)
		shards := c.Split(data)
		if err := c.Encode(shards); err != nil {
			t.Fatal(err)
		}
		if ok, _ := c.Verify(shards); !ok {
			t.Fatalf("%d+%d: verify failed", k, m)
		}
		// Every combination of exactly m lost shards must be recoverable.
		subsets(k+m, m, func(lost []int) {
			cp := make([][]byte, len(shards))
			for i := range shards {
				cp[i] = shards[i]
			}
			for _, i := range lost {
				cp[i] = nil
			}
			if err := c.Reconstruct(cp); err != nil {
				t.Fatalf("%d+%d lost %v: %v", k, m, lost, err)
			}
			for i := range cp {
				if !bytes.Equal(cp[i], shards[i]) {
					t.Fatalf("%d+%d lost %v: shard %d differs", k, m, lost, i)
				}
			}
		})
		if m > 0 {
			cp := make([][]byte, len(shards))
			copy(cp, shards)
			for i := 0; i <= m; i++ {
				cp[i] = nil
			}
			if err := c.Reconstruct(cp); !errors.Is(err, ErrTooFewShards) {
				t.Fatalf("%d+%d: losing m+1 shards: %v", k, m, err)
			}
		}
	}
}

type failWriter struct{ after int }

func (w *failWriter) Write(p []byte) (int, error) {
	if w.after <= 0 {
		return 0, errors.New("disk on fire")
	}
	w.after--
	return len(p), nil
}

func TestStreamRoundTrip(t *testing.T) {
	for _, h := range []Hash{HashSHA256, HashCRC32C} {
		t.Run(fmt.Sprintf("hash%d", h), func(t *testing.T) { streamRoundTrip(t, h) })
	}
}

func streamRoundTrip(t *testing.T, h Hash) {
	r := rand.New(rand.NewSource(3))
	const bs = 4096
	for _, size := range []int{0, 1, 7, bs - 1, bs, bs + 1, 3*bs + 17, 10 * bs} {
		c, _ := New(4, 2)
		data := make([]byte, size)
		r.Read(data)
		bufs := make([]*bytes.Buffer, 6)
		ws := make([]io.Writer, 6)
		for i := range bufs {
			bufs[i] = &bytes.Buffer{}
			ws[i] = bufs[i]
		}
		res, err := c.EncodeStream(bytes.NewReader(data), ws, bs, 5, h)
		if err != nil {
			t.Fatal(err)
		}
		sum := md5.Sum(data)
		if res.Size != int64(size) || !bytes.Equal(res.MD5, sum[:]) {
			t.Fatalf("size %d: result %d %x", size, res.Size, res.MD5)
		}
		l := Layout{Size: int64(size), K: 4, BlockSize: bs, Hash: h}
		hs := h.Size()
		for i, b := range bufs {
			if int64(b.Len()) != l.ShardFileSize() {
				t.Fatalf("size %d shard %d: %d bytes, layout says %d", size, i, b.Len(), l.ShardFileSize())
			}
			if err := VerifyShard(bytes.NewReader(b.Bytes()), l); err != nil {
				t.Fatal(err)
			}
		}
		// Corrupt shard 1, drop shard 3: still readable, both reported.
		files := make([][]byte, 6)
		for i := range bufs {
			files[i] = append([]byte(nil), bufs[i].Bytes()...)
		}
		if len(files[1]) > hs {
			files[1][hs] ^= 0xff
		}
		// The other hash does not verify these files.
		other := Layout{Size: l.Size, K: l.K, BlockSize: l.BlockSize, Hash: 1 - h}
		if size > 0 && VerifyShard(bytes.NewReader(bufs[0].Bytes()), other) == nil {
			t.Fatalf("size %d: shard verified with the wrong hash", size)
		}
		files[3] = nil
		for _, rg := range [][2]int{{0, size}, {size / 3, size / 2}, {size - size/5, size / 5}} {
			var bad []int
			rd, err := c.NewReader(ReadOptions{
				Layout: l, Offset: int64(rg[0]), Length: int64(rg[1]),
				Open: func(i int, off, n int64) (io.ReadCloser, error) {
					if files[i] == nil {
						return nil, errors.New("missing")
					}
					return io.NopCloser(bytes.NewReader(files[i][off : off+n])), nil
				},
				OnBad: func(i int, err error) { bad = append(bad, i) },
			})
			if err != nil {
				t.Fatal(err)
			}
			got, err := io.ReadAll(rd)
			rd.Close()
			if err != nil {
				t.Fatalf("size %d range %v: %v", size, rg, err)
			}
			if !bytes.Equal(got, data[rg[0]:rg[0]+rg[1]]) {
				t.Fatalf("size %d range %v: data differs", size, rg)
			}
			if size > 0 && rg[1] > 0 && len(bad) == 0 {
				t.Fatalf("size %d range %v: no bad shard reported", size, rg)
			}
		}
	}
}

func TestStreamWriterFailures(t *testing.T) {
	c, _ := New(2, 2)
	data := bytes.Repeat([]byte("x"), 10000)
	ws := []io.Writer{&bytes.Buffer{}, &failWriter{after: 2}, &bytes.Buffer{}, nil}
	res, err := c.EncodeStream(bytes.NewReader(data), ws, 1000, 2, HashCRC32C)
	if err != nil {
		t.Fatal(err)
	}
	if res.Healthy() != 2 || res.Errs[1] == nil || res.Errs[3] == nil {
		t.Fatalf("errs %v", res.Errs)
	}
	ws = []io.Writer{&failWriter{}, &failWriter{}, &bytes.Buffer{}, nil}
	if _, err := c.EncodeStream(bytes.NewReader(data), ws, 1000, 2, HashCRC32C); !errors.Is(err, ErrTooFewShards) {
		t.Fatalf("want ErrTooFewShards, got %v", err)
	}
}
