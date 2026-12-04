// SPDX-License-Identifier: MIT OR Apache-2.0

package kindex

import (
	"bytes"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/paps-jp/pinion/internal/storage/objmeta"
)

func (s *metaStore) packOptions() Options {
	o := s.options()
	o.Pack, o.GCRate = true, -1
	o.Entry = func(k string, raw []byte) (objmeta.Entry, bool, error) { return entryOf(k, raw), true, nil }
	return o
}

func setInt64(p *int64, v int64) func() {
	old := *p
	*p = v
	return func() { *p = old }
}

// packModel is the acknowledged state of a pack index: per key 'p' (kept in
// the log) or 'f' (a meta.json file), and its metadata.
type packModel struct {
	kind map[string]byte
	val  map[string][]byte
}

func newPackModel() *packModel {
	return &packModel{kind: map[string]byte{}, val: map[string][]byte{}}
}

func packPut(t *testing.T, x *Index, m *packModel, k string, v []byte) {
	t.Helper()
	tk, err := x.LogPack(k, v)
	if err != nil {
		t.Fatal(err)
	}
	if err := x.Put(tk, entryOf(k, v)); err != nil {
		t.Fatal(err)
	}
	m.kind[k], m.val[k] = 'p', v
}

func filePut(t *testing.T, x *Index, s *metaStore, m *packModel, k string, v []byte) {
	t.Helper()
	tk, err := x.LogMeta(k, v)
	if err != nil {
		t.Fatal(err)
	}
	s.apply(k, v)
	if err := x.Put(tk, entryOf(k, v)); err != nil {
		t.Fatal(err)
	}
	m.kind[k], m.val[k] = 'f', v
}

func packDel(t *testing.T, x *Index, s *metaStore, m *packModel, k string) {
	t.Helper()
	tk, err := x.LogGone(k)
	if err != nil {
		t.Fatal(err)
	}
	if m.kind[k] == 'f' {
		s.apply(k, nil)
	}
	if err := x.Del(tk, k); err != nil {
		t.Fatal(err)
	}
	delete(m.kind, k)
	delete(m.val, k)
}

// checkPack compares the index and the files with the model for keys.
func checkPack(t *testing.T, x *Index, s *metaStore, m *packModel, keys []string, step string) {
	t.Helper()
	n := 0
	for _, k := range keys {
		e, raw, ok, err := x.GetMeta(k)
		if err != nil {
			t.Fatalf("%s: %s: %v", step, k, err)
		}
		file, _ := s.read(k)
		switch m.kind[k] {
		case 'p':
			n++
			if !ok || !bytes.Equal(raw, m.val[k]) || e.ETag != string(m.val[k]) {
				t.Fatalf("%s: pack key %s = %v %q %q, want %q", step, k, ok, raw, e.ETag, m.val[k])
			}
			if file != nil {
				t.Fatalf("%s: pack key %s has a file %q", step, k, file)
			}
		case 'f':
			n++
			if !ok || raw != nil || e.ETag != string(m.val[k]) || !bytes.Equal(file, m.val[k]) {
				t.Fatalf("%s: file key %s = %v %q %q, file %q, want %q", step, k, ok, raw, e.ETag, file, m.val[k])
			}
		default:
			if ok || file != nil {
				t.Fatalf("%s: deleted key %s = %v %q, file %q", step, k, ok, raw, file)
			}
		}
	}
	if x.Len() != n {
		t.Fatalf("%s: Len %d, want %d", step, x.Len(), n)
	}
}

// waitFlushed waits for a background flush to finish.
func waitFlushed(x *Index) {
	for {
		x.mu.RLock()
		busy := x.frozen != nil
		x.mu.RUnlock()
		if !busy {
			return
		}
		time.Sleep(time.Millisecond)
	}
}

