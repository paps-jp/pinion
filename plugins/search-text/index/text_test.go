// SPDX-License-Identifier: MIT OR Apache-2.0

package index

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/paps-jp/pinion/plugins/search-text/extract"
	"github.com/paps-jp/pinion/plugins/search-text/ngram"
)

// Segments written by stage 1 (format version 1, no texts) stay readable:
// they answer N-gram searches, unverified.
func TestReadsFormatV1(t *testing.T) {
	dir := t.TempDir()
	raw, err := os.ReadFile(filepath.Join("testdata", "v1.ngp"))
	if err != nil {
		t.Fatal(err)
	}
	bd := filepath.Join(dir, "b-bk")
	os.MkdirAll(bd, 0o700)
	os.WriteFile(filepath.Join(bd, "seg-0000000000000000.ngp"), raw, 0o600)
	os.WriteFile(filepath.Join(bd, "manifest.json"), []byte(fmt.Sprintf(`{"version":1,"nextSeq":1,"tokens":%d,"segments":[{"file":"seg-0000000000000000.ngp","level":0,"day":"2026-12-01","docs":4}]}`, ngram.Version)), 0o600)
	s := newStore(t, dir, &clock{t: time.Now()})
	defer s.Close()
	b, _ := s.Bucket("bk", false)
	if b.segs[0].version != 1 {
		t.Fatalf("version %d", b.segs[0].version)
	}
	ms, err := b.SearchWith("請求書", SearchOptions{Verify: true, Relevance: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != 2 || ms[0].Key != "b.html" || ms[0].Verified || ms[1].Key != "a.txt" {
		t.Fatalf("v1 search: %+v", ms)
	}
	// A new segment is version 2, and a merge copies the old entries over.
	if err := b.Apply([]Item{{Key: "e.txt", ContentType: "text/plain", Body: []byte("請求書")}}, nil); err != nil {
		t.Fatal(err)
	}
	if b.segs[1].version != formatVersion {
		t.Fatalf("new segment version %d", b.segs[1].version)
	}
	st := b.Status()
	if st.Objects != 3 || st.Skipped["too-large"] != 1 {
		t.Fatalf("status %+v", st)
	}
}

func TestVerifyCutAndNoText(t *testing.T) {
	s := newStore(t, t.TempDir(), &clock{t: time.Now()})
	defer s.Close()
	b, _ := s.Bucket("bk", true)
	long := strings.Repeat("あ", MaxStoredText/3) + " 末尾の東京都庁舎"
	items := []Item{
		// N-grams match but the words are apart: dropped when checked.
		{Key: "apart.txt", ContentType: "text/plain", Body: []byte("東京都と京都庁と都庁舎")},
		{Key: "cut.txt", ContentType: "text/plain", Body: []byte(long)},
		{Key: "ok.txt", ContentType: "text/plain", Body: []byte("東京都庁舎です")},
	}
	if err := b.Apply(items, nil); err != nil {
		t.Fatal(err)
	}
	if err := b.ApplyWith([]Item{{Key: "notext.txt", ContentType: "text/plain", Body: []byte("東京都と京都庁と都庁舎")}}, nil, ApplyOptions{NoText: true}); err != nil {
		t.Fatal(err)
	}
	plain, _ := b.Search("東京都庁舎")
	if len(plain) != 4 {
		t.Fatalf("N-grams only: %+v", plain)
	}
	ms, err := b.SearchWith("東京都庁舎", SearchOptions{Verify: true})
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, m := range ms {
		keys = append(keys, m.Key)
	}
	// cut.txt holds the term after the cut: kept, unverified; notext.txt
	// has no text: kept, unverified.
	if strings.Join(keys, ",") != "cut.txt,notext.txt,ok.txt" || ms[0].Verified || ms[1].Verified || !ms[2].Verified {
		t.Fatalf("verified search: %+v", ms)
	}
	sn, err := b.Snippets([]DocRef{{Key: "ok.txt"}, {Key: "notext.txt"}, {Key: "apart.txt"}, {Key: "missing"}}, "東京都庁舎", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(sn) != 1 || sn[DocRef{Key: "ok.txt"}].Field != extract.Body || len(sn[DocRef{Key: "ok.txt"}].Parts) != 2 || sn[DocRef{Key: "ok.txt"}].Parts[0].Text != "東京都庁舎" || !sn[DocRef{Key: "ok.txt"}].Parts[0].Hit {
		t.Fatalf("snippets: %+v", sn)
	}
}

// The day segments of a month that is over are merged into one.
func TestMonthMerge(t *testing.T) {
	c := &clock{t: time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)}
	s := newStore(t, t.TempDir(), c)
	defer s.Close()
	b, _ := s.Bucket("bk", true)
	for day := 0; day < 4; day++ {
		for k := 0; k < 3; k++ {
			key := fmt.Sprintf("d%d-%d.txt", day, k)
			if err := b.Apply([]Item{{Key: key, ContentType: "text/plain", Body: []byte("請求書 " + key)}}, nil); err != nil {
				t.Fatal(err)
			}
		}
		c.add(24 * time.Hour) // the last day is 2026-12-01
		if err := b.MergeNow(); err != nil {
			t.Fatal(err)
		}
	}
	// Days 11-28, 29 and 30 are merged into the month; 12-01 is its own.
	var levels []string
	for _, sm := range b.man.Segments {
		levels = append(levels, fmt.Sprintf("%d:%s", sm.Level, sm.Day))
	}
	if strings.Join(levels, " ") != "2:2026-11 1:2026-12-01" {
		t.Fatalf("segments: %v", levels)
	}
	ms, _ := b.Search("請求書")
	if len(ms) != 12 {
		t.Fatalf("after the month merge: %d matches", len(ms))
	}
}

// Objects skipped by older extractors for a retryable reason are listed
// to be sent again.
func TestListSkipped(t *testing.T) {
	s := newStore(t, t.TempDir(), &clock{t: time.Now()})
	defer s.Close()
	b, _ := s.Bucket("bk", true)
	items := []Item{
		{Key: "a.rtf", ContentType: "application/rtf", Body: []byte("{\rtf1 x}")},
		{Key: "b.bin", Skipped: "too-large"},
		{Key: "c.txt", ContentType: "text/plain", Body: []byte("ok text")},
		{Key: "d.sjis", ContentType: "text/plain; charset=shift_jis", Body: []byte("x")},
	}
	if err := b.Apply(items, nil); err != nil {
		t.Fatal(err)
	}
	all, more := b.ListSkipped("", false, "", 0)
	if len(all) != 3 || more || all[0].Key != "a.rtf" || all[0].Reason != extract.ReasonUnsupported {
		t.Fatalf("skipped: %+v", all)
	}
	if r, _ := b.ListSkipped("", true, "", 0); len(r) != 0 || b.Status().Retry != 0 {
		t.Fatalf("nothing to retry with the same extractors: %+v", r)
	}
	old := extract.Version
	extract.Version++
	defer func() { extract.Version = old }()
	r, _ := b.ListSkipped("", true, "", 0)
	if len(r) != 2 || r[0].Key != "a.rtf" || r[1].Key != "d.sjis" || b.Status().Retry != 2 {
		t.Fatalf("to retry: %+v", r)
	}
	if r, more := b.ListSkipped("", true, "a.rtf", 1); len(r) != 1 || r[0].Key != "d.sjis" || more {
		t.Fatalf("page: %+v %v", r, more)
	}
}

// The objects to retry are listed page by page from one collected list,
// without those that were indexed or removed meanwhile.
func TestListRetryPages(t *testing.T) {
	s := newStore(t, t.TempDir(), &clock{t: time.Now()})
	defer s.Close()
	b, _ := s.Bucket("bk", true)
	key := func(i int) string { return fmt.Sprintf("%03d.rtf", i) }
	var items []Item
	for i := range 25 {
		items = append(items, Item{Key: key(i), ContentType: "application/rtf", Body: []byte("x")})
	}
	if err := b.Apply(items, nil); err != nil {
		t.Fatal(err)
	}
	old := extract.Version
	extract.Version++
	defer func() { extract.Version = old }()
	var got []string
	after := ""
	for page := 0; ; page++ {
		r, more := b.ListSkipped("", true, after, 10)
		for _, it := range r {
			got = append(got, it.Key)
		}
		if more != (b.retryKeys != nil) {
			t.Fatalf("page %d: more %v, %d keys kept", page, more, len(b.retryKeys))
		}
		if !more {
			break
		}
		after = r[len(r)-1].Key
		if page == 0 { // 012 is indexed again, 013 becomes text, 014 is removed
			err := b.Apply([]Item{
				{Key: key(12), ContentType: "application/rtf", Body: []byte("x")},
				{Key: key(13), ContentType: "text/plain", Body: []byte("text")},
				{Key: key(14), Removed: true},
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	var want []string
	for i := range 25 {
		if i < 12 || i > 14 {
			want = append(want, key(i))
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v", got)
	}
}

// An index made with other tokens (a manifest without "tokens", or another
// version) is rebuilt: its segments are dropped and the backfill starts
// again, so Pinion sends the objects again.
func TestRebuildsOtherTokens(t *testing.T) {
	dir := t.TempDir()
	raw, err := os.ReadFile(filepath.Join("testdata", "v1.ngp"))
	if err != nil {
		t.Fatal(err)
	}
	bd := filepath.Join(dir, "b-bk")
	os.MkdirAll(bd, 0o700)
	seg := filepath.Join(bd, "seg-0000000000000000.ngp")
	os.WriteFile(seg, raw, 0o600)
	os.WriteFile(filepath.Join(bd, "manifest.json"), []byte(`{"version":1,"nextSeq":1,"backfillDone":true,"segments":[{"file":"seg-0000000000000000.ngp","level":0,"day":"2026-12-01","docs":4}]}`), 0o600)
	s := newStore(t, dir, &clock{t: time.Now()})
	b, _ := s.Bucket("bk", false)
	if st := b.Status(); st.Objects != 0 || st.BackfillDone || st.Segments != 0 {
		t.Fatalf("status %+v", st)
	}
	if _, err := os.Stat(seg); !os.IsNotExist(err) {
		t.Fatalf("old segment kept: %v", err)
	}
	// A new segment does not reuse the old name, and the next opening keeps it.
	if err := b.Apply([]Item{{Key: "e.txt", ContentType: "text/plain", Body: []byte("ラーメン")}}, nil); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s = newStore(t, dir, &clock{t: time.Now()})
	defer s.Close()
	b, _ = s.Bucket("bk", false)
	if ms, err := b.SearchWith("ラメン", SearchOptions{Verify: true}); err != nil || len(ms) != 1 {
		t.Fatalf("after reopening: %+v %v", ms, err)
	}
}
