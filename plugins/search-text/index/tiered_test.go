// SPDX-License-Identifier: MIT OR Apache-2.0

package index

import (
	"fmt"
	"os"
	"testing"
	"time"
)

func sized(mb ...float64) []*segment {
	var ss []*segment
	for _, m := range mb {
		ss = append(ss, &segment{size: int64(m * (1 << 20))})
	}
	return ss
}

// The segments of the current day are merged mergeAt at a time, with
// segments of about the same size.
func TestTieredRun(t *testing.T) {
	old := mergeAt
	mergeAt = 4
	defer func() { mergeAt = old }()
	for _, c := range []struct {
		mb   []float64
		want string
	}{
		{[]float64{1, 1, 1, 1}, "[0 4]"},
		{[]float64{0.1, 0.5, 1, 0.2, 0.3}, "[0 4]"},
		{[]float64{1, 1, 1}, "[]"},
		{[]float64{100, 1, 1, 1}, "[]"},
		{[]float64{100, 1, 1, 1, 1}, "[1 5]"},
		{[]float64{100, 4, 1, 1, 1, 1}, "[2 6]"},
		{[]float64{100, 4, 4, 1, 4, 4}, "[1 5]"}, // a small one between goes with them
		{[]float64{100, 4, 4, 4, 1, 1, 1}, "[]"},
		{[]float64{16, 16, 16, 1, 16}, "[0 4]"},
	} {
		if got := fmt.Sprint(tieredRun(sized(c.mb...))); got != c.want {
			t.Errorf("%v: %s, want %s", c.mb, got, c.want)
		}
	}
}

// Writing a day of small segments rewrites each byte a few times (once per
// tier), not once per merge, and leaves a bounded number of segments.
func TestTieredWrites(t *testing.T) {
	old := mergeAt
	mergeAt = 4
	defer func() { mergeAt = old }()
	const n = 1024 // segments of 1 MiB
	var segs []*segment
	written, most := 0.0, 0
	for i := 0; i < n; i++ {
		segs = append(segs, sized(1)...)
		written++
		for {
			r := tieredRun(segs)
			if r == nil {
				break
			}
			var sum int64
			for _, s := range segs[r[0]:r[1]] {
				sum += s.size
			}
			written += float64(sum) / (1 << 20)
			segs = append(append(append([]*segment(nil), segs[:r[0]]...), &segment{size: sum}), segs[r[1]:]...)
		}
		most = max(most, len(segs))
	}
	// log4(1024) = 5 tiers: each byte written once, then up to 5 merges.
	if amp := written / n; amp > 6 {
		t.Errorf("each byte written %.1f times", amp)
	}
	if most > 3*6 {
		t.Errorf("%d segments at most", most)
	}
}

