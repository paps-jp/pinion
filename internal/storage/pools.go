// SPDX-License-Identifier: MIT OR Apache-2.0

package storage

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"sort"
	"sync/atomic"
	"time"

	"github.com/paps-jp/pinion/internal/topology"
)

// A deployment can have several pools (sets of erasure sets). A key lives
// in one pool with all its versions: the pool it was first written to. New
// keys go to an active pool picked by free space; reads look the key up in
// every pool. A pool being decommissioned takes no new data: a write to one
// of its keys first moves the key to an active pool, and DrainPool moves
// the rest.

// poolState is one pool of the cluster layer.
type poolState struct {
	id       int // stable index (pools.json), shown to people
	sets     []SetBackend
	draining atomic.Bool
	// cold marks a pool for rarely read data (HDDs): it takes new keys only
	// when no other pool can, and the keys a lifecycle Transition moves.
	cold atomic.Bool
	// retired marks a decommissioned pool: it holds no key any more and
	// takes no part in lookups, listings and bucket operations (its drives
	// may be gone), but keeps its position.
	retired atomic.Bool
}

// keyMover is implemented by sets that can move a key to another set with
// its versions unchanged (erasure sets).
type keyMover interface {
	MoveKey(ctx context.Context, bucket, key string, dst SetBackend) (int64, error)
	DropKey(ctx context.Context, bucket, key string) error
}

// keyChecker answers cheaply whether a set holds a key (its index).
type keyChecker interface {
	Contains(bucket, key string) bool
}

// freeReporter reports the free space of a set.
type freeReporter interface {
	FreeBytes(ctx context.Context) uint64
}

// Locker serializes writers of a resource across nodes.
type Locker interface {
	Lock(ctx context.Context, resource string) (func(), error)
}

// PoolOptions configures the pools of a cluster layer.
type PoolOptions struct {
	// IDs are the stable pool indexes, one per topology pool (default
	// 0, 1, ...).
	IDs []int
	// Draining marks pools that take no new data (by position).
	Draining []bool
	// Cold marks the pools of the cold tier (by position).
	Cold []bool
}

// ConfigurePools sets the pool IDs and states (before serving requests).
func (c *ClusterLayer) ConfigurePools(o PoolOptions) {
	for i, p := range c.view().pools {
		if i < len(o.IDs) {
			p.id = o.IDs[i]
		}
		if i < len(o.Draining) {
			p.draining.Store(o.Draining[i])
		}
		if i < len(o.Cold) {
			p.cold.Store(o.Cold[i])
		}
	}
}

// SetCold puts the pool at position i in the cold tier (true) or takes it
// out.
func (c *ClusterLayer) SetCold(i int, on bool) { c.view().pools[i].cold.Store(on) }

// Cold reports whether the pool at position i is in the cold tier.
func (c *ClusterLayer) Cold(i int) bool { return c.view().pools[i].cold.Load() }

// SetRetired marks the pool at position i as decommissioned: empty, and
// left out of lookups, listings and bucket operations. It takes no data
// either.
func (c *ClusterLayer) SetRetired(i int, on bool) {
	p := c.view().pools[i]
	p.retired.Store(on)
	if on {
		p.draining.Store(true)
	}
}

