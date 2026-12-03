// SPDX-License-Identifier: MIT OR Apache-2.0

package kindex

import (
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/paps-jp/pinion/internal/storage/objmeta"
)

// model is the source of truth (meta.json) the index must agree with.
type model struct {
	mu sync.Mutex
	m  map[string]objmeta.Entry
}

func (m *model) load(key string) (objmeta.Entry, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.m[key]
	return e, ok, nil
}

func randEntry(r *rand.Rand, key string) objmeta.Entry {
	e := objmeta.Entry{Key: key, Size: int64(r.Intn(1000)), ETag: fmt.Sprintf("%032x", r.Int63()),
		ModTime: time.Unix(1700000000+int64(r.Intn(1e6)), int64(r.Intn(1e9))).UTC(), VersionID: "null",
		ContentType: "text/plain"}
	switch r.Intn(10) {
	case 0:
		e.Deleted, e.Size, e.ETag = true, 0, ""
	case 1:
		e.Deleted, e.Whiteout, e.Size, e.ETag = true, true, 0, ""
	case 2:
		e.UserMeta = map[string]string{"owner": "a"}
		e.Tags = map[string]string{"k": fmt.Sprint(r.Intn(3))}
	}
	return e
}

func (m *model) check(t *testing.T, x *Index, r *rand.Rand, step string) {
	t.Helper()
	m.mu.Lock()
	keys := make([]string, 0, len(m.m))
	var objects, bytes int64
	for k, e := range m.m {
		keys = append(keys, k)
		if !e.Deleted {
			objects++
			bytes += e.Size
		}
	}
	snap := make(map[string]objmeta.Entry, len(m.m))
	for k, e := range m.m {
		snap[k] = e
	}
	m.mu.Unlock()
	sort.Strings(keys)
	if x.Len() != len(keys) {
		t.Fatalf("%s: Len %d, want %d", step, x.Len(), len(keys))
	}
	if o, b := x.Usage(); o != objects || b != bytes {
		t.Fatalf("%s: Usage %d/%d, want %d/%d", step, o, b, objects, bytes)
	}
	for i := 0; i < 50; i++ {
		k := fmt.Sprintf("%c/%04d", 'a'+r.Intn(4), r.Intn(800))
		got, ok, err := x.Get(k)
		want, wok := snap[k]
		if err != nil || ok != wok || (ok && !reflect.DeepEqual(got, want)) {
			t.Fatalf("%s: Get %q = %+v %v %v, want %+v %v", step, k, got, ok, err, want, wok)
		}
	}
	for _, prefix := range []string{"", "a/", "b/01", "c/0", "zz"} {
		for _, after := range []string{"", "a/0400", "b/", "b/0150", "c/0799", "d/"} {
			for _, mode := range []int{0, 1, 2} {
				var want []string
				for _, k := range keys {
					e := snap[k]
					if !strings.HasPrefix(k, prefix) || k <= after {
						continue
					}
					if mode < 2 && e.Whiteout || mode == 0 && e.Deleted {
						continue
					}
					want = append(want, k)
				}
				limit := 1 + r.Intn(60)
				if len(want) > limit {
					want = want[:limit]
				}
				var got []objmeta.Entry
				var err error
				if mode == 2 {
					got, err = x.ListAll(prefix, after, limit)
				} else {
					got, err = x.List(prefix, after, limit, mode == 1)
				}
				if err != nil {
					t.Fatal(err)
				}
				var gk []string
				for _, e := range got {
					gk = append(gk, e.Key)
					if !reflect.DeepEqual(e, snap[e.Key]) {
						t.Fatalf("%s: listed %+v, want %+v", step, e, snap[e.Key])
					}
				}
				if strings.Join(gk, ",") != strings.Join(want, ",") {
					t.Fatalf("%s: list %q %q mode %d limit %d\n got %v\nwant %v", step, prefix, after, mode, limit, gk, want)
				}
			}
		}
	}
}

func runFiles(t *testing.T, dir string) int {
	ents, _ := os.ReadDir(dir)
	n := 0
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), "run-") {
			n++
		}
	}
	return n
}

