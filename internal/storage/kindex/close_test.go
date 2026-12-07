// SPDX-License-Identifier: MIT OR Apache-2.0

package kindex

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/paps-jp/pinion/internal/storage/objmeta"
)

// closeAndReopen writes n keys, closes the index and opens it again,
// counting the keys whose metadata the open reads (recovery).
func closeAndReopen(t *testing.T, metaLog bool, n int) (loads int64, dir string) {
	t.Helper()
	dir = filepath.Join(t.TempDir(), "index")
	s := newMetaStore()
	o := s.options()
	if !metaLog {
		o = Options{Fsync: true, Load: s.load}
	}
	x, err := Build(dir, nil, o)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]byte{}
	for i := 0; i < n; i++ {
		k, raw := fmt.Sprintf("k%04d", i), []byte(fmt.Sprintf("v%d", i))
		var tk Ticket
		if metaLog {
			if tk, err = x.LogMeta(k, raw); err != nil {
				t.Fatal(err)
			}
		} else if tk, err = x.Log(k); err != nil {
			t.Fatal(err)
		}
		s.apply(k, raw)
		if err := x.Put(tk, entryOf(k, raw)); err != nil {
			t.Fatal(err)
		}
		want[k] = raw
	}
	if err := x.Close(); err != nil {
		t.Fatal(err)
	}
	var count atomic.Int64
	o.Load = func(k string) (objmeta.Entry, bool, error) {
		count.Add(1)
		return s.load(k)
	}
	y, err := Open(dir, o)
	if err != nil {
		t.Fatal(err)
	}
	defer y.Close()
	checkStore(t, y, s, want, "reopened")
	if got, _ := y.Usage(); got != int64(n) {
		t.Fatalf("objects after reopening: %d, want %d", got, n)
	}
	return count.Load(), dir
}

// TestCloseWritesOut: Close writes the changes kept in memory to a run, so
// the next Open reads no metadata to recover them, with and without the
// meta log.
func TestCloseWritesOut(t *testing.T) {
	for _, metaLog := range []bool{true, false} {
		t.Run(fmt.Sprintf("metaLog=%v", metaLog), func(t *testing.T) {
			loads, dir := closeAndReopen(t, metaLog, 300)
			if loads != 0 {
				t.Fatalf("the open after Close read the metadata of %d keys", loads)
			}
			if logs, plain := segmentsWithLog(t, dir); logs != 0 || plain != 0 {
				t.Fatalf("Close left %d meta log and %d key segments", logs, plain)
			}
		})
	}
}

// TestCloseWriteOutLate: a write that would end after CloseFlushWait is
// given up; the WAL stays and the next Open recovers the changes from it.
func TestCloseWriteOutLate(t *testing.T) {
	defer func(w time.Duration) { CloseFlushWait = w }(CloseFlushWait)
	CloseFlushWait = -time.Second
	loads, dir := closeAndReopen(t, true, 300)
	if loads != 300 {
		t.Fatalf("the open read the metadata of %d keys, want the 300 the WAL names", loads)
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Fatalf("the run cut short was left: %s", e.Name())
		}
	}
}
