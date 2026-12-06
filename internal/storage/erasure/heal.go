// SPDX-License-Identifier: MIT OR Apache-2.0

package erasure

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	ec "github.com/paps-jp/pinion/internal/erasure"
	"github.com/paps-jp/pinion/internal/storage"
	"github.com/paps-jp/pinion/internal/storage/drive"
	"github.com/paps-jp/pinion/internal/storage/objmeta"
	"github.com/paps-jp/pinion/internal/topology"
)

var _ storage.Healer = (*Set)(nil)

// HealStats counts healing work since startup.
type HealStats struct {
	Queued  int64     `json:"queued"`  // keys waiting in the partial-write queue
	Checked int64     `json:"checked"` // keys checked
	Healed  int64     `json:"healed"`  // keys repaired
	Failed  int64     `json:"failed"`  // keys that could not be repaired
	Removed int64     `json:"removed"` // dangling leftovers removed
	LastRun time.Time `json:"lastRun,omitzero"`
}

type healState struct {
	mu      sync.Mutex
	pending map[[2]string]bool
	wake    chan struct{}

	checked, healed, failed, removed atomic.Int64
	lastRun                          atomic.Pointer[time.Time]
}

func (h *healState) init() {
	h.pending = map[[2]string]bool{}
	h.wake = make(chan struct{}, 1)
}

// queue records a key for background healing (never blocks).
func (s *Set) queue(bucket, key string) {
	h := &s.heal
	h.mu.Lock()
	if len(h.pending) < 100000 {
		h.pending[[2]string{bucket, key}] = true
	}
	h.mu.Unlock()
	select {
	case h.wake <- struct{}{}:
	default:
	}
}

// HealStats returns the healing counters.
func (s *Set) HealStats() HealStats {
	h := &s.heal
	h.mu.Lock()
	q := int64(len(h.pending))
	h.mu.Unlock()
	st := HealStats{Queued: q, Checked: h.checked.Load(), Healed: h.healed.Load(), Failed: h.failed.Load(), Removed: h.removed.Load()}
	if t := h.lastRun.Load(); t != nil {
		st.LastRun = *t
	}
	return st
}

// StartHealing runs the background healer until ctx is done: keys queued by
// partial writes and damaged reads are healed shortly after, and the whole
// set is checked every interval (0 disables the periodic scan). When full is
// set (a replaced drive was formatted at startup) a full heal runs at once.
func (s *Set) StartHealing(ctx context.Context, interval time.Duration, full bool) {
	go func() {
		if full {
			s.healAll(ctx)
		}
		var tick <-chan time.Time
		if interval > 0 {
			t := time.NewTicker(interval)
			defer t.Stop()
			tick = t.C
		}
		// Keys that could not be healed (a drive or node still down) stay
		// queued and are retried periodically and when Kick is called.
		retry := time.NewTicker(30 * time.Second)
		defer retry.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-retry.C:
				s.drainQueue(ctx)
			case <-tick:
				s.healAll(ctx)
			case <-s.heal.wake:
				// Let a burst of writes settle before healing.
				select {
				case <-ctx.Done():
					return
				case <-time.After(200 * time.Millisecond):
				}
				s.drainQueue(ctx)
			}
		}
	}()
}

func (s *Set) healAll(ctx context.Context) {
	err := s.Heal(ctx, storage.HealOptions{}, func(storage.HealItem) {})
	if err != nil && ctx.Err() == nil {
		s.opts.Log.Warn("background heal failed", "set", s.index+1, "err", err)
	}
}

