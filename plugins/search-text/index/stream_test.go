// SPDX-License-Identifier: MIT OR Apache-2.0

package index

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func relBucket(t *testing.T, c *clock) (*Store, *Bucket) {
	t.Helper()
	s := newStore(t, t.TempDir(), c)
	b, err := s.Bucket("bk", true)
	if err != nil {
		t.Fatal(err)
	}
	day := c.now().Unix()
	for batch := 0; batch < 3; batch++ {
		var items []Item
		for i := 0; i < 6; i++ {
			n := batch*6 + i
			body := "請求書の写し"
			if n%3 == 0 {
				body = "今月の請求書類"
			}
			items = append(items, Item{Key: fmt.Sprintf("d%02d.txt", n), ContentType: "text/plain", Body: []byte(body), Modified: (day + int64(n%5)*60) * 1e9})
		}
		if err := b.Apply(items, nil); err != nil {
			t.Fatal(err)
		}
	}
	return s, b
}

func keysOf(pg Page) []string {
	var out []string
	for _, om := range pg.Objects {
		out = append(out, om.Docs[0].Key)
	}
	return out
}

// The pages of a cursor go on with the ranking of the first page: on the
// index as it was then, though objects were written and removed and
// segments merged in between, without repeating or skipping an object.
// The segments a merge replaced are kept until the cursor is dropped,
// which is not on the last page: a caller that read ahead may ask again
// from an earlier offset.
func TestSearchPageCursorKeepsItsIndex(t *testing.T) {
	defer func(idle time.Duration) { streamIdle = idle }(streamIdle)
	c := &clock{t: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
	s, b := relBucket(t, c)
	defer s.Close()
	rel := SearchOptions{Verify: true, Relevance: true}
	ms, err := b.SearchWith("請求書", rel)
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, w := range wholeObjects(ms, 1) {
		want = append(want, strings.Fields(w)[0])
	}
	if len(want) != 18 {
		t.Fatalf("%d objects: %v", len(want), want)
	}
	pg, err := b.SearchPage("請求書", rel, PageOptions{Limit: 4})
	if err != nil || !pg.More || pg.Cursor == "" {
		t.Fatalf("first page: %+v %v", pg, err)
	}
	got := keysOf(pg)
	cur := pg.Cursor
	var old []string
	for _, sg := range b.segs {
		old = append(old, sg.path)
	}

	// The index changes: new objects that rank first (title), one removed,
	// and the segments merged once the day is over.
	if err := b.Apply([]Item{{Key: "d05.txt", Removed: true},
		{Key: "a-new.html", ContentType: "text/html", Body: []byte("<title>請求書</title><p>請求書</p>"), Modified: c.now().Unix() * 1e9}}, nil); err != nil {
		t.Fatal(err)
	}
	c.add(25 * time.Hour)
	if err := b.MergeNow(); err != nil {
		t.Fatal(err)
	}
	for _, p := range old {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("a segment the cursor reads is gone: %v", err)
		}
	}
	if len(b.segs) >= len(old) {
		t.Fatalf("not merged: %d segments", len(b.segs))
	}

	// Without the cursor the next page is of the changed index.
	np, err := b.SearchPage("請求書", rel, PageOptions{Offset: len(got), Limit: 4})
	if err != nil || strings.Join(keysOf(np), ",") == strings.Join(want[4:8], ",") {
		t.Fatalf("the changed index pages alike: %v %v", keysOf(np), err)
	}
	// With it, the pages go on with the first ranking.
	for n := 0; pg.More; n++ {
		if pg, err = b.SearchPage("請求書", rel, PageOptions{Offset: len(got), Limit: 4, Cursor: cur}); err != nil {
			t.Fatal(err)
		}
		if pg.Cursor != cur {
			t.Fatalf("page %d: cursor %q, want %q", n, pg.Cursor, cur)
		}
		got = append(got, keysOf(pg)...)
		if n > 20 {
			t.Fatal("pages do not end")
		}
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("pages:\n got %v\nwant %v", got, want)
	}
	// After the last page an earlier page still comes from the first
	// ranking, though the index changed (here: the second page).
	if pg, err = b.SearchPage("請求書", rel, PageOptions{Offset: 4, Limit: 4, Cursor: cur}); err != nil || pg.Cursor != cur ||
		strings.Join(keysOf(pg), ",") != strings.Join(want[4:8], ",") {
		t.Fatalf("an earlier page after the last: %v %q %v", keysOf(pg), pg.Cursor, err)
	}
	for _, p := range old {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("a segment the cursor reads is gone: %v", err)
		}
	}
	// Dropped once not used for streamIdle; the old segments go with it.
	b.cacheMu.Lock()
	streamIdle = 20 * time.Millisecond
	b.streams[cur].timer.Reset(streamIdle)
	b.cacheMu.Unlock()
	waitGone(t, old)
	if hasStream(b, cur) {
		t.Fatal("cursor kept past its time")
	}

	// A page asked again from an earlier offset comes from what the cursor
	// ranked already.
	first, err := b.SearchPage("請求書", rel, PageOptions{Limit: 3})
	if err != nil {
		t.Fatal(err)
	}
	again, err := b.SearchPage("請求書", rel, PageOptions{Limit: 3, Offset: 6, Cursor: first.Cursor})
	if err != nil {
		t.Fatal(err)
	}
	back, err := b.SearchPage("請求書", rel, PageOptions{Limit: 3, Offset: 1, Cursor: first.Cursor})
	if err != nil {
		t.Fatal(err)
	}
	plain, _ := b.SearchPage("請求書", rel, PageOptions{Limit: 3, Offset: 6})
	plainBack, _ := b.SearchPage("請求書", rel, PageOptions{Limit: 3, Offset: 1})
	if fmt.Sprint(keysOf(again)) != fmt.Sprint(keysOf(plain)) || fmt.Sprint(keysOf(back)) != fmt.Sprint(keysOf(plainBack)) {
		t.Fatalf("offsets with a cursor: %v %v, without %v %v", keysOf(again), keysOf(back), keysOf(plain), keysOf(plainBack))
	}
}

