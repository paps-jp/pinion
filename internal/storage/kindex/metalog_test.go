// SPDX-License-Identifier: MIT OR Apache-2.0

package kindex

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/paps-jp/pinion/internal/storage/objmeta"
)

// metaStore stands for the meta.json files of a bucket: cur is what the
// file system shows, durable what survives a crash (Durable copies cur).
type metaStore struct {
	mu           sync.Mutex
	cur, durable map[string][]byte
	syncs        int
	// hang, when set, makes sync wait until it is closed (a file system
	// sync that takes minutes); entered receives a value on each such wait.
	hang    chan struct{}
	entered chan struct{}
}

func newMetaStore() *metaStore {
	return &metaStore{cur: map[string][]byte{}, durable: map[string][]byte{}}
}

func clone(m map[string][]byte) map[string][]byte {
	out := make(map[string][]byte, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func (s *metaStore) read(k string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cur[k], nil
}

func (s *metaStore) apply(k string, raw []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if raw == nil {
		delete(s.cur, k)
	} else {
		s.cur[k] = append([]byte(nil), raw...)
	}
	return nil
}

// writeDurable writes and syncs one file (LogSum).
func (s *metaStore) writeDurable(k string, raw []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cur[k], s.durable[k] = raw, raw
}

func (s *metaStore) sync() error {
	s.mu.Lock()
	hang := s.hang
	s.mu.Unlock()
	if hang != nil {
		select {
		case s.entered <- struct{}{}:
		default:
		}
		<-hang
		return nil // a sync that never finished in time made nothing durable
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.durable = clone(s.cur)
	s.syncs++
	return nil
}

// syncCount returns the number of syncs (a sync cut off by Close may still
// finish in the background).
func (s *metaStore) syncCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.syncs
}

func (s *metaStore) crash() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cur = clone(s.durable)
}

func (s *metaStore) load(k string) (objmeta.Entry, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, ok := s.cur[k]
	if !ok {
		return objmeta.Entry{}, false, nil
	}
	return entryOf(k, raw), true, nil
}

func entryOf(k string, raw []byte) objmeta.Entry {
	return objmeta.Entry{Key: k, Size: int64(len(raw)), ETag: string(raw)}
}

func (s *metaStore) options() Options {
	return Options{Fsync: true, MetaLog: true, Durable: s.sync, ReadMeta: s.read, ApplyMeta: s.apply, Load: s.load}
}

// checkStore compares the store and the index with the acknowledged
// state (nil: the key has no metadata).
func checkStore(t *testing.T, x *Index, s *metaStore, want map[string][]byte, step string) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, w := range want {
		got, ok := s.cur[k]
		if w == nil {
			if ok {
				t.Fatalf("%s: %s should be gone, has %q", step, k, got)
			}
		} else if !bytes.Equal(got, w) {
			t.Fatalf("%s: %s = %q, want %q", step, k, got, w)
		}
		e, found, err := x.lookup(k)
		if err != nil {
			t.Fatal(err)
		}
		switch {
		case w == nil && found && !e.tomb:
			t.Fatalf("%s: index still lists %s", step, k)
		case w != nil && (!found || e.ETag != string(w)):
			t.Fatalf("%s: index entry of %s = %+v, want %q", step, k, e, w)
		}
	}
}