func (s *Set) drainQueue(ctx context.Context) {
	h := &s.heal
	h.mu.Lock()
	keys := make([][2]string, 0, len(h.pending))
	for k := range h.pending {
		keys = append(keys, k)
	}
	h.pending = map[[2]string]bool{}
	h.mu.Unlock()
	for _, k := range keys {
		if ctx.Err() != nil {
			return
		}
		it := s.healDir(ctx, k[0], objDir(k[0], k[1]), storage.HealOptions{})
		if it.State == storage.HealFailed || s.anyOffline(ctx) {
			// Retry later; the drive may come back.
			h.mu.Lock()
			h.pending[k] = true
			h.mu.Unlock()
			if it.State == storage.HealFailed {
				s.opts.Log.Debug("heal deferred", "bucket", it.Bucket, "key", it.Key, "detail", it.Detail)
			}
		}
	}
}

// anyOffline reports whether a drive of the set is unreachable.
func (s *Set) anyOffline(ctx context.Context) bool {
	for _, st := range s.DriveStatus(ctx) {
		if !st.Online {
			return true
		}
	}
	return false
}

// Kick heals the queued keys now (e.g. after a node or drive came back).
func (s *Set) Kick() {
	select {
	case s.heal.wake <- struct{}{}:
	default:
	}
}

// Heal checks every bucket and object of the set (optionally limited to a
// bucket and key prefix) and repairs missing or damaged metadata and shards.
func (s *Set) Heal(ctx context.Context, o storage.HealOptions, fn func(storage.HealItem)) error {
	now := time.Now().UTC()
	defer s.heal.lastRun.Store(&now)
	s.mu.RLock()
	var names []string
	for name := range s.buckets {
		if o.Bucket == "" || o.Bucket == name {
			names = append(names, name)
		}
	}
	s.mu.RUnlock()
	if o.Bucket != "" && len(names) == 0 {
		return storage.ErrBucketNotFound
	}
	sort.Strings(names)
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return err
		}
		if it := s.healBucket(ctx, name, o); it.State != storage.HealOK {
			fn(it)
		}
		dirs := s.objectDirs(ctx, name)
		for _, dir := range dirs {
			if err := ctx.Err(); err != nil {
				return err
			}
			it := s.healDir(ctx, name, dir, o)
			if it.Key == "" || o.Prefix != "" && !strings.HasPrefix(it.Key, o.Prefix) {
				continue
			}
			fn(it)
		}
	}
	return nil
}

// objectDirs lists the object directories of a bucket on every drive.
func (s *Set) objectDirs(ctx context.Context, name string) []string {
	root := bucketDir(name) + "/objects"
	var mu sync.Mutex
	dirs := map[string]bool{}
	s.each(ctx, func(_ int, d drive.Drive) error {
		shards, err := d.List(ctx, root)
		if err != nil {
			return err
		}
		for _, sh := range shards {
			if !sh.Dir {
				continue
			}
			objs, err := d.List(ctx, root+"/"+sh.Name)
			if err != nil {
				continue
			}
			mu.Lock()
			for _, ob := range objs {
				if ob.Dir {
					dirs[root+"/"+sh.Name+"/"+ob.Name] = true
				}
			}
			mu.Unlock()
		}
		return nil
	})
	out := make([]string, 0, len(dirs))
	for d := range dirs {
		out = append(out, d)
	}
	sort.Strings(out)
	return out
}

// healBucket writes bucket.json to drives that lack it or hold a stale copy.
func (s *Set) healBucket(ctx context.Context, name string, o storage.HealOptions) storage.HealItem {
	it := storage.HealItem{Bucket: name, State: storage.HealOK}
	b, err := s.getBucket(name)
	if err != nil {
		return it
	}
	b.cfgMu.RLock()
	raw, err := json.Marshal(bucketFile{V: bucketVersion, Name: b.info.Name, Created: b.info.Created, Config: b.cfg})
	b.cfgMu.RUnlock()
	if err != nil {
		return it
	}
	v := s.vote(ctx, bucketDir(name)+"/bucket.json")
	var fix []int
	for p := range s.drives {
		if v.online(p) && (!v.present[p] || string(v.raws[p]) != string(raw)) {
			fix = append(fix, p)
		}
	}
	if len(fix) == 0 {
		return it
	}
	for _, p := range fix {
		it.Drives = append(it.Drives, s.drives[p].String())
	}
	if o.DryRun {
		it.State = storage.HealDamaged
		it.Detail = "bucket metadata missing or stale"
		return it
	}
	it.State = storage.HealHealed
	for _, p := range fix {
		if err := s.drives[p].WriteFile(ctx, bucketDir(name)+"/bucket.json", raw); err != nil {
			it.State, it.Detail = storage.HealFailed, err.Error()
		}
	}
	return it
}

