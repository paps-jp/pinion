// SPDX-License-Identifier: MIT OR Apache-2.0

package storage

import (
	"context"
	"errors"
	"io"
	"sort"
	"strings"
	"sync"

	"github.com/paps-jp/pinion/internal/topology"
)

// ClusterLayer is the object layer used by the S3 API. It routes each object
// to the set that owns it and merges results across sets.
type ClusterLayer struct {
	topo *topology.Cluster
	// sets is indexed by set index within pool 0 (P0 has one pool).
	sets []SetBackend

	cfgMu sync.Mutex // serializes read-modify-write of bucket configs
}

// NewClusterLayer creates a cluster layer. len(sets) must match the number
// of sets in pool 0 of topo.
func NewClusterLayer(topo *topology.Cluster, sets []SetBackend) *ClusterLayer {
	if len(sets) != len(topo.Pools[0].Sets) {
		panic("storage: set count does not match topology")
	}
	return &ClusterLayer{topo: topo, sets: sets}
}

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

func (c *ClusterLayer) setFor(bucket, key string) SetBackend {
	_, s := c.topo.Locate(bucket, key)
	return c.sets[s]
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
	return c.setFor(bucket, key).PutObject(ctx, bucket, key, r, opts)
}

func (c *ClusterLayer) OpenObject(ctx context.Context, bucket, key, versionID string) (Object, error) {
	return c.setFor(bucket, key).OpenObject(ctx, bucket, key, versionID)
}

func (c *ClusterLayer) StatObject(ctx context.Context, bucket, key, versionID string) (ObjectInfo, error) {
	return c.setFor(bucket, key).StatObject(ctx, bucket, key, versionID)
}

func (c *ClusterLayer) DeleteObject(ctx context.Context, bucket, key string, opts DeleteOptions) (DeleteResult, error) {
	return c.setFor(bucket, key).DeleteObject(ctx, bucket, key, opts)
}

func (c *ClusterLayer) PutObjectTags(ctx context.Context, bucket, key, versionID string, tags map[string]string) error {
	return c.setFor(bucket, key).PutObjectTags(ctx, bucket, key, versionID, tags)
}

func (c *ClusterLayer) SetReplicationStatus(ctx context.Context, bucket, key, versionID, status string) error {
	return c.setFor(bucket, key).SetReplicationStatus(ctx, bucket, key, versionID, status)
}

func (c *ClusterLayer) PutObjectLock(ctx context.Context, bucket, key, versionID string, u LockUpdate) error {
	return c.setFor(bucket, key).PutObjectLock(ctx, bucket, key, versionID, u)
}

func (c *ClusterLayer) ListVersions(ctx context.Context, bucket, key string) ([]ObjectInfo, error) {
	return c.setFor(bucket, key).ListVersions(ctx, bucket, key)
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
	return c.setFor(bucket, key).NewMultipartUpload(ctx, bucket, key, opts)
}

func (c *ClusterLayer) PutObjectPart(ctx context.Context, bucket, key, uploadID string, part int, r io.Reader, opts PartOptions) (PartInfo, error) {
	return c.setFor(bucket, key).PutObjectPart(ctx, bucket, key, uploadID, part, r, opts)
}

func (c *ClusterLayer) GetUpload(ctx context.Context, bucket, key, uploadID string) (UploadInfo, error) {
	return c.setFor(bucket, key).GetUpload(ctx, bucket, key, uploadID)
}

func (c *ClusterLayer) ListParts(ctx context.Context, bucket, key, uploadID string) ([]PartInfo, error) {
	return c.setFor(bucket, key).ListParts(ctx, bucket, key, uploadID)
}

func (c *ClusterLayer) AbortMultipartUpload(ctx context.Context, bucket, key, uploadID string) error {
	return c.setFor(bucket, key).AbortMultipartUpload(ctx, bucket, key, uploadID)
}

func (c *ClusterLayer) CompleteMultipartUpload(ctx context.Context, bucket, key, uploadID string, parts []CompletePart, opts PutOptions) (ObjectInfo, error) {
	return c.setFor(bucket, key).CompleteMultipartUpload(ctx, bucket, key, uploadID, parts, opts)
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
		iters[i] = &setIter{b: s, bucket: bucket, prefix: prefix, after: after, grow: delimiter != ""}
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
			if o != nil && (bestObj == nil || o.Key < bestObj.Key) {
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
		res.Objects = append(res.Objects, *bestObj)
		res.NextMarker = key
		count++
		best.pos++
	}
	if !res.IsTruncated {
		res.NextMarker = ""
	}
	return res, nil
}

const listBatch = 1000

type setIter struct {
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
		iters[i] = &setIter{b: s, bucket: bucket, prefix: prefix, after: after, includeDeleted: true, grow: delimiter != ""}
	}
	seek := func(k string) {
		for _, it := range iters {
			it.seek(k)
		}
	}
	for {
		var best *setIter
		var bestObj *ObjectInfo
		for _, it := range iters {
			o, err := it.peek(ctx)
			if err != nil {
				return res, err
			}
			if o != nil && (bestObj == nil || o.Key < bestObj.Key) {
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
		best.pos++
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
