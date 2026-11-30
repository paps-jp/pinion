// SPDX-License-Identifier: MIT OR Apache-2.0

package minioformat

import (
	"io/fs"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/paps-jp/pinion/internal/minioformat/minioformattest"
)

func TestCmpSfx(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	alpha := []byte("a-.0_zÿ")
	word := func() string {
		b := make([]byte, r.Intn(4))
		for i := range b {
			b[i] = alpha[r.Intn(len(alpha))]
		}
		return string(b)
	}
	sfx := func(b bool) string {
		if b {
			return "/"
		}
		return ""
	}
	for range 20000 {
		a, b := word(), word()
		as, bs := r.Intn(2) == 0, r.Intn(2) == 0
		if got, want := cmpSfx(a, as, b, bs), strings.Compare(a+sfx(as), b+sfx(bs)); got != want {
			t.Fatalf("cmpSfx(%q,%v,%q,%v) = %d, want %d", a, as, b, bs, got, want)
		}
	}
}

// A seek past a subtree (after = "dir/" + 0xFF) does not read it.
func TestWalkSkipsSeekedSubtree(t *testing.T) {
	d, err := Open(minioformattest.Drives(t, filepath.Join(minioformattest.Dir(t), "obs1")))
	if err != nil {
		t.Fatal(err)
	}
	var read []string
	readDirHook = func(_, dir string) { read = append(read, dir) }
	defer func() { readDirHook = nil }()
	var first string
	d.WalkKeys("obs", "", "sort/p/\xff", func(k string) bool { first = k; return false })
	for _, dir := range read {
		if dir == "sort/p" || strings.HasPrefix(dir, "sort/p/") {
			t.Errorf("read %q after seeking past it (reads %q)", dir, read)
		}
	}
	if first == "" || first <= "sort/p/\xff" {
		t.Errorf("first key %q", first)
	}
}

// copyTree copies a capture so keys can be removed from it.
func copyTree(t *testing.T, src string) string {
	t.Helper()
	dst := t.TempDir()
	err := filepath.WalkDir(src, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		out := filepath.Join(dst, rel)
		if e.IsDir() {
			return os.MkdirAll(out, 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(out, b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	return dst
}

// With the directory cache on, walks return the same keys, read each
// directory once, and skip keys removed after their directory was cached.
func TestWalkCacheDirs(t *testing.T) {
	old := dirCacheMin
	dirCacheMin = 0
	defer func() { dirCacheMin = old }()
	capture := filepath.Join(minioformattest.Dir(t), "obs1")
	src := minioformattest.Drives(t, capture)
	var drives []string
	for _, dr := range src {
		drives = append(drives, copyTree(t, dr))
	}
	plain, err := Open(drives)
	if err != nil {
		t.Fatal(err)
	}
	cached, _ := Open(drives)
	cached.CacheDirs(1 << 20)
	reads := map[string]int{}
	readDirHook = func(b, dir string) { reads[b+"/"+dir]++ }
	defer func() { readDirHook = nil }()

	walk := func(d *Deployment, prefix, after string) []string {
		var out []string
		d.WalkKeys("obs", prefix, after, func(k string) bool { out = append(out, k); return true })
		return out
	}
	all := walk(plain, "", "")
	for _, prefix := range []string{"", "sort/", "dir/n"} {
		for _, after := range append([]string{"", "sort/p/\xff"}, all...) {
			if got, want := walk(cached, prefix, after), walk(plain, prefix, after); !reflect.DeepEqual(got, want) {
				t.Fatalf("prefix %q after %q\n got %q\nwant %q", prefix, after, got, want)
			}
		}
	}
	clear(reads)
	walk(cached, "", "")
	if len(reads) != 0 {
		t.Errorf("cached walk read %v", reads)
	}

	// Remove a key (as the takeover conversion does) on every drive.
	victim := "dir/nested/key.bin"
	for _, dr := range drives {
		os.RemoveAll(filepath.Join(dr, "obs", filepath.FromSlash(victim)))
	}
	got := walk(cached, "", "")
	var want []string
	for _, k := range all {
		if k != victim {
			want = append(want, k)
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("after removal\n got %q\nwant %q", got, want)
	}

	// A full cache starts over instead of growing.
	small, _ := Open(drives)
	small.CacheDirs(3)
	if got := walk(small, "", ""); !reflect.DeepEqual(got, want) {
		t.Fatalf("small cache: %q", got)
	}
	if small.dirs.n > 3 {
		t.Errorf("cache holds %d names, max 3", small.dirs.n)
	}
}

// Subtrees without keys (MinIO leaves the directories of deleted objects)
// are walked once; a subtree only partly walked is never taken as empty.
func TestWalkRemembersEmptySubtrees(t *testing.T) {
	capture := filepath.Join(minioformattest.Dir(t), "obs1")
	var drives []string
	for _, dr := range minioformattest.Drives(t, capture) {
		drives = append(drives, copyTree(t, dr))
	}
	for _, dr := range drives {
		for _, dir := range []string{"aaa-empty/x/y", "aaa-empty/z", "dir/zz-empty/q"} {
			if err := os.MkdirAll(filepath.Join(dr, "obs", filepath.FromSlash(dir)), 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}
	plain, _ := Open(drives)
	d, _ := Open(drives)
	d.CacheDirs(1 << 20)
	walk := func(d *Deployment, prefix, after string) []string {
		var out []string
		d.WalkKeys("obs", prefix, after, func(k string) bool { out = append(out, k); return true })
		return out
	}
	all := walk(plain, "", "")

	// Partial walks first: after inside a subtree, and a prefix inside one.
	for _, after := range all {
		walk(d, "", after)
	}
	walk(d, "dir/nested/", "")
	if got := walk(d, "", ""); !reflect.DeepEqual(got, all) {
		t.Fatalf("after partial walks\n got %q\nwant %q", got, all)
	}
	for _, prefix := range []string{"", "dir/", "sort/p/"} {
		if got, want := walk(d, prefix, ""), walk(plain, prefix, ""); !reflect.DeepEqual(got, want) {
			t.Fatalf("prefix %q\n got %q\nwant %q", prefix, got, want)
		}
	}

	var reads []string
	readDirHook = func(_, dir string) { reads = append(reads, dir) }
	defer func() { readDirHook = nil }()
	walk(d, "", "")
	for _, dir := range reads {
		if strings.Contains(dir, "empty") {
			t.Errorf("walked the empty subtree %q again", dir)
		}
	}
}