// shardState checks one shard file on drive p.
func (s *Set) shardOK(ctx context.Context, p int, path string, l ec.Layout, deep bool) bool {
	d := s.drives[p]
	fi, err := d.Stat(ctx, path)
	if err != nil || fi.Size != l.ShardFileSize() {
		return false
	}
	if !deep {
		return true
	}
	rd, err := d.Open(ctx, path, 0, -1)
	if err != nil {
		return false
	}
	defer rd.Close()
	return ec.VerifyShard(rd, l) == nil
}

// healDir checks and repairs one object directory.
func (s *Set) healDir(ctx context.Context, bucketName, dir string, o storage.HealOptions) storage.HealItem {
	s.heal.checked.Add(1)
	it := s.healDirLocked(ctx, bucketName, dir, o)
	switch it.State {
	case storage.HealHealed:
		s.heal.healed.Add(1)
	case storage.HealFailed:
		s.heal.failed.Add(1)
	case storage.HealRemoved:
		s.heal.removed.Add(1)
	}
	return it
}

func (s *Set) healDirLocked(ctx context.Context, bucketName, dir string, o storage.HealOptions) storage.HealItem {
	it := storage.HealItem{Bucket: bucketName, State: storage.HealOK}
	// Find the key from any copy of the metadata, then lock it.
	v := s.vote(ctx, dir+"/"+metaFile)
	var key string
	for _, raw := range append([][]byte{v.raw}, v.raws...) {
		if len(raw) == 0 {
			continue
		}
		if m, err := objmeta.Parse(raw, dir); err == nil {
			key = m.Key
			break
		}
	}
	if key == "" {
		it.Key = strings.TrimPrefix(dir, bucketDir(bucketName)+"/objects/")
		for _, p := range v.present {
			if p {
				// Metadata this build cannot read: written by a newer version
				// (during a rolling upgrade) or damaged. Never remove it.
				it.State, it.Detail = storage.HealFailed, "metadata this version cannot read"
				return it
			}
		}
		// No metadata anywhere: a leftover of an interrupted write, unless
		// a drive did not answer or a write is still putting files there.
		if v.failed > 0 || s.touchedSince(ctx, dir, s.now().Add(-staleTmp)) {
			return it
		}
		if o.DryRun {
			it.State, it.Detail = storage.HealDamaged, "directory without metadata"
			return it
		}
		s.removeAll(ctx, dir)
		it.State, it.Detail = storage.HealRemoved, "directory without metadata"
		return it
	}
	it.Key = key
	if o.Prefix != "" && !strings.HasPrefix(key, o.Prefix) {
		return it
	}
	b, err := s.getBucket(bucketName)
	if err != nil {
		return it
	}
	unlock, err := s.lock(ctx, bucketName, key)
	if err != nil {
		it.State, it.Detail = storage.HealFailed, err.Error()
		return it
	}
	defer unlock()
	v = s.vote(ctx, dir+"/"+metaFile)
	rq := s.readQuorum()
	if v.votes() < rq {
		present := 0
		for _, p := range v.present {
			if p {
				present++
			}
		}
		if present >= rq {
			it.State, it.Detail = storage.HealFailed, "drives disagree on the metadata and none has a quorum"
			return it
		}
		if v.failed > 0 {
			it.State, it.Detail = storage.HealFailed, "not enough drives online to decide"
			return it
		}
		// Fewer copies than the read quorum: the write never completed and
		// the data cannot be reconstructed.
		if o.DryRun {
			it.State, it.Detail = storage.HealDamaged, fmt.Sprintf("dangling: metadata on %d drive(s) only", present)
			return it
		}
		s.removeAll(ctx, dir)
		b.del(key)
		s.changed(bucketName, key)
		it.State, it.Detail = storage.HealRemoved, fmt.Sprintf("dangling: metadata on %d drive(s) only", present)
		return it
	}
	m, err := objmeta.Parse(v.raw, dir)
	if err != nil {
		it.State, it.Detail = storage.HealFailed, err.Error()
		return it
	}
	n := len(s.drives)
	needMeta := make([]bool, n)
	needData := make([]bool, n)
	type rebuild struct {
		part  objmeta.PartRef
		ec    objmeta.EC
		drive []int // drive positions to rebuild
	}
	var work []rebuild
	referenced := map[string]bool{metaFile: true}
	for p := 0; p < n; p++ {
		needMeta[p] = v.online(p) && !v.have[p]
	}
	for _, ver := range m.Versions {
		for _, part := range ver.Parts {
			referenced[part.File] = true
		}
		if ver.EC == nil {
			continue
		}
		e := *ver.EC
		lay, err := layoutOf(e, 0)
		if err != nil {
			continue // a hash this build does not know: leave the files alone
		}
		for _, part := range ver.Parts {
			lay.Size = part.Size
			path := dir + "/" + part.File
			bad := make([]bool, n)
			var drives []int
			s.each(ctx, func(p int, _ drive.Drive) error {
				if v.online(p) && !s.shardOK(ctx, p, path, lay, o.Deep) {
					bad[p] = true
				}
				return nil
			})
			for p := range bad {
				if bad[p] {
					drives = append(drives, p)
					needData[p] = true
				}
			}
			if len(drives) > 0 {
				work = append(work, rebuild{part: part, ec: e, drive: drives})
			}
		}
	}
	// Unreferenced data files (old versions whose removal missed a drive).
	// Only the names this code writes: a file a newer version added stays.
	garbage := make([][]string, n)
	s.each(ctx, func(p int, d drive.Drive) error {
		ents, err := d.List(ctx, dir)
		if err != nil {
			return err
		}
		for _, e := range ents {
			if !e.Dir && !referenced[e.Name] && strings.HasPrefix(e.Name, dataPrefix) && !strings.Contains(e.Name, ".tmp-") {
				garbage[p] = append(garbage[p], e.Name)
			}
		}
		return nil
	})
	var fix []int
	for p := 0; p < n; p++ {
		if needMeta[p] || needData[p] || len(garbage[p]) > 0 {
			fix = append(fix, p)
		}
	}
	if len(fix) == 0 {
		b.put(objmeta.EntryOf(m))
		return it
	}
	for _, p := range fix {
		it.Drives = append(it.Drives, s.drives[p].String())
	}
	if o.DryRun {
		it.State = storage.HealDamaged
		it.Detail = describe(needMeta, needData, garbage)
		return it
	}
	it.State = storage.HealHealed
	failed := make([]bool, n)
	for _, w := range work {
		if err := s.rebuildPart(ctx, dir, w.part, w.ec, w.drive); err != nil {
			for _, p := range w.drive {
				failed[p] = true
			}
			it.State, it.Detail = storage.HealFailed, err.Error()
		}
	}
	// The quorum's bytes, not m encoded again: every copy stays identical,
	// whichever version wrote it.
	raw := v.raw
	for _, p := range fix {
		d := s.drives[p]
		for _, g := range garbage[p] {
			_ = d.Remove(ctx, dir+"/"+g)
		}
		if failed[p] || !(needMeta[p] || needData[p]) {
			continue
		}
		if err := d.WriteFile(ctx, dir+"/"+metaFile, raw); err != nil {
			it.State, it.Detail = storage.HealFailed, err.Error()
		}
	}
	b.put(objmeta.EntryOf(m))
	return it
}

