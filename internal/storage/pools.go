// SPDX-License-Identifier: MIT OR Apache-2.0

package storage

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"sort"
	"strings"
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
//
// A pool can be given a storage class (STANDARD unless set): new keys go
// to the STANDARD pools (to every pool when none is STANDARD) or to the
// pools of the class a write asks for, a write to a key in a pool of
// another class moves the key first, and TransitionKey moves a key, with
// all its versions, to the pools of another class (lifecycle Transition).

// poolState is one pool of the cluster layer.
type poolState struct {
	id       int // stable index (pools.json), shown to people
	sets     []SetBackend
	draining atomic.Bool
	class    atomic.Pointer[string] // storage class (nil: STANDARD)
}

// StandardClass is the storage class of a pool that was given none.
const StandardClass = "STANDARD"

func (p *poolState) className() string {
	if c := p.class.Load(); c != nil && *c != "" {
		return *c
	}
	return StandardClass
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
	// Classes are the storage classes of the pools (by position; "" is
	// STANDARD).
	Classes []string
}

// ConfigurePools sets the pool IDs and states (before serving requests).
func (c *ClusterLayer) ConfigurePools(o PoolOptions) {
	for i, p := range c.pools {
		if i < len(o.IDs) {
			p.id = o.IDs[i]
		}
		if i < len(o.Draining) {
			p.draining.Store(o.Draining[i])
		}
		if i < len(o.Classes) {
			c := o.Classes[i]
			p.class.Store(&c)
		}
	}
}

// Pools returns the number of pools.
func (c *ClusterLayer) Pools() int { return len(c.pools) }

// PoolID returns the stable index of the pool at position i.
func (c *ClusterLayer) PoolID(i int) int { return c.pools[i].id }

// PoolSets returns the sets of the pool at position i.
func (c *ClusterLayer) PoolSets(i int) []SetBackend { return c.pools[i].sets }

// SetDraining starts (true) or stops taking new data on the pool at
// position i.
func (c *ClusterLayer) SetDraining(i int, on bool) { c.pools[i].draining.Store(on) }

// Draining reports whether the pool at position i takes no new data.
func (c *ClusterLayer) Draining(i int) bool { return c.pools[i].draining.Load() }

// SetClass sets the storage class of the pool at position i ("" or
// STANDARD: the default class). The keys of the pool stay where they are.
func (c *ClusterLayer) SetClass(i int, class string) {
	if class == StandardClass {
		class = ""
	}
	c.pools[i].class.Store(&class)
}

// Class returns the storage class of the pool at position i.
func (c *ClusterLayer) Class(i int) string { return c.pools[i].className() }

// ErrInvalidStorageClass is returned for a storage class no pool has.
var ErrInvalidStorageClass = errors.New("no pool has this storage class")

// classesInUse reports whether a pool has a class other than STANDARD.
// Until one has, every storage class a client asks for is accepted and
// stored as STANDARD (as before pools had classes).
func (c *ClusterLayer) classesInUse() bool {
	for _, p := range c.pools {
		if p.className() != StandardClass {
			return true
		}
	}
	return false
}

// wantClass returns the class a write asking for class goes to.
func (c *ClusterLayer) wantClass(class string) string {
	if class == "" || !c.classesInUse() {
		return StandardClass
	}
	return class
}

// HasClass reports whether a pool taking new data has the storage class
// (STANDARD always exists: it is every pool when no pool is STANDARD).
func (c *ClusterLayer) HasClass(class string) bool {
	if class == StandardClass {
		return true
	}
	for _, p := range c.pools {
		if p.className() == class && !p.draining.Load() {
			return true
		}
	}
	return false
}

// anyClass places a key in any active pool (the last resort of a drain).
const anyClass = "\x00any"

// inClass reports whether pool p takes the keys of class: its own class,
// or STANDARD when no pool is STANDARD.
func (c *ClusterLayer) inClass(p int, class string) bool {
	pc := c.pools[p].className()
	if pc == class || class == anyClass {
		return true
	}
	if class != StandardClass {
		return false
	}
	for _, o := range c.pools {
		if o.className() == StandardClass {
			return false
		}
	}
	return true
}

// classOf returns the storage class to report for a key in pool p (""
// for STANDARD, which S3 leaves out of most answers).
func (c *ClusterLayer) classOf(p int) string {
	if p < 0 || p >= len(c.pools) {
		return ""
	}
	if pc := c.pools[p].className(); pc != StandardClass {
		return pc
	}
	return ""
}

// checkClass refuses a storage class no pool has (one pool: it has
// nowhere else to go).
func (c *ClusterLayer) checkClass(class string) error {
	if w := c.wantClass(class); w != StandardClass && !c.HasClass(w) {
		return fmt.Errorf("%w: %s", ErrInvalidStorageClass, w)
	}
	return nil
}