// liveSets returns the sets of the pools that are not retired.
func (c *ClusterLayer) liveSets() []SetBackend {
	v := c.view()
	retired := false
	for _, p := range v.pools {
		retired = retired || p.retired.Load()
	}
	if !retired {
		return v.sets
	}
	out := make([]SetBackend, 0, len(v.sets))
	for i, s := range v.sets {
		if !v.pools[v.setPool[i]].retired.Load() {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return v.sets
	}
	return out
}

// firstSet is the set that answers bucket reads (the first live one).
func (c *ClusterLayer) firstSet() SetBackend { return c.liveSets()[0] }

// HasCold reports whether a cold pool takes data.
func (c *ClusterLayer) HasCold() bool {
	for _, p := range c.view().pools {
		if p.cold.Load() && !p.draining.Load() {
			return true
		}
	}
	return false
}

// Pools returns the number of pools.
func (c *ClusterLayer) Pools() int { return len(c.view().pools) }

// PoolID returns the stable index of the pool at position i.
func (c *ClusterLayer) PoolID(i int) int { return c.view().pools[i].id }

// PoolSets returns the sets of the pool at position i.
func (c *ClusterLayer) PoolSets(i int) []SetBackend { return c.view().pools[i].sets }

// SetDraining starts (true) or stops taking new data on the pool at
// position i.
func (c *ClusterLayer) SetDraining(i int, on bool) { c.view().pools[i].draining.Store(on) }

// Draining reports whether the pool at position i takes no new data.
func (c *ClusterLayer) Draining(i int) bool { return c.view().pools[i].draining.Load() }

func (c *ClusterLayer) multi() bool { return len(c.view().pools) > 1 }

// setIn returns the set of pool p (position) that owns bucket/key.
func (c *ClusterLayer) setIn(p int, bucket, key string) SetBackend {
	return c.view().pools[p].sets[c.view().topo.LocateIn(p, bucket, key)]
}

func has(ctx context.Context, s SetBackend, bucket, key string) bool {
	if kc, ok := s.(keyChecker); ok {
		return kc.Contains(bucket, key)
	}
	_, err := s.StatObject(ctx, bucket, key, "")
	var dm *DeleteMarkerError
	return err == nil || errors.As(err, &dm)
}

// where returns the position of the pool that holds key, or -1. A key found
// in two pools (an interrupted move) is read from the one taking data.
func (c *ClusterLayer) where(ctx context.Context, bucket, key string) int {
	if !c.multi() {
		return 0
	}
	best := -1
	for p, ps := range c.view().pools {
		if ps.retired.Load() || !has(ctx, c.setIn(p, bucket, key), bucket, key) {
			continue
		}
		if best < 0 || c.view().pools[best].draining.Load() && !c.view().pools[p].draining.Load() {
			best = p
		}
	}
	return best
}

// readSet returns the set to read key from.
func (c *ClusterLayer) readSet(ctx context.Context, bucket, key string) SetBackend {
	p := c.where(ctx, bucket, key)
	if p < 0 {
		p = 0
		for i, ps := range c.view().pools {
			if !ps.retired.Load() {
				p = i
				break
			}
		}
	}
	return c.setIn(p, bucket, key)
}

// lockKey serializes the writers of a key across pools (moves included).
// A single pool needs no lock here (its set has its own).
func (c *ClusterLayer) lockKey(ctx context.Context, bucket, key string) (func(), error) {
	if !c.multi() {
		return func() {}, nil
	}
	if c.locker != nil {
		unlock, err := c.locker.Lock(ctx, "pool/"+bucket+"/"+key)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrWriteQuorum, err)
		}
		return unlock, nil
	}
	h := fnv.New32a()
	h.Write([]byte(bucket))
	h.Write([]byte{0})
	h.Write([]byte(key))
	m := &c.keyLocks[h.Sum32()%uint32(len(c.keyLocks))]
	m.Lock()
	return m.Unlock, nil
}

// placement picks the active pool for a new key: weighted by free space,
// deterministically from the key so that concurrent writers agree.
func (c *ClusterLayer) placement(ctx context.Context, bucket, key string, exclude int) (int, error) {
	p, err := c.placeIn(ctx, bucket, key, exclude, false)
	if errors.Is(err, ErrNoActivePool) {
		// Only cold pools take data: new keys go there rather than nowhere.
		return c.placeIn(ctx, bucket, key, exclude, true)
	}
	return p, err
}

// placeIn picks a pool of the tier (cold or not) for a key, weighted by free
// space, deterministically from the key.
func (c *ClusterLayer) placeIn(ctx context.Context, bucket, key string, exclude int, cold bool) (int, error) {
	free := c.poolFree(ctx)
	var total uint64
	var cand []int
	for p, ps := range c.view().pools {
		if p == exclude || ps.draining.Load() || ps.cold.Load() != cold || p >= len(free) {
			continue // (a pool added since free was computed waits for the next one)
		}
		cand = append(cand, p)
		total += free[p]
	}
	if len(cand) == 0 {
		return -1, ErrNoActivePool
	}
	if total == 0 {
		return cand[0], nil
	}
	x := topology.KeyHash(c.view().topo.DeploymentID, bucket, key) % total
	for _, p := range cand {
		if x < free[p] {
			return p, nil
		}
		x -= free[p]
	}
	return cand[len(cand)-1], nil
}