func segmentsWithLog(t *testing.T, dir string) (logs, plain int) {
	t.Helper()
	segs, err := walSegments(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, seq := range segs {
		raw, _ := os.ReadFile(walPath(dir, seq))
		if bytes.HasPrefix(raw, []byte(walMagic)) {
			if len(raw) > len(walMagic) {
				logs++
			}
		} else if len(raw) > 0 {
			plain++
		}
	}
	return logs, plain
}

// TestMetaLogReplay: changes acknowledged with the meta log survive a
// crash that loses every meta.json written since the last sync; aborted
// changes and separately synced files that did not land do not.
func TestMetaLogReplay(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "index")
	s := newMetaStore()
	o := s.options()
	x, err := Build(dir, nil, o)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]byte{}
	put := func(k, v string) {
		t.Helper()
		raw := []byte(v)
		tk, err := x.LogMeta(k, raw)
		if err != nil {
			t.Fatal(err)
		}
		s.apply(k, raw)
		if err := x.Put(tk, entryOf(k, raw)); err != nil {
			t.Fatal(err)
		}
		want[k] = raw
	}
	for i := 0; i < 30; i++ {
		put(fmt.Sprintf("k%02d", i), fmt.Sprintf("v1-%d", i))
	}
	put("k00", "v2-0")
	// A removal.
	tk, err := x.LogGone("k01")
	if err != nil {
		t.Fatal(err)
	}
	s.apply("k01", nil)
	x.Del(tk, "k01")
	want["k01"] = nil
	// A change whose writer failed: aborted, the earlier value stays.
	if tk, err = x.LogMeta("k02", []byte("never")); err != nil {
		t.Fatal(err)
	}
	if err := x.Abort(tk); err != nil {
		t.Fatal(err)
	}
	// A large meta.json synced on its own.
	big := bytes.Repeat([]byte("b"), 1000)
	if tk, err = x.LogSum("k03", big); err != nil {
		t.Fatal(err)
	}
	s.writeDurable("k03", big)
	x.Put(tk, entryOf("k03", big))
	want["k03"] = big
	// Another one whose writer crashed before it synced the file: the
	// record before it (v1-4) decides.
	if _, err = x.LogSum("k04", []byte("lost")); err != nil {
		t.Fatal(err)
	}
	checkStore(t, x, s, want, "live")

	x.closeWALForTest()
	s.crash()
	if len(s.cur) != 1 {
		t.Fatalf("the crash left %d files, want only the synced one", len(s.cur))
	}
	y, err := Open(dir, o)
	if err != nil {
		t.Fatal(err)
	}
	checkStore(t, y, s, want, "replayed")
	// Opening does not wait for a sync: the replayed segments stay until
	// the checkpoint has made them durable.
	if s.syncCount() != 0 {
		t.Fatalf("opening synced %d times", s.syncCount())
	}
	if logs, _ := segmentsWithLog(t, dir); logs == 0 {
		t.Fatal("the replayed segments are gone before a sync")
	}
	// Replaying is idempotent: a second crash right after (the replayed
	// files lost again) loses nothing.
	y.closeWALForTest()
	s.crash()
	z, err := Open(dir, o)
	if err != nil {
		t.Fatal(err)
	}
	checkStore(t, z, s, want, "replayed twice")
	// The checkpoint makes the replay durable and leaves key records only;
	// a crash then loses nothing and replays nothing.
	if err := z.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	if s.syncCount() == 0 {
		t.Fatal("the checkpoint did not sync the replayed changes")
	}
	if logs, _ := segmentsWithLog(t, dir); logs != 0 {
		t.Fatalf("%d meta log segments left after the checkpoint", logs)
	}
	z.closeWALForTest()
	s.crash()
	w, err := Open(dir, o)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	checkStore(t, w, s, want, "after the checkpoint")
}

// TestMetaLogCheckpoint: a checkpoint syncs once and rewrites the older
// segments as key records; Close leaves no meta log records behind.
func TestMetaLogCheckpoint(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "index")
	s := newMetaStore()
	o := s.options()
	x, err := Build(dir, nil, o)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]byte{}
	for i := 0; i < 10; i++ {
		k, raw := fmt.Sprintf("k%d", i), []byte(fmt.Sprintf("v%d", i))
		tk, err := x.LogMeta(k, raw)
		if err != nil {
			t.Fatal(err)
		}
		s.apply(k, raw)
		x.Put(tk, entryOf(k, raw))
		want[k] = raw
	}
	if logs, _ := segmentsWithLog(t, dir); logs != 1 {
		t.Fatalf("%d meta log segments before the checkpoint", logs)
	}
	syncs := s.syncCount()
	if err := x.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	if s.syncCount() != syncs+1 {
		t.Fatalf("%d syncs for one checkpoint", s.syncCount()-syncs)
	}
	if logs, plain := segmentsWithLog(t, dir); logs != 0 || plain != 1 {
		t.Fatalf("after the checkpoint: %d meta log, %d plain segments", logs, plain)
	}
	if err := x.Checkpoint(); err != nil || s.syncCount() != syncs+1 {
		t.Fatalf("an idle checkpoint synced again: %v, %d", err, s.syncCount()-syncs)
	}
	// A crash now loses nothing (the files are durable).
	x.closeWALForTest()
	s.crash()
	y, err := Open(dir, o)
	if err != nil {
		t.Fatal(err)
	}
	checkStore(t, y, s, want, "after checkpoint")
	tk, _ := y.LogMeta("late", []byte("x"))
	s.apply("late", []byte("x"))
	y.Put(tk, entryOf("late", []byte("x")))
	want["late"] = []byte("x")
	if err := y.Close(); err != nil {
		t.Fatal(err)
	}
	if logs, _ := segmentsWithLog(t, dir); logs != 0 {
		t.Fatalf("Close left %d meta log segments", logs)
	}
	// An older build reads the plain segments.
	z, err := Open(dir, Options{Fsync: true, Load: s.load})
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	checkStore(t, z, s, want, "plain")
}