func describe(meta, data []bool, garbage [][]string) string {
	var parts []string
	cm, cd, cg := 0, 0, 0
	for p := range meta {
		if meta[p] {
			cm++
		}
		if data[p] {
			cd++
		}
		if len(garbage[p]) > 0 {
			cg++
		}
	}
	if cm > 0 {
		parts = append(parts, fmt.Sprintf("metadata missing or stale on %d drive(s)", cm))
	}
	if cd > 0 {
		parts = append(parts, fmt.Sprintf("shards missing or corrupt on %d drive(s)", cd))
	}
	if cg > 0 {
		parts = append(parts, fmt.Sprintf("leftover files on %d drive(s)", cg))
	}
	return strings.Join(parts, "; ")
}

// rebuildPart regenerates the shard files of one part on the given drives.
func (s *Set) rebuildPart(ctx context.Context, dir string, part objmeta.PartRef, e objmeta.EC, drives []int) error {
	c, err := s.coder(e.K, e.M)
	if err != nil {
		return err
	}
	lay, err := layoutOf(e, part.Size)
	if err != nil {
		return err
	}
	pos := make([]int, len(e.Dist)) // shard -> drive position
	for p, sh := range e.Dist {
		pos[sh] = p
	}
	path := dir + "/" + part.File
	tmp := tmpDir + "/heal-" + topology.NewID()
	targets := map[int]io.Writer{}
	files := map[int]io.WriteCloser{}
	for _, p := range drives {
		f, err := s.drives[p].Create(ctx, tmp)
		if err != nil {
			continue
		}
		files[p] = f
		targets[e.Dist[p]] = f
	}
	if len(targets) == 0 {
		return fmt.Errorf("cannot write to the drives to heal")
	}
	err = c.RebuildShards(ec.RebuildOptions{
		Layout: lay,
		Open: func(shard int, off, n int64) (io.ReadCloser, error) {
			return s.drives[pos[shard]].Open(ctx, path, off, n)
		},
		Targets: targets,
	})
	for p, f := range files {
		if cerr := f.Close(); cerr != nil && err == nil {
			err = cerr
		}
		if err != nil {
			_ = s.drives[p].Remove(ctx, tmp)
		}
	}
	if err != nil {
		if err == ec.ErrTooFewShards {
			return fmt.Errorf("part %d: not enough healthy shards to rebuild", part.N)
		}
		return err
	}
	for p := range files {
		if err := s.drives[p].Rename(ctx, tmp, path); err != nil {
			return err
		}
	}
	return nil
}

