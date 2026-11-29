// SPDX-License-Identifier: MIT OR Apache-2.0

package objmeta

import (
	"fmt"
	"math/rand"
	"sort"
	"strings"
	"testing"
	"time"
)

// TestIndexRandom checks the blocked index against a plain map with random
// operations, enough to split and empty many blocks.
func TestIndexRandom(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	var x Index
	ref := map[string]Entry{}
	key := func() string {
		// Few distinct prefixes and lengths, so keys collide and neighbour.
		return fmt.Sprintf("%c/%c%d", 'a'+r.Intn(4), 'a'+r.Intn(3), r.Intn(3000))
	}
	check := func(step int) {
		keys := make([]string, 0, len(ref))
		var objects, bytes int64
		for k, e := range ref {
			keys = append(keys, k)
			if !e.Deleted {
				objects++
				bytes += e.Size
			}
		}
		sort.Strings(keys)
		if x.Len() != len(keys) {
			t.Fatalf("step %d: len %d, want %d", step, x.Len(), len(keys))
		}
		if o, b := x.Usage(); o != objects || b != bytes {
			t.Fatalf("step %d: usage %d %d, want %d %d", step, o, b, objects, bytes)
		}
		for _, prefix := range []string{"", "a/", "b/a", "c/b1", "z"} {
			for _, after := range []string{"", "a/", "b/b2999", "c/a15", keys[len(keys)/2%max(len(keys), 1)], "d/c9"} {
				for _, del := range []bool{false, true} {
					var want []string
					for _, k := range keys {
						if strings.HasPrefix(k, prefix) && k > after && (del || !ref[k].Deleted) {
							want = append(want, k)
						}
					}
					if len(want) > 37 {
						want = want[:37]
					}
					got := x.List(prefix, after, 37, del)
					if len(got) != len(want) {
						t.Fatalf("step %d: list %q %q %v: %d entries, want %d", step, prefix, after, del, len(got), len(want))
					}
					for i := range got {
						if got[i].Key != want[i] {
							t.Fatalf("step %d: list %q %q: entry %d %q, want %q", step, prefix, after, i, got[i].Key, want[i])
						}
					}
				}
			}
		}
	}
	for step := 0; step < 60000; step++ {
		k := key()
		switch op := r.Intn(10); {
		case op < 6:
			e := Entry{Key: k, Size: int64(r.Intn(100)), Deleted: r.Intn(5) == 0}
			x.Put(e)
			ref[k] = e
		case op < 9:
			x.Del(k)
			delete(ref, k)
		default:
			got, ok := x.Get(k)
			want, wok := ref[k]
			if ok != wok || got.Key != want.Key || got.Size != want.Size {
				t.Fatalf("step %d: get %q", step, k)
			}
		}
		if step%5000 == 0 && len(ref) > 0 {
			check(step)
		}
	}
	check(-1)
	// Load rebuilds the same content.
	var es []Entry
	for _, e := range ref {
		es = append(es, e)
	}
	x.Load(es)
	check(-2)
	for k := range ref { // and stays usable
		x.Del(k)
		delete(ref, k)
		if len(ref) == 10 {
			break
		}
	}
	check(-3)
}

// TestIndexInsertCost: inserting into a large index costs about the same as
// into a small one (the old sorted slice moved every later entry).
func TestIndexInsertCost(t *testing.T) {
	var x Index
	timeOf := func(from, to int) time.Duration {
		start := time.Now()
		for i := from; i < to; i++ {
			x.Put(Entry{Key: fmt.Sprintf("site%03d/%07d", i%100, i)})
		}
		return time.Since(start)
	}
	first := timeOf(0, 50000)
	timeOf(50000, 400000)
	last := timeOf(400000, 450000)
	t.Logf("50k inserts: first %s, after 400k entries %s", first, last)
	if last > 5*first+50*time.Millisecond {
		t.Errorf("inserts got slower with size: %s vs %s", last, first)
	}
}
