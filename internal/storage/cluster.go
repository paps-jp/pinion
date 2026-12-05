// SPDX-License-Identifier: MIT OR Apache-2.0

package storage

import (
	"context"
	"errors"
	"io"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/paps-jp/pinion/internal/topology"
)

// ClusterLayer is the object layer used by the S3 API. It routes each object
// to the set that owns it and merges results across sets.
type ClusterLayer struct {
	topo *topology.Cluster
	// sets holds the sets of every pool, in pool order.
	sets  []SetBackend
	pools []*poolState
	// setPool is the pool position of each set.
	setPool []int

	cfgMu sync.Mutex // serializes read-modify-write of bucket configs

	locker   Locker          // key locks across nodes (nil: in-process)
	keyLocks [256]sync.Mutex // in-process key locks of a multi-pool layer
	freeMu   sync.Mutex
	free     []uint64
	freeAt   time.Time
}

// NewClusterLayer creates a cluster layer. sets holds the sets of every
// pool of topo, in order.
func NewClusterLayer(topo *topology.Cluster, sets []SetBackend) *ClusterLayer {
	if len(sets) != topo.SetCount() {
		panic("storage: set count does not match topology")
	}
	c := &ClusterLayer{topo: topo, sets: sets}
	at := 0
	for i, p := range topo.Pools {
		ps := &poolState{id: i, sets: sets[at : at+len(p.Sets)]}
		for range p.Sets {
			c.setPool = append(c.setPool, i)
		}
		at += len(p.Sets)
		c.pools = append(c.pools, ps)
	}
	return c
}

// SetLocker sets the lock service that serializes writers of a key across
// nodes (several pools in a distributed deployment).
func (c *ClusterLayer) SetLocker(l Locker) { c.locker = l }

// Topology returns the cluster topology.
func (c *ClusterLayer) Topology() *topology.Cluster { return c.topo }

// Close closes the sets that hold resources (io.Closer).
func (c *ClusterLayer) Close() error {
	for _, s := range c.sets {
		if cl, ok := s.(io.Closer); ok {
			cl.Close()
		}
	}
	return nil
}

// setFor returns the set of pool 0 that owns bucket/key (one pool).
func (c *ClusterLayer) setFor(bucket, key string) SetBackend {
	return c.setIn(0, bucket, key)
}

// MakeBucket creates the bucket on every set.
func (c *ClusterLayer) MakeBucket(ctx context.Context, bucket string) error {
	for i, s := range c.sets {
		if err := s.MakeBucket(ctx, bucket); err != nil {
			if i == 0 || !errors.Is(err, ErrBucketExists) {
				return err
			}
		}
	}
	return nil
}

// DeleteBucket deletes an empty bucket from every set.
func (c *ClusterLayer) DeleteBucket(ctx context.Context, bucket string) error {
	for _, s := range c.sets {
		empty, err := s.BucketEmpty(ctx, bucket)
		if err != nil {
			return err
		}
		if !empty {
			return ErrBucketNotEmpty
		}
	}
	for _, s := range c.sets {
		if err := s.DeleteBucket(ctx, bucket); err != nil && !errors.Is(err, ErrBucketNotFound) {
			return err
		}
	}
	return nil
}

func (c *ClusterLayer) BucketInfo(ctx context.Context, bucket string) (BucketInfo, error) {
	return c.sets[0].BucketInfo(ctx, bucket)
}

func (c *ClusterLayer) ListBuckets(ctx context.Context) ([]BucketInfo, error) {
	return c.sets[0].ListBuckets(ctx)
}

func (c *ClusterLayer) PutObject(ctx context.Context, bucket, key string, r io.Reader, opts PutOptions) (ObjectInfo, error) {
	if !c.multi() {
		if err := c.checkClass(opts.StorageClass); err != nil {
			return ObjectInfo{}, err
		}
		oi, err := c.setFor(bucket, key).PutObject(ctx, bucket, key, r, opts)
		oi.StorageClass = c.classOf(0)
		return oi, err
	}
	unlock, err := c.lockKey(ctx, bucket, key)
	if err != nil {
		return ObjectInfo{}, err
	}
	defer unlock()
	p, err := c.writePool(ctx, bucket, key, opts.StorageClass)
	if err != nil {
		return ObjectInfo{}, err
	}
	oi, err := c.setIn(p, bucket, key).PutObject(ctx, bucket, key, r, opts)
	oi.StorageClass = c.classOf(p)
	return oi, err
}