// TestMetaLogTicketsHoldCheckpoint: a checkpoint waits for the writers of
// the segments it covers, whose records move to the new segment.
func TestMetaLogTicketsHoldCheckpoint(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "index")
	s := newMetaStore()
	x, err := Build(dir, nil, s.options())
	if err != nil {
		t.Fatal(err)
	}
	defer x.Close()
	tk, err := x.LogMeta("k", []byte("v"))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- x.Checkpoint() }()
	// The writer finishes its change after the checkpoint started.
	for {
		x.walMu.Lock()
		rotated := x.walSeq != tk.seg
		x.walMu.Unlock()
		if rotated {
			break
		}
	}
	select {
	case err := <-done:
		t.Fatalf("the checkpoint did not wait for the writer: %v", err)
	default:
	}
	s.apply("k", []byte("v"))
	if err := x.Put(tk, entryOf("k", []byte("v"))); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if s.durable["k"] == nil {
		t.Fatal("the checkpoint synced before the writer's change")
	}
	// The record was logged again (with its metadata) in the new segment.
	n := 0
	readSegment(walPath(dir, x.walSeq), func(kind byte, key string, payload []byte) {
		if kind == recMeta && key == "k" && string(payload) == "v" {
			n++
		}
	})
	if n != 1 {
		t.Fatalf("%d records of k in the current segment", n)
	}
}

// TestMetaLogConcurrent: many writers, small memtables (flushes), forced
// checkpoints, then a crash: every acknowledged change is back.
func TestMetaLogConcurrent(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "index")
	s := newMetaStore()
	o := s.options()
	o.FlushEntries, o.FanIn = 40, 2
	x, err := Build(dir, nil, o)
	if err != nil {
		t.Fatal(err)
	}
	const writers, per = 8, 60
	var mu sync.Mutex
	want := map[string][]byte{}
	var wg sync.WaitGroup
	stop := make(chan struct{})
	ckDone := make(chan struct{})
	go func() {
		defer close(ckDone)
		for {
			select {
			case <-stop:
				return
			default:
			}
			if err := x.Checkpoint(); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	for g := 0; g < writers; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			r := rand.New(rand.NewSource(int64(g)))
			for i := 0; i < per; i++ {
				k := fmt.Sprintf("g%d/%02d", g, r.Intn(20)) // keys of one writer only
				if r.Intn(5) == 0 {
					tk, err := x.LogGone(k)
					if err != nil {
						t.Error(err)
						return
					}
					s.apply(k, nil)
					x.Del(tk, k)
					mu.Lock()
					want[k] = nil
					mu.Unlock()
					continue
				}
				raw := []byte(fmt.Sprintf("%s=%d", k, i))
				tk, err := x.LogMeta(k, raw)
				if err != nil {
					t.Error(err)
					return
				}
				s.apply(k, raw)
				if err := x.Put(tk, entryOf(k, raw)); err != nil {
					t.Error(err)
					return
				}
				mu.Lock()
				want[k] = raw
				mu.Unlock()
			}
		}(g)
	}
	wg.Wait()
	close(stop)
	<-ckDone // no checkpoint of x may run while y replays the same files
	checkStore(t, x, s, want, "live")
	x.closeWALForTest()
	s.crash()
	y, err := Open(dir, o)
	if err != nil {
		t.Fatal(err)
	}
	defer y.Close()
	checkStore(t, y, s, want, "after crash")
}

// TestMetaLogReplayThenFlush: after an open that replayed the log (and did
// not sync), memtable flushes delete the replayed segments only once the
// file system is synced; crashes at any point lose nothing.
func TestMetaLogReplayThenFlush(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "index")
	s := newMetaStore()
	o := s.options()
	o.FlushEntries = 10
	x, err := Build(dir, nil, o)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]byte{}
	put := func(x *Index, k, v string) {
		t.Helper()
		tk, err := x.LogMeta(k, []byte(v))
		if err != nil {
			t.Fatal(err)
		}
		s.apply(k, []byte(v))
		if err := x.Put(tk, entryOf(k, []byte(v))); err != nil {
			t.Fatal(err)
		}
		want[k] = []byte(v)
	}
	for i := 0; i < 5; i++ {
		put(x, fmt.Sprintf("a%d", i), "1")
	}
	x.closeWALForTest()
	s.crash()
	replayed, err := walSegments(dir)
	if err != nil || len(replayed) == 0 {
		t.Fatalf("no segments to replay: %v %v", replayed, err)
	}
	y, err := Open(dir, o)
	if err != nil {
		t.Fatal(err)
	}
	// Enough writes for several flushes.
	for i := 0; i < 35; i++ {
		put(y, fmt.Sprintf("b%02d", i), "2")
	}
	// The first flush deletes the replayed segments once a sync made the
	// replayed metadata durable. Wait for it: closing gives up on a sync
	// still running (and keeps the segments), which on a slow machine can
	// be every flush's.
	for deadline := time.Now().Add(10 * time.Second); ; {
		if _, err := os.Stat(walPath(dir, replayed[0])); errors.Is(err, os.ErrNotExist) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the flushes kept the replayed segments")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if s.syncCount() == 0 {
		t.Fatal("the flushes deleted replayed segments without a sync")
	}
	y.closeWALForTest()
	s.crash()
	z, err := Open(dir, o)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	checkStore(t, z, s, want, "after replay, flushes and a crash")
}

