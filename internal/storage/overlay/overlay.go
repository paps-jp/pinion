// SPDX-License-Identifier: MIT OR Apache-2.0

// Package overlay serves a MinIO deployment in place (MinIO takeover): the
// objects MinIO wrote stay where they are and are read in MinIO's format
// (lower, read-only), while every change goes to a Pinion set (upper).
//
// A key is served by exactly one side:
//   - lower only: a MinIO key nothing has changed;
//   - upper only: a key created on Pinion;
//   - upper with LowerHidden: a MinIO key that was changed. Before the first
//     change of such a key, its MinIO versions are copied into the upper set
//     unchanged (copy-up: version IDs, dates, ETags, metadata, Object Lock),
//     so the versioning and Object Lock rules of the upper set apply as
//     usual. An unversioned overwrite or delete of a plain object only
//     records a whiteout instead of copying the data.
//
// Listings merge both sides in key order without collecting keys. The MinIO
// files are never written, so stopping Pinion and starting MinIO again
// gives back MinIO's state (without the changes made meanwhile).
package overlay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/paps-jp/pinion/internal/minioformat"
	"github.com/paps-jp/pinion/internal/storage"
	"github.com/paps-jp/pinion/internal/storage/disk"
	"github.com/paps-jp/pinion/internal/storage/objmeta"
)

// Set implements storage.SetBackend over a Pinion disk set and a MinIO
// deployment.
type Set struct {
	upper *disk.Set
	lower *minioformat.Deployment
	lb    *minioformat.Backend

	mu    sync.Mutex
	state stateFile
	path  string

	usage   map[string]minioformat.BucketUsage
	usageAt time.Time

	conv *converter
}

var (
	_ storage.SetBackend    = (*Set)(nil)
	_ storage.Healer        = (*Set)(nil)
	_ storage.UsageReporter = (*Set)(nil)
)

// stateFile is .pinion.sys/takeover.json in the upper set.
type stateFile struct {
	Version      int                     `json:"version"`
	DeploymentID string                  `json:"minioDeploymentId"`
	Buckets      map[string]*bucketState `json:"buckets"`
}

type bucketState struct {
	Imported time.Time `json:"imported"`
	// Detached is set when the bucket was deleted on Pinion: the MinIO
	// bucket underneath is not served any more.
	Detached bool `json:"detached,omitempty"`
}

// New opens the takeover of lower by upper. On the first start the MinIO
// buckets are created in the upper set with their creation time and
// configuration (policy, lifecycle, versioning, tags, Object Lock, ...).
func New(ctx context.Context, upper *disk.Set, lower *minioformat.Deployment) (*Set, error) {
	s := &Set{upper: upper, lower: lower, lb: minioformat.NewBackend(lower),
		path: filepath.Join(upper.Root(), ".pinion.sys", "takeover.json")}
	raw, err := os.ReadFile(s.path)
	switch {
	case err == nil:
		if err := json.Unmarshal(raw, &s.state); err != nil {
			return nil, fmt.Errorf("%s: %w", s.path, err)
		}
		if s.state.DeploymentID != lower.ID {
			return nil, fmt.Errorf("this Pinion data directory took over MinIO deployment %s, not %s", s.state.DeploymentID, lower.ID)
		}
	case errors.Is(err, os.ErrNotExist):
		s.state = stateFile{Version: 1, DeploymentID: lower.ID}
	default:
		return nil, err
	}
	if s.state.Buckets == nil {
		s.state.Buckets = map[string]*bucketState{}
	}
	names, err := lower.Buckets()
	if err != nil {
		return nil, err
	}
	for _, name := range names {
		if _, ok := s.state.Buckets[name]; ok {
			continue
		}
		info, err := s.lb.BucketInfo(ctx, name)
		if err != nil {
			return nil, err
		}
		cfg, err := s.lb.GetBucketConfig(ctx, name)
		if err != nil {
			return nil, fmt.Errorf("bucket %s: read the MinIO configuration: %w", name, err)
		}
		if err := upper.ImportBucket(ctx, name, info.Created, cfg); err != nil {
			return nil, err
		}
		s.state.Buckets[name] = &bucketState{Imported: time.Now().UTC()}
	}
	if err := s.save(); err != nil {
		return nil, err
	}
	s.usage, s.usageAt, _ = lower.Usage()
	if s.conv, err = newConverter(s); err != nil {
		return nil, err
	}
	return s, nil
}

// Start resumes a conversion that was running when the server stopped.
func (s *Set) Start(ctx context.Context) { s.resumeConvert(ctx) }