func TestIndexRandom(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "index")
	m := &model{m: map[string]objmeta.Entry{}}
	o := Options{FlushEntries: 50, FanIn: 3, Load: m.load}
	x, err := Build(dir, nil, o)
	if err != nil {
		t.Fatal(err)
	}
	r := rand.New(rand.NewSource(7))
	for step := 0; step < 6000; step++ {
		k := fmt.Sprintf("%c/%04d", 'a'+r.Intn(4), r.Intn(800))
		tk, err := x.Log(k)
		if err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		if r.Intn(4) == 0 {
			delete(m.m, k)
			m.mu.Unlock()
			err = x.Del(tk, k)
		} else {
			e := randEntry(r, k)
			m.m[k] = e
			m.mu.Unlock()
			err = x.Put(tk, e)
		}
		if err != nil {
			t.Fatal(err)
		}
		switch {
		case step%997 == 0:
			m.check(t, x, r, fmt.Sprintf("step %d", step))
		case step%1500 == 1499: // clean reopen
			x.Close()
			if x, err = Open(dir, o); err != nil {
				t.Fatal(err)
			}
			m.check(t, x, r, fmt.Sprintf("reopen %d", step))
		case step%1100 == 1099: // crash: no Close (wait for background work only)
			x.bg.Wait()
			x.closeWALForTest()
			if x, err = Open(dir, o); err != nil {
				t.Fatal(err)
			}
			m.check(t, x, r, fmt.Sprintf("crash %d", step))
		}
	}
	x.bg.Wait()
	m.check(t, x, r, "end")
	if n := runFiles(t, dir); n == 0 || n > 12 {
		t.Errorf("%d run files (flushes and compactions)", n)
	}
	x.Close()
	// Build from scratch gives the same content.
	var es []objmeta.Entry
	for _, e := range m.m {
		es = append(es, e)
	}
	y, err := Build(dir, es, o)
	if err != nil {
		t.Fatal(err)
	}
	defer y.Close()
	m.check(t, y, r, "rebuilt")
}

// closeWALForTest releases the WAL file of an index abandoned without
// Close (a simulated crash), so Windows lets the next Open use the files.
func (x *Index) closeWALForTest() {
	select {
	case <-x.stop:
	default:
		close(x.stop) // no checkpoint runs after the "crash"
	}
	x.bg.Wait()
	x.walMu.Lock()
	x.walOpen = false
	x.walMu.Unlock()
	x.mu.Lock()
	x.closeRuns()
	x.mu.Unlock()
}

// TestIndexTornWAL: a WAL whose tail was cut by a crash recovers up to the
// last whole record.
func TestIndexTornWAL(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "index")
	m := &model{m: map[string]objmeta.Entry{}}
	o := Options{Load: m.load}
	x, err := Build(dir, nil, o)
	if err != nil {
		t.Fatal(err)
	}
	r := rand.New(rand.NewSource(1))
	for i := 0; i < 20; i++ {
		k := fmt.Sprintf("a/%04d", i)
		tk, _ := x.Log(k)
		e := randEntry(r, k)
		m.m[k] = e
		x.Put(tk, e)
	}
	walSeq := x.walSeq
	x.closeWALForTest()
	p := walPath(dir, walSeq)
	raw, _ := os.ReadFile(p)
	os.WriteFile(p, raw[:len(raw)-3], 0o644)
	// The last key's metadata write never happened in this story.
	delete(m.m, "a/0019")
	if x, err = Open(dir, o); err != nil {
		t.Fatal(err)
	}
	defer x.Close()
	m.check(t, x, r, "torn")
}

// TestIndexConcurrent writes disjoint keys from many goroutines while
// others read (run with -race).
func TestIndexConcurrent(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "index")
	m := &model{m: map[string]objmeta.Entry{}}
	x, err := Build(dir, nil, Options{FlushEntries: 200, FanIn: 2, Load: m.load})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			r := rand.New(rand.NewSource(int64(g)))
			for i := 0; i < 1500; i++ {
				k := fmt.Sprintf("%c/%04d", 'a'+g%4, g*1000+r.Intn(400))
				tk, err := x.Log(k)
				if err != nil {
					t.Error(err)
					return
				}
				e := randEntry(r, k)
				m.mu.Lock()
				m.m[k] = e
				m.mu.Unlock()
				if err := x.Put(tk, e); err != nil {
					t.Error(err)
					return
				}
				if i%50 == 0 {
					if _, err := x.List("", "", 100, true); err != nil {
						t.Error(err)
						return
					}
				}
			}
		}(g)
	}
	wg.Wait()
	x.bg.Wait()
	m.check(t, x, rand.New(rand.NewSource(99)), "concurrent")
	x.Close()
	x, err = Open(dir, Options{Load: m.load})
	if err != nil {
		t.Fatal(err)
	}
	defer x.Close()
	m.check(t, x, rand.New(rand.NewSource(98)), "reopened")
}
