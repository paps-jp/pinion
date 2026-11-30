// SPDX-License-Identifier: MIT OR Apache-2.0

package minioformat

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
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

// walkItem is an entry of a directory: an object key or a subtree (sort
// key ending with "/").
type walkItem struct {
	sortKey string
	key     string // the object key, or the subtree's directory key
	subtree bool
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

// walkDir walks the keys under the directory dir ("" is the bucket; else a
// key path without a trailing slash).
func (d *Deployment) walkDir(bucket, dir, prefix, after string, fn func(string) bool) error {
	names := map[string]bool{}
	for _, drive := range d.drives() {
		ents, err := os.ReadDir(filepath.Join(drive, bucket, filepath.FromSlash(dir)))
		if err != nil {
			continue
		}
		for _, e := range ents {
			if e.IsDir() {
				names[e.Name()] = true
			}
		}
	}
	items := make([]walkItem, 0, 2*len(names))
	for n := range names {
		k := n
		if dir != "" {
			k = dir + "/" + n
		}
		items = append(items, walkItem{sortKey: k, key: k}, walkItem{sortKey: k + "/", key: k, subtree: true})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].sortKey < items[j].sortKey })
	// Skip what sorts before after: binary search on the sort keys.
	start := sort.Search(len(items), func(i int) bool {
		it := items[i]
		if it.subtree { // the subtree holds keys > after unless it sorts before after entirely
			// after = sortKey+"\xff..." (a seek past the subtree) is past
			// every key in it: 0xFF never appears in UTF-8.
			return it.sortKey > after || strings.HasPrefix(after, it.sortKey) && !strings.HasPrefix(after[len(it.sortKey):], "\xff")
		}
		return it.sortKey > after
	})
	for _, it := range items[start:] {
		if it.subtree {
			s := it.sortKey
			switch {
			case strings.HasPrefix(s, prefix) || strings.HasPrefix(prefix, s):
			case s > prefix:
				return nil // past the prefix: nothing later can match
			default:
				continue
			}
			if err := d.walkDir(bucket, it.key, prefix, after, fn); err != nil {
				return err
			}
			continue
		}
		k := it.key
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