func (c *ClusterLayer) OpenObject(ctx context.Context, bucket, key, versionID string) (Object, error) {
	p := c.readPool(ctx, bucket, key)
	o, err := c.setIn(p, bucket, key).OpenObject(ctx, bucket, key, versionID)
	if err != nil || c.classOf(p) == "" {
		return o, err
	}
	return classObject{o, c.classOf(p)}, nil
}

// classObject reports the storage class of the pool an object is in.
type classObject struct {
	Object
	class string
}

func (o classObject) Info() ObjectInfo {
	oi := o.Object.Info()
	oi.StorageClass = o.class
	return oi
}

func (c *ClusterLayer) StatObject(ctx context.Context, bucket, key, versionID string) (ObjectInfo, error) {
	p := c.readPool(ctx, bucket, key)
	oi, err := c.setIn(p, bucket, key).StatObject(ctx, bucket, key, versionID)
	oi.StorageClass = c.classOf(p)
	return oi, err
}

// changeSet runs fn on the set holding key, under the key lock (several
// pools). A key that exists nowhere goes to the pool new keys go to (a
// delete marker for a missing key).
func (c *ClusterLayer) changeSet(ctx context.Context, bucket, key string, fn func(SetBackend) error) error {
	if !c.multi() {
		return fn(c.setFor(bucket, key))
	}
	unlock, err := c.lockKey(ctx, bucket, key)
	if err != nil {
		return err
	}
	defer unlock()
	p, err := c.settleLocked(ctx, bucket, key)
	if err != nil {
		return err
	}
	if p < 0 {
		if p, err = c.placement(ctx, bucket, key, "", -1); err != nil {
			p = 0
		}
	}
	return fn(c.setIn(p, bucket, key))
}

func (c *ClusterLayer) DeleteObject(ctx context.Context, bucket, key string, opts DeleteOptions) (DeleteResult, error) {
	var res DeleteResult
	err := c.changeSet(ctx, bucket, key, func(s SetBackend) error {
		var err error
		res, err = s.DeleteObject(ctx, bucket, key, opts)
		return err
	})
	return res, err
}

func (c *ClusterLayer) PutObjectTags(ctx context.Context, bucket, key, versionID string, tags map[string]string) error {
	return c.changeSet(ctx, bucket, key, func(s SetBackend) error { return s.PutObjectTags(ctx, bucket, key, versionID, tags) })
}

func (c *ClusterLayer) SetReplicationStatus(ctx context.Context, bucket, key, versionID, status string) error {
	return c.changeSet(ctx, bucket, key, func(s SetBackend) error { return s.SetReplicationStatus(ctx, bucket, key, versionID, status) })
}

func (c *ClusterLayer) PutObjectLock(ctx context.Context, bucket, key, versionID string, u LockUpdate) error {
	return c.changeSet(ctx, bucket, key, func(s SetBackend) error { return s.PutObjectLock(ctx, bucket, key, versionID, u) })
}

func (c *ClusterLayer) ListVersions(ctx context.Context, bucket, key string) ([]ObjectInfo, error) {
	p := c.readPool(ctx, bucket, key)
	vs, err := c.setIn(p, bucket, key).ListVersions(ctx, bucket, key)
	if cl := c.classOf(p); cl != "" {
		for i := range vs {
			vs[i].StorageClass = cl
		}
	}
	return vs, err
}

// GetBucketConfig reads the configuration from set 0.
func (c *ClusterLayer) GetBucketConfig(ctx context.Context, bucket string) (BucketConfig, error) {
	return c.sets[0].GetBucketConfig(ctx, bucket)
}

// PutBucketConfig writes the configuration to every set.
func (c *ClusterLayer) PutBucketConfig(ctx context.Context, bucket string, cfg BucketConfig) error {
	for _, s := range c.sets {
		if err := s.PutBucketConfig(ctx, bucket, cfg); err != nil {
			return err
		}
	}
	return nil
}

// UpdateBucketConfig applies fn to the current configuration and stores it.
func (c *ClusterLayer) UpdateBucketConfig(ctx context.Context, bucket string, fn func(*BucketConfig) error) error {
	c.cfgMu.Lock()
	defer c.cfgMu.Unlock()
	cfg, err := c.GetBucketConfig(ctx, bucket)
	if err != nil {
		return err
	}
	if err := fn(&cfg); err != nil {
		return err
	}
	return c.PutBucketConfig(ctx, bucket, cfg)
}