func segmentBytes(t *testing.T, dir string) (n int, size int64) {
	t.Helper()
	segs, err := walSegments(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, seq := range segs {
		fi, err := os.Stat(walPath(dir, seq))
		if os.IsNotExist(err) {
			continue // collected meanwhile
		}
		if err != nil {
			t.Fatal(err)
		}
		n++
		size += fi.Size()
	}
	return n, size
}

// rebuildPack stands for disk's rebuild of a damaged index: the runs and
// the manifest go, and the index is built from the files and the log. The
// sort runs in tiny chunks, so the merge of chunks decides most keys.
func rebuildPack(t *testing.T, dir string, s *metaStore, o Options) *Index {
	t.Helper()
	old := sortChunk
	sortChunk = 3
	defer func() { sortChunk = old }()
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if _, ok := seqOf(e.Name(), "run-", ".idx"); ok || e.Name() == "manifest.json" {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
	var es []objmeta.Entry
	s.mu.Lock()
	for k, raw := range s.cur {
		es = append(es, entryOf(k, raw))
	}
	s.mu.Unlock()
	x, err := Build(dir, es, o)
	if err != nil {
		t.Fatal(err)
	}
	return x
}

// TestPackRandom runs random writes of pack keys and file keys, deletions,
// checkpoints, flushes, collections, crashes, clean stops and rebuilds
// against a model.
func TestPackRandom(t *testing.T) {
	defer setInt64(&checkpointBytes, 2000)()
	dir := filepath.Join(t.TempDir(), "index")
	s := newMetaStore()
	o := s.packOptions()
	o.FlushEntries, o.FanIn = 15, 2
	x, err := Build(dir, nil, o)
	if err != nil {
		t.Fatal(err)
	}
	m := newPackModel()
	var keys []string
	for i := 0; i < 40; i++ {
		keys = append(keys, fmt.Sprintf("k%02d", i))
	}
	r := rand.New(rand.NewSource(7))
	val := func(i int) []byte {
		return append([]byte(fmt.Sprintf("v%d-", i)), bytes.Repeat([]byte{'x'}, r.Intn(150))...)
	}
	var written int64
	for i := 0; i < 4000; i++ {
		k := keys[r.Intn(len(keys))]
		step := fmt.Sprintf("op %d", i)
		switch op := r.Intn(100); {
		case op < 45:
			if m.kind[k] == 'f' {
				continue // a file key does not go back to the log
			}
			v := val(i)
			written += int64(len(v))
			packPut(t, x, m, k, v)
		case op < 60:
			filePut(t, x, s, m, k, val(i))
		case op < 72:
			if m.kind[k] != 0 {
				packDel(t, x, s, m, k)
			}
		case op < 80:
			if err := x.Checkpoint(); err != nil {
				t.Fatal(err)
			}
		case op < 88:
			if err := x.gc(); err != nil {
				t.Fatalf("%s: gc: %v", step, err)
			}
		case op < 93:
			x.closeWALForTest()
			s.crash()
			if x, err = Open(dir, o); err != nil {
				t.Fatalf("%s: reopen after a crash: %v", step, err)
			}
			checkPack(t, x, s, m, keys, step+" (crash)")
		case op < 96:
			if err := x.Close(); err != nil {
				t.Fatal(err)
			}
			s.crash() // a clean stop made everything durable
			if x, err = Open(dir, o); err != nil {
				t.Fatalf("%s: reopen: %v", step, err)
			}
			checkPack(t, x, s, m, keys, step+" (stop)")
		case op < 97:
			if err := x.Checkpoint(); err != nil {
				t.Fatal(err)
			}
			x.closeWALForTest()
			x = rebuildPack(t, dir, s, o)
			checkPack(t, x, s, m, keys, step+" (rebuild)")
		}
		if i%25 == 0 {
			checkPack(t, x, s, m, keys, step)
		}
	}
	checkPack(t, x, s, m, keys, "end")
	// The collector keeps the log near its live size.
	if err := x.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	if err := x.gc(); err != nil {
		t.Fatal(err)
	}
	n, size := segmentBytes(t, dir)
	t.Logf("%d bytes of pack metadata written; %d segments of %d bytes left", written, n, size)
	if size > written/2 {
		t.Fatalf("%d segments of %d bytes left after collecting %d bytes written", n, size, written)
	}
	if err := x.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestPackDeletedStaysDeleted: a deletion whose segment is collected while
// an older segment still holds the key's record keeps the key deleted
// through a rebuild.
func TestPackDeletedStaysDeleted(t *testing.T) {
	rotate := func(x *Index) {
		x.walMu.Lock()
		x.mu.Lock()
		err := x.openWAL()
		x.mu.Unlock()
		x.walMu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
	}
	dir := filepath.Join(t.TempDir(), "index")
	s := newMetaStore()
	o := s.packOptions()
	o.FlushEntries = 30
	x, err := Build(dir, nil, o)
	if err != nil {
		t.Fatal(err)
	}
	m := newPackModel()
	keys := []string{"gone"}
	packPut(t, x, m, "gone", []byte("old"))
	old, _, _ := x.lookup("gone")
	oldSeg := old.loc.seg
	// Live keys keep the first segment from being collected.
	for i := 0; i < 20; i++ {
		k := fmt.Sprintf("live%02d", i)
		keys = append(keys, k)
		packPut(t, x, m, k, bytes.Repeat([]byte{'l'}, 100))
	}
	rotate(x)
	packDel(t, x, s, m, "gone")
	x.walMu.Lock()
	goneSeg := x.walSeq
	x.walMu.Unlock()
	// Dead records make the second segment worth collecting.
	for i := 0; i < 20; i++ {
		packPut(t, x, m, "churn", bytes.Repeat([]byte{'c'}, 100))
	}
	packDel(t, x, s, m, "churn")
	keys = append(keys, "churn")
	rotate(x)
	// Flushes move WALFrom past both segments.
	for i := 0; i < 10; i++ {
		k := fmt.Sprintf("f%02d", i)
		keys = append(keys, k)
		packPut(t, x, m, k, []byte("f"))
	}
	waitFlushed(x)
	if err := x.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	if err := x.gc(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(walPath(dir, goneSeg)); !os.IsNotExist(err) {
		t.Fatalf("the segment of the deletion was not collected: %v", err)
	}
	if _, err := os.Stat(walPath(dir, oldSeg)); err != nil {
		t.Fatalf("the segment with the old record is gone: %v", err)
	}
	checkPack(t, x, s, m, keys, "collected")
	x.closeWALForTest()
	x = rebuildPack(t, dir, s, o)
	defer x.Close()
	checkPack(t, x, s, m, keys, "rebuilt")
}

// TestPackTombstonesExpire: while an old segment of live records stays,
// the deletions after it must stay too; once they add up, the collector
// moves that segment and the deletions go, and a rebuild still keeps the
// deleted keys deleted.
func TestPackTombstonesExpire(t *testing.T) {
	defer setInt64(&gcTombMin, 0)()
	defer func(r float64) { gcTombRatio = r }(gcTombRatio)
	gcTombRatio = 0.1
	dir := filepath.Join(t.TempDir(), "index")
	s := newMetaStore()
	o := s.packOptions()
	o.FlushEntries = 30
	x, err := Build(dir, nil, o)
	if err != nil {
		t.Fatal(err)
	}
	m := newPackModel()
	var keys []string
	for i := 0; i < 20; i++ {
		k := fmt.Sprintf("live%02d", i)
		keys = append(keys, k)
		packPut(t, x, m, k, bytes.Repeat([]byte{'l'}, 100))
	}
	first, _, _ := x.lookup("live00")
	const rounds = 30
	for r := 0; r < rounds; r++ {
		x.walMu.Lock()
		x.mu.Lock()
		err := x.openWAL()
		x.mu.Unlock()
		x.walMu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 10; i++ {
			k := fmt.Sprintf("d%02d-%d", r, i)
			keys = append(keys, k)
			packPut(t, x, m, k, []byte("short-lived"))
			packDel(t, x, s, m, k)
		}
		waitFlushed(x)
		if err := x.Checkpoint(); err != nil {
			t.Fatal(err)
		}
		if err := x.gc(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(walPath(dir, first.loc.seg)); !os.IsNotExist(err) {
		t.Fatalf("the oldest segment stayed: %v", err)
	}
	segs, err := walSegments(dir)
	if err != nil {
		t.Fatal(err)
	}
	tombs := 0
	for _, seq := range segs {
		if err := readPackSegment(walPath(dir, seq), seq, func(r precord) error {
			if r.kind == recGone || r.kind == recGoneCopy {
				tombs++
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if tombs > rounds*10/3 {
		t.Fatalf("%d deletions in the log after %d", tombs, rounds*10)
	}
	checkPack(t, x, s, m, keys, "collected")
	x.closeWALForTest()
	x = rebuildPack(t, dir, s, o)
	defer x.Close()
	checkPack(t, x, s, m, keys, "rebuilt")
}

// TestPackConvert: an index with a meta log left by a crash becomes a pack
// index; its keys stay, and new keys go to the log.
func TestPackConvert(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "index")
	s := newMetaStore()
	x, err := Build(dir, nil, s.options())
	if err != nil {
		t.Fatal(err)
	}
	m := newPackModel()
	var keys []string
	for i := 0; i < 10; i++ {
		k := fmt.Sprintf("k%d", i)
		keys = append(keys, k)
		filePut(t, x, s, m, k, []byte(fmt.Sprintf("v%d", i)))
	}
	x.closeWALForTest()
	s.crash()
	o := s.packOptions()
	y, err := Open(dir, o)
	if err != nil {
		t.Fatal(err)
	}
	if !y.IsPack() {
		t.Fatal("not a pack index")
	}
	checkPack(t, y, s, m, keys, "converted")
	keys = append(keys, "new")
	packPut(t, y, m, "new", []byte("packed"))
	filePut(t, y, s, m, "k1", []byte("changed"))
	y.closeWALForTest()
	s.crash()
	// Without Options.Pack the index opens as a pack index.
	o2 := o
	o2.Pack = false
	z, err := Open(dir, o2)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	checkPack(t, z, s, m, keys, "reopened")
}

// TestPackSumLost: a pack key that moves to a meta.json too large for the
// log (an R record) stays as it was when that file never reached the disk;
// F and R records work without the meta log too (the writer syncs).
func TestPackSumLost(t *testing.T) {
	for _, metaLog := range []bool{true, false} {
		t.Run(fmt.Sprintf("metalog=%v", metaLog), func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "index")
			s := newMetaStore()
			o := s.packOptions()
			o.MetaLog = metaLog
			x, err := Build(dir, nil, o)
			if err != nil {
				t.Fatal(err)
			}
			m := newPackModel()
			keys := []string{"lost", "kept", "file"}
			packPut(t, x, m, "lost", []byte("in the log"))
			packPut(t, x, m, "kept", []byte("in the log too"))
			if _, err := x.LogSum("lost", []byte("large, never written")); err != nil {
				t.Fatal(err)
			}
			big := []byte("large, written and synced")
			tk, err := x.LogSum("kept", big)
			if err != nil {
				t.Fatal(err)
			}
			s.apply("kept", big)
			if err := s.sync(); err != nil {
				t.Fatal(err)
			}
			if err := x.Put(tk, entryOf("kept", big)); err != nil {
				t.Fatal(err)
			}
			m.kind["kept"], m.val["kept"] = 'f', big
			filePut(t, x, s, m, "file", []byte("a file"))
			if !metaLog {
				if err := s.sync(); err != nil { // the writer's own sync
					t.Fatal(err)
				}
			}
			x.closeWALForTest()
			s.crash()
			y, err := Open(dir, o)
			if err != nil {
				t.Fatal(err)
			}
			defer y.Close()
			checkPack(t, y, s, m, keys, "reopened")
		})
	}
}

// TestPackConcurrent runs writers, readers, checkpoints and collections at
// once (run with -race).
func TestPackConcurrent(t *testing.T) {
	defer setInt64(&checkpointBytes, 4000)()
	dir := filepath.Join(t.TempDir(), "index")
	s := newMetaStore()
	o := s.packOptions()
	o.FlushEntries, o.FanIn = 30, 2
	x, err := Build(dir, nil, o)
	if err != nil {
		t.Fatal(err)
	}
	const writers, per = 6, 150
	var mu sync.Mutex
	m := newPackModel()
	var keys []string
	stop := make(chan struct{})
	var bg sync.WaitGroup
	bg.Add(2)
	go func() {
		defer bg.Done()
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
			if err := x.gc(); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	go func() { // readers: a key is never missing while it exists
		defer bg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			if _, _, _, err := x.GetMeta(fmt.Sprintf("w%d-%d", rand.Intn(writers), rand.Intn(5))); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	var wg sync.WaitGroup
	for w := 0; w < writers; w++ {
		for j := 0; j < 5; j++ {
			keys = append(keys, fmt.Sprintf("w%d-%d", w, j))
		}
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			r := rand.New(rand.NewSource(int64(w)))
			local := newPackModel()
			for i := 0; i < per; i++ {
				k := fmt.Sprintf("w%d-%d", w, r.Intn(5))
				v := []byte(fmt.Sprintf("%d-%d%s", w, i, bytes.Repeat([]byte{'z'}, r.Intn(80))))
				switch op := r.Intn(10); {
				case op < 6 && local.kind[k] != 'f':
					packPut(t, x, local, k, v)
				case op < 8:
					filePut(t, x, s, local, k, v)
				case local.kind[k] != 0:
					packDel(t, x, s, local, k)
				}
			}
			mu.Lock()
			for k, kind := range local.kind {
				m.kind[k], m.val[k] = kind, local.val[k]
			}
			mu.Unlock()
		}(w)
	}
	wg.Wait()
	close(stop)
	bg.Wait()
	sort.Strings(keys)
	checkPack(t, x, s, m, keys, "live")
	if err := x.Close(); err != nil {
		t.Fatal(err)
	}
	s.crash()
	y, err := Open(dir, o)
	if err != nil {
		t.Fatal(err)
	}
	defer y.Close()
	checkPack(t, y, s, m, keys, "reopened")
}