// ErrNoActivePool is returned when every pool is being decommissioned.
var ErrNoActivePool = errors.New("no pool takes new data (all pools are being decommissioned)")

// poolFree returns the free space per pool, cached for 10 seconds.
func (c *ClusterLayer) poolFree(ctx context.Context) []uint64 {
	c.freeMu.Lock()
	defer c.freeMu.Unlock()
	if c.free != nil && time.Since(c.freeAt) < 10*time.Second {
		return c.free
	}
	v := c.view()
	out := make([]uint64, len(v.pools))
	for p, ps := range v.pools {
		for _, s := range ps.sets {
			if fr, ok := s.(freeReporter); ok {
				out[p] += fr.FreeBytes(ctx)
			}
		}
	}
	c.free, c.freeAt = out, time.Now()
	return out
}

// writePool returns the pool a new version of key goes to. A key in a
// draining pool is moved to an active pool first. The caller holds the key
// lock.
func (c *ClusterLayer) writePool(ctx context.Context, bucket, key string) (int, error) {
	if !c.multi() {
		return 0, nil
	}
	if err := c.settleLocked(ctx, bucket, key); err != nil {
		return -1, err
	}
	p := c.where(ctx, bucket, key)
	if p >= 0 && !c.view().pools[p].draining.Load() {
		return p, nil
	}
	t, err := c.placement(ctx, bucket, key, -1)
	if err != nil {
		return -1, err
	}
	if p >= 0 {
		if _, err := c.moveKeyLocked(ctx, bucket, key, p, t); err != nil {
			return -1, err
		}
	}
	return t, nil
}

// moveKeyLocked moves key from pool from to pool to. The caller holds the
// key lock and settled the copies (settleLocked): a copy left in another
// pool differs from this one, and the key stays where it is.
func (c *ClusterLayer) moveKeyLocked(ctx context.Context, bucket, key string, from, to int) (int64, error) {
	src, dst := c.setIn(from, bucket, key), c.setIn(to, bucket, key)
	mv, ok := src.(keyMover)
	if !ok {
		return 0, fmt.Errorf("move %s/%s: pool %d cannot move keys", bucket, key, c.view().pools[from].id)
	}
	for _, p := range c.holders(ctx, bucket, key) {
		if p != from {
			return 0, fmt.Errorf("move %s/%s: pools %d and %d both hold the key with different versions (a move stopped half way); it stays in pool %d",
				bucket, key, c.view().pools[from].id, c.view().pools[p].id, c.view().pools[from].id)
		}
	}
	return mv.MoveKey(ctx, bucket, key, dst)
}

// holders returns the positions of the live pools that hold key.
func (c *ClusterLayer) holders(ctx context.Context, bucket, key string) []int {
	var out []int
	for p, ps := range c.view().pools {
		if !ps.retired.Load() && has(ctx, c.setIn(p, bucket, key), bucket, key) {
			out = append(out, p)
		}
	}
	return out
}

// settleLocked resolves a key found in several pools, which a move that
// stopped after its copy leaves. The copy that reads use (where) stays; a
// copy whose versions it all holds is removed, so that the key changes in
// one place only and a later move cannot drop what was written since. A copy
// in a draining pool is removed whatever it holds when the copy read is in
// a pool taking data: reads and writes have used that one since the copy
// (a version deleted there is gone). Another copy with versions the read
// copy lacks stays (the key then refuses to move), rather than guessing
// which copy is right. The caller holds the key lock.
func (c *ClusterLayer) settleLocked(ctx context.Context, bucket, key string) error {
	if !c.multi() {
		return nil
	}
	hs := c.holders(ctx, bucket, key)
	if len(hs) < 2 {
		return nil
	}
	keep := c.where(ctx, bucket, key)
	keepActive := !c.view().pools[keep].draining.Load()
	kv, err := c.setIn(keep, bucket, key).ListVersions(ctx, bucket, key)
	if err != nil {
		return err
	}
	ids := make(map[string]bool, len(kv))
	for _, v := range kv {
		ids[v.VersionID] = true
	}
	for _, p := range hs {
		if p == keep {
			continue
		}
		s := c.setIn(p, bucket, key)
		ov, err := s.ListVersions(ctx, bucket, key)
		if err != nil {
			return err
		}
		held := keepActive && c.view().pools[p].draining.Load()
		if !held {
			held = true
			for _, v := range ov {
				held = held && ids[v.VersionID]
			}
		}
		mv, ok := s.(keyMover)
		if !held || !ok {
			continue
		}
		if err := mv.DropKey(ctx, bucket, key); err != nil {
			return fmt.Errorf("remove the copy of %s/%s left in pool %d: %w", bucket, key, c.view().pools[p].id, err)
		}
	}
	return nil
}

