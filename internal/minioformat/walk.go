// SPDX-License-Identifier: MIT OR Apache-2.0

package minioformat

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
)

// errStopWalk ends WalkKeys early.
var errStopWalk = errors.New("stop")

// WalkKeys calls fn for the keys of bucket that start with prefix and are
// greater than after, in S3 order (byte order of the key), until fn returns
// false. Nothing is collected: the walk reads one directory at a time and
// skips the directories that cannot hold such keys, so it starts quickly at
// any position of a bucket of any size.
//
// A key is a directory holding an xl.meta (on any drive of any set); its
// child keys are its subdirectories. Keys are sorted as the S3 API sorts
// them: the key "a" comes before "a-b", which comes before "a/b", so a
// directory "a" is visited as two items, the key "a" and the subtree "a/".
func (d *Deployment) WalkKeys(bucket, prefix, after string, fn func(key string) bool) error {
	err := d.walkDir(bucket, "", prefix, after, fn)
	if errors.Is(err, errStopWalk) {
		return nil
	}
	return err
}

func (d *Deployment) drives() []string {
	var out []string
	for _, s := range d.Sets {
		for _, dir := range s.Drives {
			if dir != "" {
				out = append(out, dir)
			}
		}
	}
	return out
}

// dirList is the sorted listing of one directory of a bucket: the names of
// its subdirectories (the candidate keys) in byte order, and the same names
// in the order of name+"/" (the subtrees). Names never contain "/".
type dirList struct {
	names []string
	subs  []int32 // indexes into names
}

// cmpSfx compares a+sa with b+sb, where sa and sb are "/" when set and ""
// otherwise, without building the strings. a and b contain no "/".
func cmpSfx(a string, as bool, b string, bs bool) int {
	n := min(len(a), len(b))
	if c := strings.Compare(a[:n], b[:n]); c != 0 {
		return c
	}
	switch {
	case len(a) > n: // b is a proper prefix of a
		if !bs || a[n] > '/' {
			return 1
		}
		return -1
	case len(b) > n:
		if !as || b[n] > '/' {
			return -1
		}
		return 1
	case as == bs:
		return 0
	case as:
		return 1
	}
	return -1
}

// readDirHook, when set (tests), is called for every directory read.
var readDirHook func(bucket, dir string)

// readDirList reads the subdirectories of dir on every drive.
func (d *Deployment) readDirList(bucket, dir string) *dirList {
	if readDirHook != nil {
		readDirHook(bucket, dir)
	}
	var names []string
	drives := d.drives()
	for _, drive := range drives {
		f, err := os.Open(filepath.Join(drive, bucket, filepath.FromSlash(dir)))
		if err != nil {
			continue
		}
		ents, _ := f.ReadDir(-1) // unsorted: sorted below once
		f.Close()
		for _, e := range ents {
			if e.IsDir() {
				names = append(names, e.Name())
			}
		}
	}
	sort.Strings(names)
	if len(drives) > 1 {
		names = slices.Compact(names)
	}
	l := &dirList{names: names, subs: make([]int32, len(names))}
	for i := range l.subs {
		l.subs[i] = int32(i)
	}
	// name+"/" orders like name except where one name is a prefix of the
	// next ("a" < "a-b" but "a-b/" < "a/"), so the subtrees are sorted on
	// their own.
	sort.Slice(l.subs, func(i, j int) bool {
		return cmpSfx(names[l.subs[i]], true, names[l.subs[j]], true) < 0
	})
	return l
}

// dirCacheMin is the size from which a directory listing is kept when
// CacheDirs is on; smaller ones are cheap to read again.
var dirCacheMin = 1024

type dirCache struct {
	mu      sync.Mutex
	max     int // names kept at most (all lists together)
	n       int
	entries map[string]*dirCacheEntry
	// empty holds the subtrees (bucket/dir) walked completely without a
	// key: with no new keys on the drives, they stay empty. MinIO leaves
	// the directories of deleted objects behind, and a listing that seeks
	// from folder to folder (the Pinion side holding the keys) would walk
	// them all again for every folder.
	empty map[string]struct{}
}

// emptyMax bounds the remembered empty subtrees (cleared when full).
const emptyMax = 1 << 20

func (c *dirCache) isEmpty(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.empty[id]
	return ok
}

func (c *dirCache) markEmpty(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.empty) >= emptyMax {
		c.empty = map[string]struct{}{}
	}
	c.empty[id] = struct{}{}
}