func streamCount(b *Bucket) int {
	b.cacheMu.Lock()
	defer b.cacheMu.Unlock()
	return len(b.streams)
}

// hasStream reports whether cursor id is kept (without using it).
func hasStream(b *Bucket, id string) bool {
	b.cacheMu.Lock()
	defer b.cacheMu.Unlock()
	return b.streams[id] != nil
}

func waitGone(t *testing.T, paths []string) {
	t.Helper()
	for i := 0; ; i++ {
		left := 0
		for _, p := range paths {
			if _, err := os.Stat(p); err == nil {
				left++
			}
		}
		if left == 0 {
			return
		}
		if i == 200 {
			t.Fatalf("%d replaced segments are still there", left)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A cursor that is unknown, of another query or other options, is
// ignored: the page is the one without it.
func TestSearchPageCursorIgnored(t *testing.T) {
	c := &clock{t: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
	s, b := relBucket(t, c)
	defer s.Close()
	rel := SearchOptions{Verify: true, Relevance: true}
	pg, err := b.SearchPage("請求書類", rel, PageOptions{Limit: 2})
	if err != nil || pg.Cursor == "" {
		t.Fatalf("%+v %v", pg, err)
	}
	for _, tc := range []struct {
		term   string
		o      SearchOptions
		cursor string
	}{
		{"請求書", rel, "unknown"},
		{"請求書", rel, pg.Cursor},
		{"請求書類", SearchOptions{Relevance: true}, pg.Cursor},
		{"請求書類", SearchOptions{Verify: true, Relevance: true, Dedupe: true}, pg.Cursor},
	} {
		with, err := b.SearchPage(tc.term, tc.o, PageOptions{Limit: 3, Offset: 2, Cursor: tc.cursor})
		if err != nil {
			t.Fatal(err)
		}
		without, err := b.SearchPage(tc.term, tc.o, PageOptions{Limit: 3, Offset: 2})
		if err != nil {
			t.Fatal(err)
		}
		if fmt.Sprint(keysOf(with)) != fmt.Sprint(keysOf(without)) || with.Cursor == tc.cursor {
			t.Fatalf("%s %+v %q: %v (cursor %q), want %v", tc.term, tc.o, tc.cursor, keysOf(with), with.Cursor, keysOf(without))
		}
	}
	// In key order there is no cursor.
	if kp, err := b.SearchPage("請求書", SearchOptions{Verify: true}, PageOptions{Limit: 2}); err != nil || !kp.More || kp.Cursor != "" {
		t.Fatalf("key order: %+v %v", kp, err)
	}
}

// Cursors are dropped after streamIdle without a page, beyond maxStreams
// (the least recently used first), and when the index is closed.
func TestSearchPageCursorBounds(t *testing.T) {
	defer func(idle time.Duration, n int) { streamIdle, maxStreams = idle, n }(streamIdle, maxStreams)
	c := &clock{t: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
	s, b := relBucket(t, c)
	defer s.Close()
	rel := SearchOptions{Verify: true, Relevance: true}
	count := func() int { return streamCount(b) }

	maxStreams = 3
	var curs []string
	for i := 0; i < 4; i++ {
		pg, err := b.SearchPage("請求書", rel, PageOptions{Limit: 1})
		if err != nil || pg.Cursor == "" {
			t.Fatal(pg, err)
		}
		curs = append(curs, pg.Cursor)
		if i == 0 {
			continue
		}
		// The first cursor is used again, so the second is the oldest.
		if _, err := b.SearchPage("請求書", rel, PageOptions{Limit: 1, Offset: 1, Cursor: curs[0]}); err != nil {
			t.Fatal(err)
		}
	}
	if n := count(); n != 3 {
		t.Fatalf("%d cursors, want 3", n)
	}
	if b.findStream(curs[1], streamKey(mustQuery(t, "請求書"), "請求書", rel)) != nil || b.findStream(curs[0], streamKey(mustQuery(t, "請求書"), "請求書", rel)) == nil {
		t.Fatal("not the least recently used cursor dropped")
	}

	streamIdle = 30 * time.Millisecond
	pg, err := b.SearchPage("請求書", rel, PageOptions{Limit: 1})
	if err != nil || pg.Cursor == "" {
		t.Fatal(pg, err)
	}
	for i := 0; hasStream(b, pg.Cursor) || count() != 2; i++ {
		if i == 300 {
			t.Fatalf("%d cursors; the one past its time is kept", count())
		}
		time.Sleep(10 * time.Millisecond)
	}
	streamIdle = time.Minute
	if pg, err = b.SearchPage("請求書", rel, PageOptions{Limit: 1}); err != nil || pg.Cursor == "" {
		t.Fatal(pg, err)
	}
	b.cacheMu.Lock()
	held := b.streams[pg.Cursor].held
	b.cacheMu.Unlock()
	s.Close()
	if n := count(); n != 0 {
		t.Fatalf("%d cursors after close", n)
	}
	for _, sg := range held {
		if n := sg.readers.Load(); n != 0 {
			t.Fatalf("a segment still has %d readers after close", n)
		}
	}
}

func mustQuery(t *testing.T, term string) query {
	t.Helper()
	q, ok := queryOf(term)
	if !ok {
		t.Fatal("no query")
	}
	return q
}