func (c *ClusterLayer) multi() bool { return len(c.pools) > 1 }

// setIn returns the set of pool p (position) that owns bucket/key.
func (c *ClusterLayer) setIn(p int, bucket, key string) SetBackend {
	return c.pools[p].sets[c.topo.LocateIn(p, bucket, key)]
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
	for p := range c.pools {
		if !has(ctx, c.setIn(p, bucket, key), bucket, key) {
			continue
		}
		if best < 0 || c.pools[best].draining.Load() && !c.pools[p].draining.Load() {
			best = p
		}
	}
	return best
}

// readPool returns the position of the pool to read key from.
func (c *ClusterLayer) readPool(ctx context.Context, bucket, key string) int {
	return max(c.where(ctx, bucket, key), 0)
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

// placement picks the active pool of class (see wantClass) for a new key:
// weighted by free space, deterministically from the key so that
// concurrent writers agree.
func (c *ClusterLayer) placement(ctx context.Context, bucket, key, class string, exclude int) (int, error) {
	class = c.wantClass(class)
	free := c.poolFree(ctx)
	var total uint64
	var cand []int
	active := false
	for p, ps := range c.pools {
		if p == exclude || ps.draining.Load() {
			continue
		}
		active = true
		if !c.inClass(p, class) {
			continue
		}
		cand = append(cand, p)
		total += free[p]
	}
	if len(cand) == 0 {
		if !active {
			return -1, ErrNoActivePool
		}
		return -1, fmt.Errorf("%w: no pool of storage class %s takes new data", ErrInvalidStorageClass, class)
	}
	if total == 0 {
		return cand[0], nil
	}
	x := topology.KeyHash(c.topo.DeploymentID, bucket, key) % total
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
	out := make([]uint64, len(c.pools))
	for p, ps := range c.pools {
		for _, s := range ps.sets {
			if fr, ok := s.(freeReporter); ok {
				out[p] += fr.FreeBytes(ctx)
			}
		}
	}
	c.free, c.freeAt = out, time.Now()
	return out
}

// writePool returns the pool a new version of key, of storage class
// class, goes to. A key in a draining pool or a pool of another class is
// moved there first. The caller holds the key lock.
func (c *ClusterLayer) writePool(ctx context.Context, bucket, key, class string) (int, error) {
	if !c.multi() {
		return 0, c.checkClass(class)
	}
	p, err := c.settleLocked(ctx, bucket, key)
	if err != nil {
		return -1, err
	}
	if p >= 0 && !c.pools[p].draining.Load() && c.inClass(p, c.wantClass(class)) {
		return p, nil
	}
	t, err := c.placement(ctx, bucket, key, class, -1)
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

// settleLocked returns the position of the pool holding key (-1: none),
// after removing the copies an interrupted move left in other pools. The
// caller holds the key lock, so the copies have not changed since the move:
// a copy in a draining pool gives way to one in an active pool, else the
// copy whose versions include the others' stays. Copies that differ
// otherwise are left alone, and the key cannot be written until a person
// removes one (an error says which).
func (c *ClusterLayer) settleLocked(ctx context.Context, bucket, key string) (int, error) {
	if !c.multi() {
		return 0, nil
	}
	var in []int
	for p := range c.pools {
		if has(ctx, c.setIn(p, bucket, key), bucket, key) {
			in = append(in, p)
		}
	}
	switch len(in) {
	case 0:
		return -1, nil
	case 1:
		return in[0], nil
	}
	var active []int
	for _, p := range in {
		if !c.pools[p].draining.Load() {
			active = append(active, p)
		}
	}
	if len(active) == 0 {
		active = in
	}
	keep := active[0]
	if len(active) > 1 {
		ids := make([]map[string]bool, len(active))
		for i, p := range active {
			vs, err := c.setIn(p, bucket, key).ListVersions(ctx, bucket, key)
			if err != nil {
				return -1, err
			}
			ids[i] = map[string]bool{}
			for _, v := range vs {
				ids[i][v.VersionID] = true
			}
		}
		keep = -1
		for i, p := range active {
			all := true
			for j := range active {
				for id := range ids[j] {
					if !ids[i][id] {
						all = false
					}
				}
			}
			if all {
				keep = p
				break
			}
		}
		if keep < 0 {
			var where []string
			for _, p := range active {
				where = append(where, fmt.Sprint(c.pools[p].id))
			}
			return -1, fmt.Errorf("%s/%s is in pools %s with different versions; remove the copy you do not want from its pool", bucket, key, strings.Join(where, " and "))
		}
	}
	for _, p := range in {
		if p == keep {
			continue
		}
		mv, ok := c.setIn(p, bucket, key).(keyMover)
		if !ok {
			return -1, fmt.Errorf("%s/%s is in pools %d and %d; pool %d cannot remove its copy", bucket, key, c.pools[keep].id, c.pools[p].id, c.pools[p].id)
		}
		if err := mv.DropKey(ctx, bucket, key); err != nil {
			return -1, err
		}
	}
	return keep, nil
}

// TransitionKey moves key, with all its versions, to a pool of storage
// class (lifecycle Transition) unless it is in one. It returns the stored
// bytes moved and whether the key moved.
func (c *ClusterLayer) TransitionKey(ctx context.Context, bucket, key, class string) (int64, bool, error) {
	if !c.multi() {
		return 0, false, nil
	}
	if p := c.where(ctx, bucket, key); p < 0 || c.inClass(p, class) && !c.pools[p].draining.Load() {
		return 0, false, nil // checked again under the lock when it has to move
	}
	unlock, err := c.lockKey(ctx, bucket, key)
	if err != nil {
		return 0, false, err
	}
	defer unlock()
	p, err := c.settleLocked(ctx, bucket, key)
	if err != nil || p < 0 || c.inClass(p, class) && !c.pools[p].draining.Load() {
		return 0, false, err
	}
	t, err := c.placement(ctx, bucket, key, class, -1)
	if err != nil {
		return 0, false, err
	}
	n, err := c.moveKeyLocked(ctx, bucket, key, p, t)
	return n, err == nil, err
}

// moveKeyLocked moves key from pool from to pool to. The caller holds the
// key lock.
func (c *ClusterLayer) moveKeyLocked(ctx context.Context, bucket, key string, from, to int) (int64, error) {
	src, dst := c.setIn(from, bucket, key), c.setIn(to, bucket, key)
	mv, ok := src.(keyMover)
	if !ok {
		return 0, fmt.Errorf("move %s/%s: pool %d cannot move keys", bucket, key, c.pools[from].id)
	}
	if has(ctx, dst, bucket, key) {
		// An earlier move copied the key but did not remove the source.
		return 0, mv.DropKey(ctx, bucket, key)
	}
	return mv.MoveKey(ctx, bucket, key, dst)
}

// uploadPool returns the pool position holding a multipart upload.
func (c *ClusterLayer) uploadPool(ctx context.Context, bucket, key, uploadID string) int {
	if !c.multi() {
		return 0
	}
	for p := range c.pools {
		if _, err := c.setIn(p, bucket, key).GetUpload(ctx, bucket, key, uploadID); err == nil {
			return p
		}
	}
	return 0
}

// SyncBuckets creates the buckets of the first set, with their
// configuration, on the sets that miss them (the sets of a new pool).
func (c *ClusterLayer) SyncBuckets(ctx context.Context) (int, error) {
	bs, err := c.sets[0].ListBuckets(ctx)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, b := range bs {
		cfg, err := c.sets[0].GetBucketConfig(ctx, b.Name)
		if err != nil {
			return n, err
		}
		for _, s := range c.sets[1:] {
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
	if !c.pools[p].draining.Load() {
		return pr, fmt.Errorf("pool %d is not being decommissioned", c.pools[p].id)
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
		for _, s := range c.pools[p].sets {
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
	bs, err := c.sets[0].ListBuckets(ctx)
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
		iters := make([]*setIter, len(c.pools[p].sets))
		for i, s := range c.pools[p].sets {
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
			}
			pr.After = key
			if err := save(false); err != nil {
				return found, err
			}
		}
	}
	return found, save(true)
}

// drainKey moves one key off pool p (n < 0: it was gone).
func (c *ClusterLayer) drainKey(ctx context.Context, p int, bucket, key string) (int64, error) {
	unlock, err := c.lockKey(ctx, bucket, key)
	if err != nil {
		return 0, err
	}
	defer unlock()
	if at, err := c.settleLocked(ctx, bucket, key); err != nil {
		return 0, err
	} else if at != p {
		return -1, nil
	}
	// To a pool of the same class, else to the STANDARD pools, else to any.
	t, err := c.placement(ctx, bucket, key, c.pools[p].className(), p)
	if errors.Is(err, ErrInvalidStorageClass) {
		t, err = c.placement(ctx, bucket, key, StandardClass, p)
	}
	if errors.Is(err, ErrInvalidStorageClass) {
		t, err = c.placement(ctx, bucket, key, anyClass, p)
	}
	if err != nil {
		return 0, err
	}
	return c.moveKeyLocked(ctx, bucket, key, p, t)
}