// uploadPool returns the pool position holding a multipart upload.
func (c *ClusterLayer) uploadPool(ctx context.Context, bucket, key, uploadID string) int {
	if !c.multi() {
		return 0
	}
	for p := range c.view().pools {
		if _, err := c.setIn(p, bucket, key).GetUpload(ctx, bucket, key, uploadID); err == nil {
			return p
		}
	}
	return 0
}

// SyncBuckets creates the buckets of the first set, with their
// configuration, on the sets that miss them (the sets of a new pool).
func (c *ClusterLayer) SyncBuckets(ctx context.Context) (int, error) {
	bs, err := c.view().sets[0].ListBuckets(ctx)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, b := range bs {
		cfg, err := c.view().sets[0].GetBucketConfig(ctx, b.Name)
		if err != nil {
			return n, err
		}
		for _, s := range c.view().sets[1:] {
			if _, err := s.BucketInfo(ctx, b.Name); err == nil {
				continue
			} else if !errors.Is(err, ErrBucketNotFound) {
				return n, err
			}
			if err := s.MakeBucket(ctx, b.Name); err != nil && !errors.Is(err, ErrBucketExists) {
				return n, err
			}
			if err := s.PutBucketConfig(ctx, b.Name, cfg); err != nil {
				return n, err
			}
			n++
		}
	}
	return n, nil
}

// DrainProgress is the state of a pool drain.
type DrainProgress struct {
	Bucket  string // checkpoint: the bucket of the current pass
	After   string // and the last key handled in it
	Pass    int
	Moved   int64
	Bytes   int64
	Failed  int64
	Uploads int    // open multipart uploads left on the pool
	Err     string // last error
}

// DrainPool moves every key of the pool at position p to the active pools,
// starting at the checkpoint in from, in passes until a pass finds nothing
// to move and no multipart upload is open on the pool. report is called
// regularly (and at the end) to save the progress; an error from it stops
// the drain. The pool must be draining (SetDraining) so that no new keys
// arrive.
func (c *ClusterLayer) DrainPool(ctx context.Context, p int, from DrainProgress, report func(DrainProgress) error) (DrainProgress, error) {
	pr := from
	if !c.view().pools[p].draining.Load() {
		return pr, fmt.Errorf("pool %d is not being decommissioned", c.view().pools[p].id)
	}
	last := time.Now()
	save := func(force bool) error {
		if !force && time.Since(last) < 2*time.Second {
			return nil
		}
		last = time.Now()
		return report(pr)
	}
	for {
		found, err := c.drainPass(ctx, p, &pr, save)
		if err != nil {
			return pr, err
		}
		pr.Uploads = 0
		for _, s := range c.view().pools[p].sets {
			bs, err := s.ListBuckets(ctx)
			if err != nil {
				return pr, err
			}
			for _, b := range bs {
				ups, err := s.ListUploads(ctx, b.Name, "")
				if err != nil {
					return pr, err
				}
				pr.Uploads += len(ups)
			}
		}
		if found == 0 && pr.Uploads == 0 {
			return pr, report(pr)
		}
		pr.Pass++
		pr.Bucket, pr.After = "", ""
		if err := report(pr); err != nil {
			return pr, err
		}
		if found == 0 || pr.Failed > 0 {
			// Waiting for uploads, or retrying failed keys: not too often.
			wait := time.Minute
			if found > 0 {
				wait = 10 * time.Second
			}
			select {
			case <-ctx.Done():
				return pr, ctx.Err()
			case <-time.After(wait):
			}
		}
		pr.Failed = 0
	}
}

