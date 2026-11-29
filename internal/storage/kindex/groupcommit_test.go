// SPDX-License-Identifier: MIT OR Apache-2.0

package kindex

import (
	"fmt"
	"math/rand"
	"path/filepath"
	"sync"
	"testing"

	"github.com/paps-jp/pinion/internal/storage/objmeta"
)

// TestIndexGroupCommit: concurrent writers with Fsync share WAL fsyncs, every
// record reaches the WAL (also across segment rotations), and a crash
// recovers every change.
func TestIndexGroupCommit(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "index")
	m := &model{m: map[string]objmeta.Entry{}}
	o := Options{Fsync: true, FlushEntries: 150, FanIn: 2, Load: m.load}
	x, err := Build(dir, nil, o)
	if err != nil {
		t.Fatal(err)
	}
	const writers, per = 16, 40
	before := walSyncs.Load()
	var wg sync.WaitGroup
	errs := make(chan error, writers)
	for g := 0; g < writers; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			r := rand.New(rand.NewSource(int64(g)))
			for i := 0; i < per; i++ {
				k := fmt.Sprintf("g%02d/%04d", g, i)
				tk, err := x.Log(k)
				if err != nil {
					errs <- err
					return
				}
				e := randEntry(r, k)
				m.mu.Lock()
				m.m[k] = e
				m.mu.Unlock()
				if err := x.Put(tk, e); err != nil {
					errs <- err
					return
				}
			}
		}(g)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	syncs := walSyncs.Load() - before
	if syncs <= 0 || syncs >= writers*per {
		t.Errorf("%d WAL fsyncs for %d records: want them grouped", syncs, writers*per)
	}
	t.Logf("%d records, %d WAL fsyncs", writers*per, syncs)
	x.syncMu.Lock()
	synced := x.synced
	x.syncMu.Unlock()
	x.walMu.Lock()
	written := x.walN
	x.walMu.Unlock()
	if synced > written {
		t.Fatalf("synced %d > written %d", synced, written)
	}
	r := rand.New(rand.NewSource(99))
	m.check(t, x, r, "live")

	// Crash: the memtable is lost; the WAL and runs bring everything back.
	x.bg.Wait()
	x.closeWALForTest()
	y, err := Open(dir, o)
	if err != nil {
		t.Fatal(err)
	}
	defer y.Close()
	m.check(t, y, r, "recovered")
}

// BenchmarkLogFsync measures Log with Fsync from concurrent writers.
func BenchmarkLogFsync(b *testing.B) {
	dir := filepath.Join(b.TempDir(), "index")
	x, err := Build(dir, nil, Options{Fsync: true, Load: func(string) (objmeta.Entry, bool, error) { return objmeta.Entry{}, false, nil }})
	if err != nil {
		b.Fatal(err)
	}
	defer x.Close()
	b.SetParallelism(8)
	var n sync.Mutex
	i := 0
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			n.Lock()
			i++
			k := fmt.Sprintf("k%08d", i)
			n.Unlock()
			if _, err := x.Log(k); err != nil {
				b.Error(err)
				return
			}
		}
	})
}
