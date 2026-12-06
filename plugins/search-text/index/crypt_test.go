// SPDX-License-Identifier: MIT OR Apache-2.0

package index

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The words of the encrypted test objects; none may appear in the files.
var secretWords = []string{"機密の請求書", "quarterly revenue", "社外秘メモ"}

func encryptedItems(n int) []Item {
	var items []Item
	for i := 0; i < n; i++ {
		items = append(items, Item{Key: fmt.Sprintf("secret/%03d.txt", i), ContentType: "text/plain", Modified: int64(i),
			Body: []byte(fmt.Sprintf("%s %s %s %d", secretWords[0], secretWords[1], secretWords[2], i))})
	}
	return items
}

// assertSealed fails when a file of the bucket's index holds a word of the
// objects. Object keys are not secret (server-side encryption leaves them
// in the file names too); the manifest keeps the backfill's last key.
func assertSealed(t *testing.T, dir string) {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	segs := 0
	for _, e := range ents {
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range secretWords {
			if bytes.Contains(raw, []byte(w)) {
				t.Fatalf("%s holds %q", e.Name(), w)
			}
		}
		if strings.HasSuffix(e.Name(), ".ngp") {
			segs++
			if bytes.Equal(raw[8:16], make([]byte, 8)) {
				t.Fatalf("%s is not encrypted", e.Name())
			}
		}
	}
	if segs == 0 {
		t.Fatal("no segment")
	}
}

func TestEncryptedIndex(t *testing.T) {
	dir := t.TempDir()
	key := bytes.Repeat([]byte{1}, KeySize)
	c := &clock{t: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
	s := newStore(t, dir, c)
	defer func() { s.Close() }()
	b, err := s.BucketKey("b", true, key)
	if err != nil {
		t.Fatal(err)
	}
	items := encryptedItems(30)
	// Small segments of one day, merged: every write path is encrypted.
	for i := 0; i < len(items); i += 10 {
		if err := b.Apply(items[i:i+10], &Backfill{After: items[i+9].Key, Done: i+10 == len(items)}); err != nil {
			t.Fatal(err)
		}
	}
	c.add(24 * time.Hour) // the day is over: its segments merge
	if err := b.MergeNow(); err != nil {
		t.Fatal(err)
	}
	if st := b.Status(); st.Segments != 1 {
		t.Fatalf("not merged: %+v", st)
	}
	find := func(b *Bucket) int {
		t.Helper()
		ms, err := b.SearchWith("機密の請求書", SearchOptions{Verify: true})
		if err != nil {
			t.Fatal(err)
		}
		return len(ms)
	}
	if n := find(b); n != 30 {
		t.Fatalf("found %d, want 30", n)
	}
	sn, err := b.Snippets([]DocRef{{Key: "secret/007.txt"}}, "quarterly revenue", 10)
	if err != nil || len(sn) != 1 {
		t.Fatalf("snippets %v %v", sn, err)
	}
	bdir := filepath.Join(dir, dirName("b"))
	assertSealed(t, bdir)
	raw, _ := os.ReadFile(filepath.Join(bdir, "manifest.json"))
	if !strings.Contains(string(raw), `"keyCheck": "`+keyCheck(key)+`"`) {
		t.Fatalf("manifest %s", raw)
	}

	// The same key opens it again.
	s.Close()
	s, _ = Open(dir, nil)
	b, err = s.BucketKey("b", true, key)
	if err != nil {
		t.Fatal(err)
	}
	if n := find(b); n != 30 || !b.Status().BackfillDone {
		t.Fatalf("reopened: found %d, %+v", n, b.Status())
	}

	// Another key (the bucket's KMS key changed) rebuilds it, as does no
	// key (the bucket is no longer encrypted); the open index is replaced.
	other := bytes.Repeat([]byte{2}, KeySize)
	b2, err := s.BucketKey("b", false, other)
	if err != nil {
		t.Fatal(err)
	}
	if b2 == b || b2.Status().BackfillDone || b2.Status().Objects != 0 {
		t.Fatalf("another key: %+v", b2.Status())
	}
	if err := b2.Apply(items[:1], &Backfill{Done: true}); err != nil {
		t.Fatal(err)
	}
	assertSealed(t, bdir)
	b3, err := s.BucketKey("b", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if b3.Status().BackfillDone || b3.Status().Objects != 0 {
		t.Fatalf("no key: %+v", b3.Status())
	}
	if err := b3.Apply(items[:1], &Backfill{Done: true}); err != nil {
		t.Fatal(err)
	}
	// From plain to encrypted again.
	b4, err := s.BucketKey("b", false, key)
	if err != nil {
		t.Fatal(err)
	}
	if b4.Status().Objects != 0 {
		t.Fatalf("plain to encrypted: %+v", b4.Status())
	}
	if _, err := s.BucketKey("b", false, []byte("short")); !errors.Is(err, ErrKeySize) {
		t.Fatalf("short key: %v", err)
	}
	if err := b4.Apply(items[:2], &Backfill{Done: true}); err != nil {
		t.Fatal(err)
	}
	// A status without the key reports the open index as it is, and does
	// not open (or rebuild) an encrypted index that is not open.
	if got, err := s.BucketAsIs("b"); err != nil || got != b4 {
		t.Fatalf("as is (open): %v %v", got, err)
	}
	s.Close()
	s, _ = Open(dir, nil)
	if got, err := s.BucketAsIs("b"); err != nil || got != nil {
		t.Fatalf("as is (closed, encrypted): %v %v", got, err)
	}
	if b, err = s.BucketKey("b", false, key); err != nil || b.Status().Objects != 2 {
		t.Fatalf("after a status without the key: %+v %v", b.Status(), err)
	}
	if got, err := s.BucketAsIs("none"); err != nil || got != nil {
		t.Fatalf("as is (no index): %v %v", got, err)
	}
}

// A segment does not open without its key or with another one, and a
// changed byte of an encrypted part is damage.
func TestEncryptedSegment(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "s.ngp")
	key := bytes.Repeat([]byte{3}, KeySize)
	docs, rows := build(encryptedItems(5), ApplyOptions{})
	if err := writeSegment(path, docs, rows, key); err != nil {
		t.Fatal(err)
	}
	for _, k := range [][]byte{nil, bytes.Repeat([]byte{4}, KeySize)} {
		if _, err := openSegment(path, k); !errors.Is(err, ErrCorrupt) {
			t.Fatalf("opened with key %x: %v", k, err)
		}
	}
	s, err := openSegment(path, key)
	if err != nil {
		t.Fatal(err)
	}
	if s.ndocs != 5 {
		t.Fatalf("%d docs", s.ndocs)
	}
	s.close()
	// A plain segment does not open with a key.
	plain := filepath.Join(dir, "p.ngp")
	if err := writeSegment(plain, docs, rows, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := openSegment(plain, key); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("plain segment opened with a key: %v", err)
	}
	// A changed byte of a sealed part is damage.
	raw, _ := os.ReadFile(path)
	raw[20] ^= 1
	os.WriteFile(path, raw, 0o600)
	s, err = openSegment(path, key)
	if err == nil {
		_, _, err = s.textRecord(0)
		s.close()
	}
	if !errors.Is(err, ErrCorrupt) {
		t.Fatalf("changed byte: %v", err)
	}
}