// CorruptDrive flips one byte in up to count shard files on drive p (chaos
// testing of bitrot detection). It returns the number of files changed.
func (s *Set) CorruptDrive(ctx context.Context, p, count int) (int, error) {
	if p < 0 || p >= len(s.drives) {
		return 0, fmt.Errorf("no drive %d in set %d", p+1, s.index+1)
	}
	d := s.drives[p]
	done := 0
	s.mu.RLock()
	var names []string
	for name := range s.buckets {
		names = append(names, name)
	}
	s.mu.RUnlock()
	sort.Strings(names)
	for _, name := range names {
		for _, dir := range s.objectDirs(ctx, name) {
			ents, err := d.List(ctx, dir)
			if err != nil {
				continue
			}
			for _, e := range ents {
				if done >= count {
					return done, nil
				}
				if e.Dir || !strings.HasPrefix(e.Name, "d-") {
					continue
				}
				raw, err := d.ReadFile(ctx, dir+"/"+e.Name)
				if err != nil || len(raw) <= ec.MaxHashSize {
					continue
				}
				raw[len(raw)-1] ^= 0x5a
				if err := d.WriteFile(ctx, dir+"/"+e.Name, raw); err != nil {
					return done, err
				}
				done++
			}
		}
	}
	return done, nil
}