// In a bucket, a large segment of the day is not merged again while small
// ones are; the day's segments are merged into one when the day is over.
func TestTieredMergeKeepsLarge(t *testing.T) {
	oldAt, oldFloor := mergeAt, mergeFloor
	mergeAt, mergeFloor = 3, 512
	defer func() { mergeAt, mergeFloor = oldAt, oldFloor }()
	c := &clock{t: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
	s := newStore(t, t.TempDir(), c)
	defer s.Close()
	b, err := s.Bucket("b", true)
	if err != nil {
		t.Fatal(err)
	}
	var big []Item
	for i := 0; i < 400; i++ {
		big = append(big, Item{Key: fmt.Sprintf("big/%03d.txt", i), ContentType: "text/plain", Body: []byte(fmt.Sprintf("大きな区画の文書 %d 番", i))})
	}
	if err := b.Apply(big, nil); err != nil {
		t.Fatal(err)
	}
	if err := b.MergeNow(); err != nil {
		t.Fatal(err)
	}
	first := b.man.Segments[0].File
	for i := 0; i < 9; i++ {
		if err := b.Apply([]Item{{Key: fmt.Sprintf("small/%d.txt", i), ContentType: "text/plain", Body: []byte("小さな区画")}}, nil); err != nil {
			t.Fatal(err)
		}
		if err := b.MergeNow(); err != nil {
			t.Fatal(err)
		}
		if got := b.man.Segments[0].File; got != first {
			t.Fatalf("after %d small segments the large one was merged: %v", i+1, b.man.Segments)
		}
	}
	if st := b.Status(); st.Segments >= 10 || st.Objects != 409 {
		t.Fatalf("small segments not merged: %+v", st)
	}
	ms, err := b.SearchWith("小さな区画", SearchOptions{Verify: true})
	if err != nil || len(ms) != 9 {
		t.Fatalf("found %d, %v", len(ms), err)
	}
	c.add(24 * time.Hour)
	if err := b.MergeNow(); err != nil {
		t.Fatal(err)
	}
	if st := b.Status(); st.Segments != 1 || st.Objects != 409 {
		t.Fatalf("the day over: %+v", st)
	}
}

// A merged segment more than half of whose entries are gone (objects
// expired days later) is rewritten alone, and dropped once none is left;
// searches find the same, after a restart too.
func TestRewriteMostlyGone(t *testing.T) {
	dir := t.TempDir()
	c := &clock{t: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
	s := newStore(t, dir, c)
	defer func() { s.Close() }()
	b, _ := s.Bucket("bk", true)
	put := func(keys ...string) {
		t.Helper()
		var items []Item
		for _, k := range keys {
			items = append(items, Item{Key: k, ContentType: "text/plain", Body: []byte("請求書 " + k)})
		}
		if err := b.Apply(items, nil); err != nil {
			t.Fatal(err)
		}
	}
	remove := func(keys ...string) {
		t.Helper()
		var items []Item
		for _, k := range keys {
			items = append(items, Item{Key: k, Removed: true})
		}
		if err := b.Apply(items, nil); err != nil {
			t.Fatal(err)
		}
	}
	keys := func(from, to int) []string {
		var ks []string
		for i := from; i < to; i++ {
			ks = append(ks, fmt.Sprintf("k%02d", i))
		}
		return ks
	}
	segs := func() string {
		t.Helper()
		if err := b.MergeNow(); err != nil {
			t.Fatal(err)
		}
		b.mu.RLock()
		defer b.mu.RUnlock()
		var out []string
		for _, m := range b.man.Segments {
			out = append(out, fmt.Sprintf("%s/%d:%d", m.Day, m.Level, m.Docs))
		}
		return fmt.Sprint(out)
	}
	found := func() string {
		t.Helper()
		ms, err := b.SearchWith("請求書", SearchOptions{Verify: true})
		if err != nil {
			t.Fatal(err)
		}
		var ks []string
		for _, m := range ms {
			ks = append(ks, m.Key)
		}
		return fmt.Sprint(ks)
	}
	put(keys(0, 5)...)
	put(keys(5, 10)...)
	c.add(24 * time.Hour)
	put("z")
	if got := segs(); got != "[2026-12-01/1:10 2026-12-02/0:1]" {
		t.Fatalf("the day merged: %s", got)
	}
	// Half gone is not enough.
	remove(keys(0, 5)...)
	if got := segs(); got != "[2026-12-01/1:10 2026-12-02/0:1 2026-12-02/0:5]" {
		t.Fatalf("half gone: %s", got)
	}
	remove("k05")
	if got := segs(); got != "[2026-12-01/1:4 2026-12-02/0:1 2026-12-02/0:5 2026-12-02/0:1]" {
		t.Fatalf("more than half gone: %s", got)
	}
	if got := found(); got != "[k06 k07 k08 k09 z]" {
		t.Fatalf("found %s", got)
	}
	remove(keys(6, 10)...)
	if got := segs(); got != "[2026-12-02/0:1 2026-12-02/0:5 2026-12-02/0:1 2026-12-02/0:4]" {
		t.Fatalf("all gone: %s", got)
	}
	if got := found(); got != "[z]" {
		t.Fatalf("found %s", got)
	}
	ents, _ := os.ReadDir(b.dir)
	if len(ents) != 5 { // the manifest and the 4 segments
		t.Fatalf("%d files", len(ents))
	}
	// After a restart the live entries are counted again.
	put(keys(20, 24)...)
	c.add(24 * time.Hour)
	put("y")
	segs()
	s.Close()
	s = newStore(t, dir, c)
	b, _ = s.Bucket("bk", true)
	remove(keys(20, 23)...)
	if got := segs(); got != "[2026-12-02/1:2 2026-12-03/0:1 2026-12-03/0:3]" { // z, k23 of z, k20-k23
		t.Fatalf("after a restart: %s", got)
	}
	if got := found(); got != "[k23 y z]" {
		t.Fatalf("found %s", got)
	}
}
