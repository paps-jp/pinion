// SPDX-License-Identifier: MIT OR Apache-2.0

package kindex

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/paps-jp/pinion/internal/storage/objmeta"
)

// TestIndexScale writes PINION_KINDEX_SCALE keys (e.g. 2000000) and reports
// the write rate, the heap, the reopen time and a lookup and listing rate.
// Skipped unless the variable is set.
func TestIndexScale(t *testing.T) {
	n, _ := strconv.Atoi(os.Getenv("PINION_KINDEX_SCALE"))
	if n <= 0 {
		t.Skip("set PINION_KINDEX_SCALE=N")
	}
	dir := filepath.Join(t.TempDir(), "index")
	load := func(string) (objmeta.Entry, bool, error) { return objmeta.Entry{}, false, nil }
	x, err := Build(dir, nil, Options{Load: load})
	if err != nil {
		t.Fatal(err)
	}
	key := func(i int) string { return fmt.Sprintf("face/%03d/%03d/%09d.jpg", i%997, (i/997)%1000, i) }
	start := time.Now()
	for i := 0; i < n; i++ {
		k := key(i)
		tk, err := x.Log(k)
		if err != nil {
			t.Fatal(err)
		}
		if err := x.Put(tk, objmeta.Entry{Key: k, Size: int64(1000 + i%9000), ETag: "0123456789abcdef0123456789abcdef",
			ModTime: time.Unix(1795900000, int64(i)).UTC(), VersionID: "0b9cf7a2-1c33-4e2e-9a76-5d1f40e2b7aa", ContentType: "image/jpeg"}); err != nil {
			t.Fatal(err)
		}
	}
	x.bg.Wait()
	write := time.Since(start)
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	x.Close()
	start = time.Now()
	if x, err = Open(dir, Options{Load: load}); err != nil {
		t.Fatal(err)
	}
	reopen := time.Since(start)
	runtime.GC()
	var ms2 runtime.MemStats
	runtime.ReadMemStats(&ms2)
	start = time.Now()
	for i := 0; i < 20000; i++ {
		if _, ok, err := x.Get(key((i * 7919) % n)); err != nil || !ok {
			t.Fatalf("get %d: %v %v", i, ok, err)
		}
	}
	gets := time.Since(start)
	start = time.Now()
	listed, after := 0, ""
	for listed < 200000 {
		es, err := x.List("", after, 1000, false)
		if err != nil {
			t.Fatal(err)
		}
		if len(es) == 0 {
			break
		}
		listed += len(es)
		after = es[len(es)-1].Key
	}
	list := time.Since(start)
	var size int64
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if fi, err := e.Info(); err == nil {
			size += fi.Size()
		}
	}
	x.Close()
	t.Logf("%d keys: write %s (%.0f/s), heap after writes %d MiB, files %d MiB in %d entries; reopen %s, heap %d MiB; 20000 gets %s (%.0f/s); listed %d in %s (%.0f/s)",
		n, write.Round(time.Millisecond), float64(n)/write.Seconds(), ms.HeapInuse>>20, size>>20, len(ents),
		reopen.Round(time.Millisecond), ms2.HeapInuse>>20, gets.Round(time.Millisecond), 20000/gets.Seconds(),
		listed, list.Round(time.Millisecond), float64(listed)/list.Seconds())
}
