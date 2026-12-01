// SPDX-License-Identifier: MIT OR Apache-2.0

package index

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/paps-jp/pinion/plugins/search-text/extract"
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
	os.WriteFile(filepath.Join(bd, "manifest.json"), []byte(`{"version":1,"nextSeq":1,"segments":[{"file":"seg-0000000000000000.ngp","level":0,"day":"2026-12-01","docs":4}]}`), 0o600)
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
	sn, err := b.Snippets([]string{"ok.txt", "notext.txt", "apart.txt", "missing"}, "東京都庁舎", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(sn) != 1 || sn["ok.txt"].Field != extract.Body || len(sn["ok.txt"].Parts) != 2 || sn["ok.txt"].Parts[0].Text != "東京都庁舎" || !sn["ok.txt"].Parts[0].Hit {
		t.Fatalf("snippets: %+v", sn)
	}
}
