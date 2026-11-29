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
	// Whiteout marks a key without versions that only hides the key of a
	// MinIO deployment underneath (Meta.LowerHidden). It is never listed
	// (except by ListAll) and not counted by Usage.
	Whiteout bool
}

// EntryOf summarizes the latest version of m. A meta without versions must
// have LowerHidden set and yields a whiteout entry.
func EntryOf(m *Meta) Entry {
	if len(m.Versions) == 0 {
		return Entry{Key: m.Key, Deleted: true, Whiteout: true}
	}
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
//
// The entries are kept in blocks of at most maxBlock sorted entries, the
// blocks themselves in key order: an insert moves at most one block's
// entries (instead of every entry after it), so inserting stays fast however
// many keys the bucket has. The counters for Usage are kept up to date.
type Index struct {
	mu      sync.RWMutex
	blocks  [][]Entry // non-empty, sorted, every key of blocks[i] < blocks[i+1][0]
	n       int
	objects int64 // latest versions that are not delete markers
	bytes   int64
}

const maxBlock = 512

// locate returns the block that holds key or where it belongs, and the
// position within it.
func (x *Index) locate(key string) (b, i int, found bool) {
	if len(x.blocks) == 0 {
		return 0, 0, false
	}
	// The last block whose first key is <= key.
	b = sort.Search(len(x.blocks), func(j int) bool { return x.blocks[j][0].Key > key }) - 1
	if b < 0 {
		b = 0
	}
	blk := x.blocks[b]
	i = sort.Search(len(blk), func(j int) bool { return blk[j].Key >= key })
	return b, i, i < len(blk) && blk[i].Key == key
}

func (x *Index) count(e Entry, sign int64) {
	if !e.Deleted {
		x.objects += sign
		x.bytes += sign * e.Size
	}
}

// Put inserts or replaces an entry.
func (x *Index) Put(e Entry) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if len(x.blocks) == 0 {
		x.blocks = [][]Entry{{e}}
		x.n = 1
		x.count(e, 1)
		return
	}
	b, i, found := x.locate(e.Key)
	blk := x.blocks[b]
	if found {
		x.count(blk[i], -1)
		blk[i] = e
		x.count(e, 1)
		return
	}
	blk = append(blk, Entry{})
	copy(blk[i+1:], blk[i:])
	blk[i] = e
	x.n++
	x.count(e, 1)
	if len(blk) <= maxBlock {
		x.blocks[b] = blk
		return
	}
	// Split a full block in two.
	half := len(blk) / 2
	right := make([]Entry, len(blk)-half, maxBlock+1)
	copy(right, blk[half:])
	left := make([]Entry, half, maxBlock+1)
	copy(left, blk[:half])
	x.blocks = append(x.blocks, nil)
	copy(x.blocks[b+2:], x.blocks[b+1:])
	x.blocks[b], x.blocks[b+1] = left, right
}

// Del removes a key.
func (x *Index) Del(key string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	b, i, found := x.locate(key)
	if !found {
		return
	}
	blk := x.blocks[b]
	x.count(blk[i], -1)
	x.n--
	blk = append(blk[:i], blk[i+1:]...)
	if len(blk) == 0 {
		x.blocks = append(x.blocks[:b], x.blocks[b+1:]...)
		return
	}
	x.blocks[b] = blk
}

// Get returns the entry of key.
func (x *Index) Get(key string) (Entry, bool) {
	x.mu.RLock()
	defer x.mu.RUnlock()
	if b, i, found := x.locate(key); found {
		return x.blocks[b][i], true
	}
	return Entry{}, false
}

// Len returns the number of keys (delete markers included).
func (x *Index) Len() int {
	x.mu.RLock()
	defer x.mu.RUnlock()
	return x.n
}

// List returns up to limit entries with prefix whose key is > after. Keys
// whose latest version is a delete marker are skipped unless includeDeleted
// is set.
func (x *Index) List(prefix, after string, limit int, includeDeleted bool) []Entry {
	x.mu.RLock()
	defer x.mu.RUnlock()
	from, strict := after, true
	if prefix > after {
		from, strict = prefix, false
	}
	b, i, found := x.locate(from)
	if found && strict {
		i++
	}
	var out []Entry
	for ; b < len(x.blocks) && len(out) < limit; b, i = b+1, 0 {
		blk := x.blocks[b]
		for ; i < len(blk) && len(out) < limit; i++ {
			e := blk[i]
			if !strings.HasPrefix(e.Key, prefix) {
				if e.Key > prefix {
					return out
				}
				continue
			}
			if e.Whiteout || (e.Deleted && !includeDeleted) {
				continue
			}
			out = append(out, e)
		}
	}
	return out
}

// ListAll is List with delete markers and whiteouts included.
func (x *Index) ListAll(prefix, after string, limit int) []Entry {
	x.mu.RLock()
	defer x.mu.RUnlock()
	from, strict := after, true
	if prefix > after {
		from, strict = prefix, false
	}
	b, i, found := x.locate(from)
	if found && strict {
		i++
	}
	var out []Entry
	for ; b < len(x.blocks) && len(out) < limit; b, i = b+1, 0 {
		blk := x.blocks[b]
		for ; i < len(blk) && len(out) < limit; i++ {
			e := blk[i]
			if !strings.HasPrefix(e.Key, prefix) {
				if e.Key > prefix {
					return out
				}
				continue
			}
			out = append(out, e)
		}
	}
	return out
}

// Load replaces the content with unsorted entries.
func (x *Index) Load(es []Entry) {
	sort.Slice(es, func(i, j int) bool { return es[i].Key < es[j].Key })
	var blocks [][]Entry
	var objects, bytes int64
	for len(es) > 0 {
		n := min(len(es), maxBlock/2)
		blk := make([]Entry, n, maxBlock+1)
		copy(blk, es[:n])
		for _, e := range blk {
			if !e.Deleted {
				objects++
				bytes += e.Size
			}
		}
		blocks = append(blocks, blk)
		es = es[n:]
	}
	x.mu.Lock()
	x.blocks, x.objects, x.bytes = blocks, objects, bytes
	x.n = 0
	for _, b := range blocks {
		x.n += len(b)
	}
	x.mu.Unlock()
}

// Usage sums the latest, non-deleted versions.
func (x *Index) Usage() (objects, bytes int64) {
	x.mu.RLock()
	defer x.mu.RUnlock()
	return x.objects, x.bytes
}