// drainPass moves the keys of pool p once, from the checkpoint, and returns
// how many keys it found (moved or failed).
func (c *ClusterLayer) drainPass(ctx context.Context, p int, pr *DrainProgress, save func(bool) error) (int, error) {
	bs, err := c.view().sets[0].ListBuckets(ctx)
	if err != nil {
		return 0, err
	}
	sort.Slice(bs, func(i, j int) bool { return bs[i].Name < bs[j].Name })
	found := 0
	for _, b := range bs {
		if b.Name < pr.Bucket {
			continue
		}
		if b.Name != pr.Bucket {
			pr.Bucket, pr.After = b.Name, ""
		}
		iters := make([]*setIter, len(c.view().pools[p].sets))
		for i, s := range c.view().pools[p].sets {
			iters[i] = &setIter{b: s, bucket: b.Name, after: pr.After, includeDeleted: true}
		}
		for {
			if err := ctx.Err(); err != nil {
				return found, err
			}
			var best *setIter
			var bestObj *ObjectInfo
			for _, it := range iters {
				o, err := it.peek(ctx)
				if err != nil {
					return found, err
				}
				if o != nil && (bestObj == nil || o.Key < bestObj.Key) {
					best, bestObj = it, o
				}
			}
			if bestObj == nil {
				break
			}
			key := bestObj.Key
			best.pos++
			found++
			n, err := c.drainKey(ctx, p, b.Name, key)
			if err != nil {
				pr.Failed++
				pr.Err = fmt.Sprintf("%s/%s: %v", b.Name, key, err)
			} else if n >= 0 {
				pr.Moved++
				pr.Bytes += n
				if err := c.drainRate.wait(ctx, n); err != nil {
					return found, err
				}
			}
			pr.After = key
			if err := save(false); err != nil {
				return found, err
			}
		}
	}
	return found, save(true)
}

// SettlePool settles every key of the pool at position p that another pool
// holds too (settleLocked), before a canceled decommission makes the pool
// take data again: while it drains, a copy left in it by an interrupted move
// is stale and reads skip it, but once it takes data, reads would choose
// between the copies by position. It returns how many copies it removed,
// and an error naming a key it could not settle.
func (c *ClusterLayer) SettlePool(ctx context.Context, p int) (int, error) {
	if !c.multi() {
		return 0, nil
	}
	if !c.view().pools[p].draining.Load() {
		return 0, fmt.Errorf("pool %d is not being decommissioned", c.view().pools[p].id)
	}
	bs, err := c.view().sets[0].ListBuckets(ctx)
	if err != nil {
		return 0, err
	}
	removed := 0
	var failed error
	for _, b := range bs {
		for _, s := range c.view().pools[p].sets {
			it := &setIter{b: s, bucket: b.Name, includeDeleted: true}
			for {
				if err := ctx.Err(); err != nil {
					return removed, err
				}
				o, err := it.peek(ctx)
				if err != nil {
					return removed, err
				}
				if o == nil {
					break
				}
				it.pos++
				if len(c.holders(ctx, b.Name, o.Key)) < 2 {
					continue
				}
				unlock, err := c.lockKey(ctx, b.Name, o.Key)
				if err != nil {
					return removed, err
				}
				err = c.settleLocked(ctx, b.Name, o.Key)
				if err == nil && !has(ctx, c.setIn(p, b.Name, o.Key), b.Name, o.Key) {
					removed++
				} else if err == nil && len(c.holders(ctx, b.Name, o.Key)) > 1 {
					err = fmt.Errorf("its copies in pool %d and another pool differ", c.view().pools[p].id)
				}
				unlock()
				if err != nil && failed == nil {
					failed = fmt.Errorf("%s/%s: %w", b.Name, o.Key, err)
				}
			}
		}
	}
	return removed, failed
}

// drainKey moves one key off pool p (n < 0: it was gone).
func (c *ClusterLayer) drainKey(ctx context.Context, p int, bucket, key string) (int64, error) {
	unlock, err := c.lockKey(ctx, bucket, key)
	if err != nil {
		return 0, err
	}
	defer unlock()
	if err := c.settleLocked(ctx, bucket, key); err != nil {
		return 0, err
	}
	if !has(ctx, c.setIn(p, bucket, key), bucket, key) {
		return -1, nil
	}
	t, err := c.placement(ctx, bucket, key, p)
	if err != nil {
		return 0, err
	}
	return c.moveKeyLocked(ctx, bucket, key, p, t)
}