func (c *ClusterLayer) NewMultipartUpload(ctx context.Context, bucket, key string, opts PutOptions) (UploadInfo, error) {
	if !c.multi() {
		if err := c.checkClass(opts.StorageClass); err != nil {
			return UploadInfo{}, err
		}
		return c.setFor(bucket, key).NewMultipartUpload(ctx, bucket, key, opts)
	}
	unlock, err := c.lockKey(ctx, bucket, key)
	if err != nil {
		return UploadInfo{}, err
	}
	defer unlock()
	p, err := c.writePool(ctx, bucket, key, opts.StorageClass)
	if err != nil {
		return UploadInfo{}, err
	}
	return c.setIn(p, bucket, key).NewMultipartUpload(ctx, bucket, key, opts)
}

func (c *ClusterLayer) uploadSet(ctx context.Context, bucket, key, uploadID string) SetBackend {
	return c.setIn(c.uploadPool(ctx, bucket, key, uploadID), bucket, key)
}

func (c *ClusterLayer) PutObjectPart(ctx context.Context, bucket, key, uploadID string, part int, r io.Reader, opts PartOptions) (PartInfo, error) {
	return c.uploadSet(ctx, bucket, key, uploadID).PutObjectPart(ctx, bucket, key, uploadID, part, r, opts)
}

func (c *ClusterLayer) GetUpload(ctx context.Context, bucket, key, uploadID string) (UploadInfo, error) {
	return c.uploadSet(ctx, bucket, key, uploadID).GetUpload(ctx, bucket, key, uploadID)
}

func (c *ClusterLayer) ListParts(ctx context.Context, bucket, key, uploadID string) ([]PartInfo, error) {
	return c.uploadSet(ctx, bucket, key, uploadID).ListParts(ctx, bucket, key, uploadID)
}

func (c *ClusterLayer) AbortMultipartUpload(ctx context.Context, bucket, key, uploadID string) error {
	return c.uploadSet(ctx, bucket, key, uploadID).AbortMultipartUpload(ctx, bucket, key, uploadID)
}

func (c *ClusterLayer) CompleteMultipartUpload(ctx context.Context, bucket, key, uploadID string, parts []CompletePart, opts PutOptions) (ObjectInfo, error) {
	if !c.multi() {
		oi, err := c.setFor(bucket, key).CompleteMultipartUpload(ctx, bucket, key, uploadID, parts, opts)
		oi.StorageClass = c.classOf(0)
		return oi, err
	}
	unlock, err := c.lockKey(ctx, bucket, key)
	if err != nil {
		return ObjectInfo{}, err
	}
	defer unlock()
	up := c.uploadPool(ctx, bucket, key, uploadID)
	// The new version joins the other versions of the key: move the key to
	// the pool of the upload when it lives elsewhere.
	p, err := c.settleLocked(ctx, bucket, key)
	if err != nil {
		return ObjectInfo{}, err
	}
	if p >= 0 && p != up {
		if _, err := c.moveKeyLocked(ctx, bucket, key, p, up); err != nil {
			return ObjectInfo{}, err
		}
	}
	oi, err := c.setIn(up, bucket, key).CompleteMultipartUpload(ctx, bucket, key, uploadID, parts, opts)
	oi.StorageClass = c.classOf(up)
	return oi, err
}

// ListUploads lists in-progress uploads across all sets, sorted by key and
// then by initiation time.
func (c *ClusterLayer) ListUploads(ctx context.Context, bucket, prefix string) ([]UploadInfo, error) {
	if _, err := c.BucketInfo(ctx, bucket); err != nil {
		return nil, err
	}
	var all []UploadInfo
	for _, s := range c.sets {
		u, err := s.ListUploads(ctx, bucket, prefix)
		if err != nil {
			return nil, err
		}
		all = append(all, u...)
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].Key != all[j].Key {
			return all[i].Key < all[j].Key
		}
		if !all[i].Initiated.Equal(all[j].Initiated) {
			return all[i].Initiated.Before(all[j].Initiated)
		}
		return all[i].UploadID < all[j].UploadID
	})
	return all, nil
}

// skipSuffix sorts after every valid UTF-8 continuation of a prefix: the
// byte 0xFF never appears in UTF-8, so prefix+"\xff" is greater than every
// key that starts with prefix.
const skipSuffix = "\xff"

