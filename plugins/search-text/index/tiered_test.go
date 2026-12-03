// SPDX-License-Identifier: MIT OR Apache-2.0

package index

import (
	"fmt"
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
