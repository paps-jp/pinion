// SPDX-License-Identifier: MIT OR Apache-2.0

package objmeta

import (
	"maps"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/paps-jp/pinion/internal/storage"
)

// Entry is the listing data kept in memory for each key.
type Entry struct {
	Key       string
	Size      int64
	ETag      string
	ModTime   time.Time
	VersionID string
	// Deleted reports that the latest version is a delete marker.
	Deleted bool
	// ContentType, UserMeta and Tags serve metadata search (pinion search);
	// they are rebuilt from the object metadata like the rest of the index.
	ContentType string
	UserMeta    map[string]string
	Tags        map[string]string
}

// EntryOf summarizes the latest version of m (which must have versions).
func EntryOf(m *Meta) Entry {
	l := m.Versions[0]
	return Entry{Key: m.Key, Size: l.Size, ETag: l.ETag, ModTime: l.ModTime, Deleted: l.DeleteMarker, VersionID: l.VersionID,
		ContentType: l.ContentType, UserMeta: maps.Clone(l.UserMeta), Tags: maps.Clone(l.Tags)}
}

// Info converts the entry to a listing ObjectInfo.
func (e Entry) Info(bucket string) storage.ObjectInfo {
	return storage.ObjectInfo{Bucket: bucket, Key: e.Key, Size: e.Size, ETag: e.ETag, ModTime: e.ModTime,
		DeleteMarker: e.Deleted, VersionID: e.VersionID, IsLatest: true,
		ContentType: e.ContentType, UserMeta: e.UserMeta, Tags: e.Tags}
}

// Index is a sorted in-memory key index for one bucket. It is rebuilt from
// the object metadata on startup, so it never needs to be persisted.
type Index struct {
	mu sync.RWMutex
	e  []Entry
}

func (x *Index) find(key string) (int, bool) {
	i := sort.Search(len(x.e), func(i int) bool { return x.e[i].Key >= key })
	return i, i < len(x.e) && x.e[i].Key == key
}

// Put inserts or replaces an entry.
func (x *Index) Put(e Entry) {
	x.mu.Lock()
	defer x.mu.Unlock()
	i, ok := x.find(e.Key)
	if ok {
		x.e[i] = e
		return
	}
	x.e = append(x.e, Entry{})
	copy(x.e[i+1:], x.e[i:])
	x.e[i] = e
}

// Del removes a key.
func (x *Index) Del(key string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if i, ok := x.find(key); ok {
		x.e = append(x.e[:i], x.e[i+1:]...)
	}
}

// Get returns the entry of key.
func (x *Index) Get(key string) (Entry, bool) {
	x.mu.RLock()
	defer x.mu.RUnlock()
	if i, ok := x.find(key); ok {
		return x.e[i], true
	}
	return Entry{}, false
}

// Len returns the number of keys (delete markers included).
func (x *Index) Len() int {
	x.mu.RLock()
	defer x.mu.RUnlock()
	return len(x.e)
}

// List returns up to limit entries with prefix whose key is > after. Keys
// whose latest version is a delete marker are skipped unless includeDeleted
// is set.
func (x *Index) List(prefix, after string, limit int, includeDeleted bool) []Entry {
	x.mu.RLock()
	defer x.mu.RUnlock()
	var i int
	if prefix > after {
		i = sort.Search(len(x.e), func(i int) bool { return x.e[i].Key >= prefix })
	} else {
		i = sort.Search(len(x.e), func(i int) bool { return x.e[i].Key > after })
	}
	var out []Entry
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

// Load replaces the content with unsorted entries.
func (x *Index) Load(es []Entry) {
	sort.Slice(es, func(i, j int) bool { return es[i].Key < es[j].Key })
	x.mu.Lock()
	x.e = es
	x.mu.Unlock()
}

// Usage sums the latest, non-deleted versions.
func (x *Index) Usage() (objects, bytes int64) {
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