// ListObjects implements S3 listing semantics (prefix, delimiter, marker,
// max-keys) over all sets. after is exclusive.
func (c *ClusterLayer) ListObjects(ctx context.Context, bucket, prefix, delimiter, after string, maxKeys int) (ListResult, error) {
	var res ListResult
	if _, err := c.BucketInfo(ctx, bucket); err != nil {
		return res, err
	}
	if maxKeys <= 0 {
		return res, nil
	}
	iters := make([]*setIter, len(c.sets))
	for i, s := range c.sets {
		iters[i] = &setIter{b: s, bucket: bucket, prefix: prefix, after: after, grow: delimiter != "", pool: c.setPool[i]}
	}
	seek := func(k string) {
		for _, it := range iters {
			it.seek(k)
		}
	}
	count := 0
	for {
		// Pick the smallest next key across sets.
		var best *setIter
		var bestObj *ObjectInfo
		for _, it := range iters {
			o, err := it.peek(ctx)
			if err != nil {
				return res, err
			}
			if o != nil && (bestObj == nil || o.Key < bestObj.Key || o.Key == bestObj.Key && c.prefer(it, best)) {
				best, bestObj = it, o
			}
		}
		if bestObj == nil {
			break
		}
		key := bestObj.Key
		if delimiter != "" {
			rest := key[len(prefix):]
			if i := strings.Index(rest, delimiter); i >= 0 {
				cp := prefix + rest[:i+len(delimiter)]
				if cp <= after {
					seek(cp + skipSuffix)
					continue
				}
				if count == maxKeys {
					res.IsTruncated = true
					break
				}
				res.Prefixes = append(res.Prefixes, cp)
				res.NextMarker = cp
				count++
				seek(cp + skipSuffix)
				continue
			}
		}
		if count == maxKeys {
			res.IsTruncated = true
			break
		}
		o := *bestObj
		o.StorageClass = c.classOf(best.pool)
		res.Objects = append(res.Objects, o)
		res.NextMarker = key
		count++
		skipKey(iters, key)
	}
	if !res.IsTruncated {
		res.NextMarker = ""
	}
	return res, nil
}

const listBatch = 1000

type setIter struct {
	pool           int // pool position of the set
	b              SetBackend
	bucket, prefix string
	includeDeleted bool
	after          string // exclusive lower bound for the next fetch
	buf            []ObjectInfo
	pos            int
	done           bool
	// grow starts the batches at one key and doubles them up to listBatch,
	// starting again at one after each seek. Delimiter listings use it: a
	// seek past a common prefix throws away the rest of the batch, and the
	// keys of a batch may each cost a read (MinIO's xl.meta below a
	// takeover), so a full batch per common prefix made listing a folder
	// of large folders read every key under them.
	grow bool
	n    int
}

func (it *setIter) batchSize() int {
	if !it.grow {
		return listBatch
	}
	n := max(it.n, 1)
	it.n = min(2*n, listBatch)
	return n
}

func (it *setIter) peek(ctx context.Context) (*ObjectInfo, error) {
	for it.pos >= len(it.buf) {
		if it.done {
			return nil, nil
		}
		size := it.batchSize()
		batch, err := it.b.ListKeys(ctx, it.bucket, it.prefix, it.after, size, it.includeDeleted)
		if err != nil {
			return nil, err
		}
		it.buf, it.pos = batch, 0
		if len(batch) < size {
			it.done = true
		}
		if len(batch) > 0 {
			it.after = batch[len(batch)-1].Key
		}
	}
	return &it.buf[it.pos], nil
}

// prefer reports whether it should be read instead of cur for the same key:
// the copy in a pool that takes data wins over one in a draining pool.
func (c *ClusterLayer) prefer(it, cur *setIter) bool {
	return cur != nil && c.pools[cur.pool].draining.Load() && !c.pools[it.pool].draining.Load()
}

// skipKey moves every iterator whose next key is key past it.
func skipKey(iters []*setIter, key string) {
	for _, it := range iters {
		if it.pos < len(it.buf) && it.buf[it.pos].Key == key {
			it.pos++
		}
	}
}

// seek skips every key <= k.
func (it *setIter) seek(k string) {
	for it.pos < len(it.buf) && it.buf[it.pos].Key <= k {
		it.pos++
	}
	if it.pos >= len(it.buf) && !it.done && k > it.after {
		it.after = k
		it.n = 1
	}
}