type dirCacheEntry struct {
	once sync.Once
	l    *dirList
}

// CacheDirs keeps the sorted listings of large directories (up to maxNames
// names in all) instead of reading and sorting them again at every walk.
// It is only for drives that receive no new keys, such as those of a
// MinIO deployment taken over by Pinion (Pinion only removes from them):
// a key added after its directory was cached is not seen. Names removed
// since are skipped by the walk. Subtrees found empty are remembered and
// not walked again.
func (d *Deployment) CacheDirs(maxNames int) {
	d.dirs = &dirCache{max: maxNames, entries: map[string]*dirCacheEntry{}, empty: map[string]struct{}{}}
}

func (d *Deployment) dirList(bucket, dir string) *dirList {
	c := d.dirs
	if c == nil {
		return d.readDirList(bucket, dir)
	}
	id := bucket + "/" + dir
	c.mu.Lock()
	e, ok := c.entries[id]
	if !ok {
		e = &dirCacheEntry{}
		c.entries[id] = e
	}
	c.mu.Unlock()
	e.once.Do(func() { e.l = d.readDirList(bucket, dir) })
	if ok {
		return e.l
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(e.l.names) < dirCacheMin {
		delete(c.entries, id)
		return e.l
	}
	if c.n+len(e.l.names) > c.max {
		// Full: start over (large directories are few; the next walks
		// cache what they use).
		c.entries, c.n = map[string]*dirCacheEntry{}, 0
		if len(e.l.names) > c.max {
			return e.l
		}
		c.entries[id] = e
	}
	c.n += len(e.l.names)
	return e.l
}

// walkDir walks the keys under the directory dir ("" is the bucket; else a
// key path without a trailing slash). A directory's entries are visited as
// two sorted sequences merged: the keys (name) and the subtrees (name+"/").
func (d *Deployment) walkDir(bucket, dir, prefix, after string, fn func(string) bool) error {
	l := d.dirList(bucket, dir)
	base := ""
	if dir != "" {
		base = dir + "/"
	}
	// Skip what sorts before after: binary search on each sequence.
	oi := sort.Search(len(l.names), func(i int) bool { return base+l.names[i] > after })
	si := sort.Search(len(l.subs), func(i int) bool {
		sk := base + l.names[l.subs[i]] + "/"
		// The subtree holds keys > after unless it sorts before after
		// entirely. after = sortKey+"\xff..." (a seek past the subtree) is
		// past every key in it: 0xFF never appears in UTF-8.
		return sk > after || strings.HasPrefix(after, sk) && !strings.HasPrefix(after[len(sk):], "\xff")
	})
	for oi < len(l.names) || si < len(l.subs) {
		if si < len(l.subs) && (oi == len(l.names) || cmpSfx(l.names[l.subs[si]], true, l.names[oi], false) < 0) {
			k := base + l.names[l.subs[si]]
			si++
			s := k + "/"
			switch {
			case strings.HasPrefix(s, prefix) || strings.HasPrefix(prefix, s):
			case s > prefix:
				return nil // past the prefix: nothing later can match
			default:
				continue
			}
			if d.dirs == nil {
				if err := d.walkDir(bucket, k, prefix, after, fn); err != nil {
					return err
				}
				continue
			}
			id := bucket + "/" + k
			if d.dirs.isEmpty(id) {
				continue
			}
			// Whole subtree: after sorts before it and prefix covers it.
			whole := after < s && strings.HasPrefix(s, prefix)
			found := false
			if err := d.walkDir(bucket, k, prefix, after, func(key string) bool { found = true; return fn(key) }); err != nil {
				return err
			}
			if whole && !found {
				d.dirs.markEmpty(id)
			}
			continue
		}
		k := base + l.names[oi]
		oi++
		if k <= after {
			continue
		}
		if !strings.HasPrefix(k, prefix) {
			if k > prefix && !strings.HasPrefix(prefix, k) {
				return nil
			}
			continue
		}
		if !d.isObject(bucket, k) {
			continue
		}
		if !fn(k) {
			return errStopWalk
		}
	}
	return nil
}

// isObject reports whether some drive has an xl.meta for key.
func (d *Deployment) isObject(bucket, key string) bool {
	for _, drive := range d.drives() {
		if _, err := os.Stat(filepath.Join(drive, bucket, filepath.FromSlash(key), "xl.meta")); err == nil {
			return true
		}
	}
	return false
}