func (s *Set) save() error {
	raw, err := json.MarshalIndent(s.state, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// Close stops the conversion (it resumes at the next start) and closes the
// upper set.
func (s *Set) Close() error {
	c := s.conv
	c.mu.Lock()
	cancel, done := c.cancel, c.done
	c.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
	return s.upper.Close()
}

// LowerDeployment returns the MinIO deployment ID.
func (s *Set) LowerDeployment() string { return s.lower.ID }

// Lower returns the MinIO deployment served underneath.
func (s *Set) Lower() *minioformat.Deployment { return s.lower }

// lowerActive reports whether the MinIO bucket underneath is served.
func (s *Set) lowerActive(bucket string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.state.Buckets[bucket]
	return ok && !b.Detached
}

type upperOnlyKey struct{}

// UpperOnly returns a context in which listings show only the keys the
// Pinion set holds (the lifecycle scanner of a takeover uses it, so it does
// not walk the whole MinIO deployment every hour).
func UpperOnly(ctx context.Context) context.Context {
	return context.WithValue(ctx, upperOnlyKey{}, true)
}

func upperOnly(ctx context.Context) bool { return ctx.Value(upperOnlyKey{}) != nil }

// onUpper reports whether key is served by the upper set.
func (s *Set) onUpper(bucket, key string) (bool, error) {
	if !s.lowerActive(bucket) {
		return true, nil
	}
	return s.upper.HasKey(bucket, key)
}

// ---------------------------------------------------------------- buckets

func (s *Set) MakeBucket(ctx context.Context, name string) error {
	return s.upper.MakeBucket(ctx, name)
}

func (s *Set) DeleteBucket(ctx context.Context, name string) error {
	empty, err := s.BucketEmpty(ctx, name)
	if err != nil {
		return err
	}
	if !empty {
		return storage.ErrBucketNotEmpty
	}
	if err := s.upper.DeleteBucket(ctx, name); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if b, ok := s.state.Buckets[name]; ok && !b.Detached {
		b.Detached = true
		return s.save()
	}
	return nil
}

func (s *Set) BucketInfo(ctx context.Context, name string) (storage.BucketInfo, error) {
	return s.upper.BucketInfo(ctx, name)
}

func (s *Set) ListBuckets(ctx context.Context) ([]storage.BucketInfo, error) {
	return s.upper.ListBuckets(ctx)
}

func (s *Set) BucketEmpty(ctx context.Context, name string) (bool, error) {
	if _, err := s.upper.BucketInfo(ctx, name); err != nil {
		return false, err
	}
	keys, err := s.ListKeys(ctx, name, "", "", 1, true)
	return len(keys) == 0, err
}

func (s *Set) GetBucketConfig(ctx context.Context, name string) (storage.BucketConfig, error) {
	return s.upper.GetBucketConfig(ctx, name)
}

func (s *Set) PutBucketConfig(ctx context.Context, name string, cfg storage.BucketConfig) error {
	return s.upper.PutBucketConfig(ctx, name, cfg)
}

// ---------------------------------------------------------------- copy-up

// ErrNotCopyable is returned when a MinIO key has to be copied into the
// Pinion set before a change but cannot be read (encrypted or compressed by
// MinIO).
var ErrNotCopyable = errors.New("the MinIO object cannot be changed: it is encrypted or compressed by MinIO")

// ensureUpper moves key to the upper set before a change. light allows a
// whiteout instead of a copy when the change replaces or removes the whole
// key of an unversioned bucket (the MinIO data is then not needed).
func (s *Set) ensureUpper(ctx context.Context, bucket, key string, light bool) error {
	if !s.lowerActive(bucket) {
		return nil
	}
	unlock := s.upper.LockKey(bucket, key)
	defer unlock()
	if has, err := s.upper.HasKey(bucket, key); err != nil || has {
		return err
	}
	vs, err := s.lower.Versions(bucket, key)
	if errors.Is(err, minioformat.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the MinIO object %s/%s: %w", bucket, key, err)
	}
	if light && s.wholeKeyReplaceable(ctx, bucket, vs) {
		return s.upper.HideLowerLocked(bucket, key)
	}
	return s.copyUpLocked(bucket, key, vs)
}

// wholeKeyReplaceable reports whether an unversioned overwrite or delete
// may drop the MinIO key without copying it: the bucket is not versioned
// and the key is a single null version that Object Lock does not protect.
func (s *Set) wholeKeyReplaceable(ctx context.Context, bucket string, vs []minioformat.Version) bool {
	cfg, err := s.upper.GetBucketConfig(ctx, bucket)
	if err != nil || cfg.Versioning != "" || len(vs) != 1 || vs[0].ID != storage.NullVersionID {
		return false
	}
	info := vs[0].Info(bucket, "", true)
	return !info.LegalHold && !info.Retention.Active(time.Now())
}

func (s *Set) copyUpLocked(bucket, key string, vs []minioformat.Version) error {
	ivs := make([]disk.ImportVersion, 0, len(vs))
	var closers []io.Closer
	defer func() {
		for _, c := range closers {
			c.Close()
		}
	}()
	for i := range vs {
		ov, err := vs[i].ObjMeta()
		if errors.Is(err, minioformat.ErrUnsupported) {
			return fmt.Errorf("%s/%s: %w", bucket, key, ErrNotCopyable)
		}
		if err != nil {
			return err
		}
		iv := disk.ImportVersion{Version: ov}
		if !ov.DeleteMarker {
			r, _, err := s.lower.OpenVersion(bucket, key, vs[i].ID)
			if err != nil {
				return fmt.Errorf("read the MinIO object %s/%s: %w", bucket, key, err)
			}
			closers = append(closers, r)
			iv.Data = r
		}
		ivs = append(ivs, iv)
	}
	return s.upper.ImportLocked(bucket, key, ivs)
}

// CopyUp copies key into the upper set if it is still served by MinIO
// (used to convert the deployment key by key).
func (s *Set) CopyUp(ctx context.Context, bucket, key string) error {
	return s.ensureUpper(ctx, bucket, key, false)
}

// ---------------------------------------------------------------- objects

func conditional(opts storage.PutOptions) bool { return opts.IfMatch != "" || opts.IfNoneMatch != "" }

func (s *Set) PutObject(ctx context.Context, bucket, key string, r io.Reader, opts storage.PutOptions) (storage.ObjectInfo, error) {
	if err := s.ensureUpper(ctx, bucket, key, !conditional(opts)); err != nil {
		return storage.ObjectInfo{}, err
	}
	return s.upper.PutObject(ctx, bucket, key, r, opts)
}

func (s *Set) DeleteObject(ctx context.Context, bucket, key string, opts storage.DeleteOptions) (storage.DeleteResult, error) {
	up, err := s.onUpper(bucket, key)
	if err != nil {
		return storage.DeleteResult{}, err
	}
	hid := !up
	if err := s.ensureUpper(ctx, bucket, key, opts.VersionID == ""); err != nil {
		return storage.DeleteResult{}, err
	}
	res, err := s.upper.DeleteObject(ctx, bucket, key, opts)
	if hid && errors.Is(err, storage.ErrObjectNotFound) && opts.VersionID == "" {
		return storage.DeleteResult{}, nil // the whiteout removed the MinIO object
	}
	return res, err
}

func (s *Set) PutObjectTags(ctx context.Context, bucket, key, vid string, tags map[string]string) error {
	if err := s.ensureUpper(ctx, bucket, key, false); err != nil {
		return err
	}
	return s.upper.PutObjectTags(ctx, bucket, key, vid, tags)
}

func (s *Set) PutObjectLock(ctx context.Context, bucket, key, vid string, u storage.LockUpdate) error {
	if err := s.ensureUpper(ctx, bucket, key, false); err != nil {
		return err
	}
	return s.upper.PutObjectLock(ctx, bucket, key, vid, u)
}

func (s *Set) SetReplicationStatus(ctx context.Context, bucket, key, vid, status string) error {
	if err := s.ensureUpper(ctx, bucket, key, false); err != nil {
		return err
	}
	return s.upper.SetReplicationStatus(ctx, bucket, key, vid, status)
}

func (s *Set) StatObject(ctx context.Context, bucket, key, vid string) (storage.ObjectInfo, error) {
	if up, err := s.onUpper(bucket, key); err != nil {
		return storage.ObjectInfo{}, err
	} else if up {
		return s.upper.StatObject(ctx, bucket, key, vid)
	}
	return s.lb.StatObject(ctx, bucket, key, vid)
}

func (s *Set) OpenObject(ctx context.Context, bucket, key, vid string) (storage.Object, error) {
	if up, err := s.onUpper(bucket, key); err != nil {
		return nil, err
	} else if up {
		return s.upper.OpenObject(ctx, bucket, key, vid)
	}
	return s.lb.OpenObject(ctx, bucket, key, vid)
}

func (s *Set) ListVersions(ctx context.Context, bucket, key string) ([]storage.ObjectInfo, error) {
	if upperOnly(ctx) {
		return s.upper.ListVersions(ctx, bucket, key)
	}
	if up, err := s.onUpper(bucket, key); err != nil {
		return nil, err
	} else if up {
		return s.upper.ListVersions(ctx, bucket, key)
	}
	vs, err := s.lb.ListVersions(ctx, bucket, key)
	if errors.Is(err, storage.ErrObjectNotFound) {
		return nil, nil
	}
	return vs, err
}

// listBatch is the page size used on each side while merging.
const listBatch = 1000

// ListKeys merges the upper index and the MinIO keys in key order; a key the
// upper set has (versions or a whiteout) hides the MinIO key.
func (s *Set) ListKeys(ctx context.Context, bucket, prefix, after string, limit int, includeDeleted bool) ([]storage.ObjectInfo, error) {
	if _, err := s.upper.BucketInfo(ctx, bucket); err != nil {
		return nil, err
	}
	lowerOn := s.lowerActive(bucket) && !upperOnly(ctx)
	batch := max(limit, 1)
	batch = min(batch, listBatch)
	var (
		ub           []objmeta.Entry
		lb           []storage.ObjectInfo
		ui, li       int
		ua, la       = after, after
		uDone, lDone = false, !lowerOn
		out          []storage.ObjectInfo
	)
	for limit <= 0 || len(out) < limit {
		if ui == len(ub) && !uDone {
			var err error
			if ub, err = s.upper.ListEntries(bucket, prefix, ua, batch); err != nil {
				return nil, err
			}
			ui, uDone = 0, len(ub) < batch
			if len(ub) > 0 {
				ua = ub[len(ub)-1].Key
			}
		}
		if li == len(lb) && !lDone {
			var err error
			if lb, err = s.lb.ListKeys(ctx, bucket, prefix, la, batch, includeDeleted); err != nil {
				return nil, err
			}
			li, lDone = 0, len(lb) < batch
			if len(lb) > 0 {
				la = lb[len(lb)-1].Key
			}
		}
		haveU, haveL := ui < len(ub), li < len(lb)
		switch {
		case !haveU && !haveL:
			return out, nil
		case haveU && (!haveL || ub[ui].Key <= lb[li].Key):
			e := ub[ui]
			ui++
			if haveL && lb[li].Key == e.Key {
				li++
			}
			if e.Whiteout || (e.Deleted && !includeDeleted) {
				continue
			}
			out = append(out, e.Info(bucket))
		default:
			out = append(out, lb[li])
			li++
		}
	}
	return out, nil
}

// ---------------------------------------------------------------- multipart

func (s *Set) NewMultipartUpload(ctx context.Context, bucket, key string, opts storage.PutOptions) (storage.UploadInfo, error) {
	return s.upper.NewMultipartUpload(ctx, bucket, key, opts)
}

func (s *Set) PutObjectPart(ctx context.Context, bucket, key, uploadID string, part int, r io.Reader, opts storage.PartOptions) (storage.PartInfo, error) {
	return s.upper.PutObjectPart(ctx, bucket, key, uploadID, part, r, opts)
}

func (s *Set) GetUpload(ctx context.Context, bucket, key, uploadID string) (storage.UploadInfo, error) {
	return s.upper.GetUpload(ctx, bucket, key, uploadID)
}

func (s *Set) ListParts(ctx context.Context, bucket, key, uploadID string) ([]storage.PartInfo, error) {
	return s.upper.ListParts(ctx, bucket, key, uploadID)
}

func (s *Set) ListUploads(ctx context.Context, bucket, prefix string) ([]storage.UploadInfo, error) {
	return s.upper.ListUploads(ctx, bucket, prefix)
}

func (s *Set) AbortMultipartUpload(ctx context.Context, bucket, key, uploadID string) error {
	return s.upper.AbortMultipartUpload(ctx, bucket, key, uploadID)
}

func (s *Set) CompleteMultipartUpload(ctx context.Context, bucket, key, uploadID string, parts []storage.CompletePart, opts storage.PutOptions) (storage.ObjectInfo, error) {
	if err := s.ensureUpper(ctx, bucket, key, !conditional(opts)); err != nil {
		return storage.ObjectInfo{}, err
	}
	return s.upper.CompleteMultipartUpload(ctx, bucket, key, uploadID, parts, opts)
}

// ---------------------------------------------------------------- health and usage

// Heal checks the upper set (the MinIO data is read-only).
func (s *Set) Heal(ctx context.Context, opts storage.HealOptions, fn func(storage.HealItem)) error {
	return s.upper.Heal(ctx, opts, fn)
}

// BucketUsage adds the upper set's usage and MinIO's last recorded usage of
// the bucket underneath (an estimate: keys replaced on Pinion are counted
// on both sides until MinIO's numbers are refreshed by a conversion).
func (s *Set) BucketUsage(bucket string) (int64, int64, error) {
	objects, bytes, err := s.upper.BucketUsage(bucket)
	if err != nil {
		return 0, 0, err
	}
	if s.lowerActive(bucket) {
		if u, ok := s.usage[bucket]; ok {
			objects += u.Objects
			bytes += u.Size
		}
		// Keys converted since MinIO counted are no longer in MinIO.
		st := s.ConvertStatus()
		if b := st.Buckets[bucket]; b != nil {
			objects = max(objects-b.Converted, 0)
			bytes = max(bytes-b.Bytes, 0)
		}
	}
	return objects, bytes, nil
}