// VersionsResult is the result of ListObjectVersions.
type VersionsResult struct {
	// Versions holds versions and delete markers in S3 order: by key, then
	// newest first.
	Versions            []ObjectInfo
	Prefixes            []string
	IsTruncated         bool
	NextKeyMarker       string
	NextVersionIDMarker string
}

// ListObjectVersions implements S3 ListObjectVersions over all sets.
func (c *ClusterLayer) ListObjectVersions(ctx context.Context, bucket, prefix, delimiter, keyMarker, versionIDMarker string, maxKeys int) (VersionsResult, error) {
	var res VersionsResult
	if _, err := c.BucketInfo(ctx, bucket); err != nil {
		return res, err
	}
	if maxKeys <= 0 {
		return res, nil
	}
	count := 0
	full := func() bool { return count >= maxKeys }
	emit := func(v ObjectInfo) {
		res.Versions = append(res.Versions, v)
		res.NextKeyMarker, res.NextVersionIDMarker = v.Key, v.VersionID
		count++
	}
	// Remaining versions of the marker key come first.
	if keyMarker != "" && versionIDMarker != "" {
		vs, err := c.ListVersions(ctx, bucket, keyMarker)
		if err != nil {
			return res, err
		}
		past := false
		for _, v := range vs {
			if !past {
				past = v.VersionID == versionIDMarker
				continue
			}
			if full() {
				res.IsTruncated = true
				return res, nil
			}
			emit(v)
		}
	}
	after := keyMarker
	iters := make([]*setIter, len(c.sets))
	for i, s := range c.sets {
		iters[i] = &setIter{b: s, bucket: bucket, prefix: prefix, after: after, includeDeleted: true, grow: delimiter != "", pool: c.setPool[i]}
	}
	seek := func(k string) {
		for _, it := range iters {
			it.seek(k)
		}
	}
	for {
		var bestObj *ObjectInfo
		for _, it := range iters {
			o, err := it.peek(ctx)
			if err != nil {
				return res, err
			}
			if o != nil && (bestObj == nil || o.Key < bestObj.Key) {
				bestObj = o
			}
		}
		if bestObj == nil {
			break
		}
		key := bestObj.Key
		if delimiter != "" {
			rest := key[len(prefix):]
			if i := strings.Index(rest, delimiter); i >= 0 {
				cp := prefix + rest[:i+len(delimiter)]
				if cp <= after {
					seek(cp + skipSuffix)
					continue
				}
				if full() {
					res.IsTruncated = true
					break
				}
				res.Prefixes = append(res.Prefixes, cp)
				res.NextKeyMarker, res.NextVersionIDMarker = cp, ""
				count++
				seek(cp + skipSuffix)
				continue
			}
		}
		vs, err := c.ListVersions(ctx, bucket, key)
		if err != nil {
			return res, err
		}
		skipKey(iters, key)
		for _, v := range vs {
			if full() {
				res.IsTruncated = true
				return res, nil
			}
			emit(v)
		}
	}
	if !res.IsTruncated {
		res.NextKeyMarker, res.NextVersionIDMarker = "", ""
	}
	return res, nil
}

// UsageReporter is implemented by backends that can report bucket usage
// cheaply (from their index).
type UsageReporter interface {
	BucketUsage(bucket string) (objects, bytes int64, err error)
}

// BucketUsage returns the number and size of current objects in a bucket.
func (c *ClusterLayer) BucketUsage(bucket string) (objects, bytes int64, err error) {
	for _, s := range c.sets {
		u, ok := s.(UsageReporter)
		if !ok {
			continue
		}
		o, b, err := u.BucketUsage(bucket)
		if err != nil {
			return 0, 0, err
		}
		objects += o
		bytes += b
	}
	return objects, bytes, nil
}

// Heal runs Heal on every set that supports it. It returns ErrNotHealable
// when no set does.
func (c *ClusterLayer) Heal(ctx context.Context, opts HealOptions, fn func(HealItem)) error {
	any := false
	for _, s := range c.sets {
		h, ok := s.(Healer)
		if !ok {
			continue
		}
		any = true
		if err := h.Heal(ctx, opts, fn); err != nil {
			return err
		}
	}
	if !any {
		return ErrNotHealable
	}
	return nil
}

// ErrNotHealable is returned by Heal when the backend cannot verify data.
var ErrNotHealable = errors.New("the storage backend does not support healing")
