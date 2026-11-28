// SPDX-License-Identifier: MIT OR Apache-2.0

package disk

import (
	"sort"
	"strings"
	"sync"
	"time"
)

// entry is the listing data kept in memory for each object.
type entry struct {
	Key       string
	Size      int64
	ETag      string
	ModTime   time.Time
	VersionID string
	// Deleted reports that the latest version is a delete marker.
	Deleted bool
}

// index is a sorted in-memory key index for one bucket. It is rebuilt from
// the object metadata on startup, so it never needs to be persisted.
//
// P0 uses a sorted slice; a persistent LSM index (Pebble) is planned so that
// startup stays fast with very large buckets.
type index struct {
	mu sync.RWMutex
	e  []entry
}

func (x *index) find(key string) (int, bool) {
	i := sort.Search(len(x.e), func(i int) bool { return x.e[i].Key >= key })
	return i, i < len(x.e) && x.e[i].Key == key
}

func (x *index) put(e entry) {
	x.mu.Lock()
	defer x.mu.Unlock()
	i, ok := x.find(e.Key)
	if ok {
		x.e[i] = e
		return
	}
	x.e = append(x.e, entry{})
	copy(x.e[i+1:], x.e[i:])
	x.e[i] = e
}

func (x *index) del(key string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if i, ok := x.find(key); ok {
		x.e = append(x.e[:i], x.e[i+1:]...)
	}
}

func (x *index) get(key string) (entry, bool) {
	x.mu.RLock()
	defer x.mu.RUnlock()
	if i, ok := x.find(key); ok {
		return x.e[i], true
	}
	return entry{}, false
}

func (x *index) len() int {
	x.mu.RLock()
	defer x.mu.RUnlock()
	return len(x.e)
}

// list returns up to limit entries with prefix whose key is > after.
// Keys whose latest version is a delete marker are skipped unless
// includeDeleted is set.
func (x *index) list(prefix, after string, limit int, includeDeleted bool) []entry {
	x.mu.RLock()
	defer x.mu.RUnlock()
	var i int
	if prefix > after {
		i = sort.Search(len(x.e), func(i int) bool { return x.e[i].Key >= prefix })
	} else {
		i = sort.Search(len(x.e), func(i int) bool { return x.e[i].Key > after })
	}
	var out []entry
	for ; i < len(x.e) && len(out) < limit; i++ {
		if !strings.HasPrefix(x.e[i].Key, prefix) {
			break
		}
		if x.e[i].Deleted && !includeDeleted {
			continue
		}
		out = append(out, x.e[i])
	}
	return out
}

// load replaces the content with unsorted entries.
func (x *index) load(es []entry) {
	sort.Slice(es, func(i, j int) bool { return es[i].Key < es[j].Key })
	x.mu.Lock()
	x.e = es
	x.mu.Unlock()
}

// usage sums the latest, non-deleted versions.
func (x *index) usage() (objects, bytes int64) {
	x.mu.RLock()
	defer x.mu.RUnlock()
	for _, e := range x.e {
		if !e.Deleted {
			objects++
			bytes += e.Size
		}
	}
	return objects, bytes
}