// TestMetaLogCloseWait: when the file system sync hangs (minutes on a busy
// volume), the background checkpoint is stopped and Close gives up after
// CloseWait with ErrNotCheckpointed; the log replays every change.
func TestMetaLogCloseWait(t *testing.T) {
	defer func(e time.Duration, w time.Duration) { checkpointEvery, CloseWait = e, w }(checkpointEvery, CloseWait)
	checkpointEvery, CloseWait = 10*time.Millisecond, 100*time.Millisecond
	dir := filepath.Join(t.TempDir(), "index")
	s := newMetaStore()
	o := s.options()
	x, err := Build(dir, nil, o)
	if err != nil {
		t.Fatal(err)
	}
	hang := make(chan struct{})
	defer close(hang)
	s.hang, s.entered = hang, make(chan struct{}, 1)
	want := map[string][]byte{}
	for i := 0; i < 20; i++ {
		k, raw := fmt.Sprintf("k%02d", i), []byte(fmt.Sprintf("v%d", i))
		tk, err := x.LogMeta(k, raw)
		if err != nil {
			t.Fatal(err)
		}
		s.apply(k, raw)
		if err := x.Put(tk, entryOf(k, raw)); err != nil {
			t.Fatal(err)
		}
		want[k] = raw
	}
	// The background checkpoint is waiting for the sync.
	select {
	case <-s.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("no background checkpoint started")
	}
	start := time.Now()
	if err := x.Close(); !errors.Is(err, ErrNotCheckpointed) {
		t.Fatalf("Close with a hanging sync: %v", err)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("Close waited %v", took)
	}
	if logs, _ := segmentsWithLog(t, dir); logs == 0 {
		t.Fatal("the meta log was rewritten without a sync")
	}
	// Nothing became durable: a crash loses every meta.json, the log has
	// them all.
	s.mu.Lock()
	s.hang = nil
	s.mu.Unlock()
	s.crash()
	y, err := Open(dir, o)
	if err != nil {
		t.Fatal(err)
	}
	defer y.Close()
	checkStore(t, y, s, want, "after a close that did not checkpoint")
}

// TestMetaLogTornTail: a meta log segment cut by a crash replays up to the
// last whole record.
func TestMetaLogTornTail(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "index")
	s := newMetaStore()
	o := s.options()
	x, err := Build(dir, nil, o)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]byte{}
	for i := 0; i < 5; i++ {
		k, raw := fmt.Sprintf("k%d", i), []byte(strings.Repeat("v", 10+i))
		tk, _ := x.LogMeta(k, raw)
		s.apply(k, raw)
		x.Put(tk, entryOf(k, raw))
		want[k] = raw
	}
	seq := x.walSeq
	x.closeWALForTest()
	s.crash()
	p := walPath(dir, seq)
	raw, _ := os.ReadFile(p)
	os.WriteFile(p, raw[:len(raw)-3], 0o644)
	delete(want, "k4") // its record was torn: never acknowledged
	y, err := Open(dir, o)
	if err != nil {
		t.Fatal(err)
	}
	defer y.Close()
	checkStore(t, y, s, want, "torn")
	if _, ok := s.cur["k4"]; ok {
		t.Fatal("the torn record was replayed")
	}
}

// TestMetaLogNeedsReplay: an index whose WAL holds metadata changes is
// not opened without a way to replay them.
func TestMetaLogNeedsReplay(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "index")
	s := newMetaStore()
	x, err := Build(dir, nil, s.options())
	if err != nil {
		t.Fatal(err)
	}
	tk, _ := x.LogMeta("k", []byte("v"))
	s.apply("k", []byte("v"))
	x.Put(tk, entryOf("k", []byte("v")))
	x.closeWALForTest()
	if _, err := Open(dir, Options{Fsync: true, Load: s.load}); err == nil || !strings.Contains(err.Error(), "ReadMeta") {
		t.Fatalf("open without replay support: %v", err)
	}
}
