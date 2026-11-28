// SPDX-License-Identifier: MIT OR Apache-2.0

package minioformat

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/paps-jp/pinion/internal/storage"
)

// ErrReadOnly is returned by every write to a Backend.
var ErrReadOnly = errors.New("minioformat: the MinIO deployment is opened read-only")

// Backend serves a MinIO deployment as a read-only storage.SetBackend, so
// Pinion's S3 API (and with it `pinion migrate`) can read it.
type Backend struct {
	d *Deployment

	mu   sync.Mutex
	keys map[string][]string // bucket -> sorted keys (the deployment does not change)
}

// NewBackend returns a read-only backend over d.
func NewBackend(d *Deployment) *Backend { return &Backend{d: d, keys: map[string][]string{}} }

var _ storage.SetBackend = (*Backend)(nil)

func (b *Backend) bucketKeys(bucket string) ([]string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if k, ok := b.keys[bucket]; ok {
		return k, nil
	}
	if !b.hasBucket(bucket) {
		return nil, storage.ErrBucketNotFound
	}
	k, err := b.d.Keys(bucket)
	if err != nil {
		return nil, err
	}
	b.keys[bucket] = k
	return k, nil
}

func (b *Backend) hasBucket(bucket string) bool {
	names, _ := b.d.Buckets()
	i := sort.SearchStrings(names, bucket)
	return i < len(names) && names[i] == bucket
}

// ListBuckets lists the buckets with their creation time.
func (b *Backend) ListBuckets(ctx context.Context) ([]storage.BucketInfo, error) {
	names, err := b.d.Buckets()
	if err != nil {
		return nil, err
	}
	out := make([]storage.BucketInfo, 0, len(names))
	for _, n := range names {
		info := storage.BucketInfo{Name: n}
		if m, err := b.d.BucketMetadata(n); err == nil {
			info.Created = m.Created
		}
		out = append(out, info)
	}
	return out, nil
}

// BucketInfo describes a bucket.
func (b *Backend) BucketInfo(ctx context.Context, bucket string) (storage.BucketInfo, error) {
	if !b.hasBucket(bucket) {
		return storage.BucketInfo{}, storage.ErrBucketNotFound
	}
	info := storage.BucketInfo{Name: bucket}
	if m, err := b.d.BucketMetadata(bucket); err == nil {
		info.Created = m.Created
	}
	return info, nil
}

// BucketEmpty reports whether the bucket has no keys.
func (b *Backend) BucketEmpty(ctx context.Context, bucket string) (bool, error) {
	k, err := b.bucketKeys(bucket)
	return len(k) == 0, err
}

// GetBucketConfig maps MinIO's bucket metadata to Pinion's bucket config.
func (b *Backend) GetBucketConfig(ctx context.Context, bucket string) (storage.BucketConfig, error) {
	if !b.hasBucket(bucket) {
		return storage.BucketConfig{}, storage.ErrBucketNotFound
	}
	m, err := b.d.BucketMetadata(bucket)
	if errors.Is(err, ErrNotFound) {
		return storage.BucketConfig{}, nil
	}
	if err != nil {
		return storage.BucketConfig{}, err
	}
	return BucketConfig(m), nil
}

// BucketConfig converts MinIO bucket metadata (S3 XML and JSON documents)
// to a storage.BucketConfig.
func BucketConfig(m *BucketMetadata) storage.BucketConfig {
	cfg := storage.BucketConfig{
		Policy:       m.Configs["PolicyConfigJSON"],
		Lifecycle:    m.Configs["LifecycleConfigXML"],
		Notification: m.Configs["NotificationConfigXML"],
		ObjectLock:   m.Configs["ObjectLockConfigXML"],
		Encryption:   m.Configs["EncryptionConfigXML"],
		Replication:  m.Configs["ReplicationConfigXML"],
	}
	if v := m.Configs["VersioningConfigXML"]; len(v) > 0 {
		var x struct {
			Status string `xml:"Status"`
		}
		if xml.Unmarshal(v, &x) == nil {
			cfg.Versioning = x.Status
		}
	}
	if m.LockEnabled && cfg.Versioning == "" {
		cfg.Versioning = storage.VersioningEnabled // Object Lock implies versioning
	}
	if t := m.Configs["TaggingConfigXML"]; len(t) > 0 {
		var x struct {
			Tags []struct {
				Key   string `xml:"Key"`
				Value string `xml:"Value"`
			} `xml:"TagSet>Tag"`
		}
		if xml.Unmarshal(t, &x) == nil && len(x.Tags) > 0 {
			cfg.Tags = map[string]string{}
			for _, tg := range x.Tags {
				cfg.Tags[tg.Key] = tg.Value
			}
		}
	}
	return cfg
}

// sysHeaders are the standard headers MinIO keeps (lower case) in MetaUsr.
var sysHeaders = []string{"cache-control", "content-disposition", "content-encoding", "content-language", "expires"}

// Info converts a version to a storage.ObjectInfo.
func (v *Version) Info(bucket, key string, latest bool) storage.ObjectInfo {
	info := storage.ObjectInfo{Bucket: bucket, Key: key, VersionID: v.ID, IsLatest: latest, ModTime: v.ModTime}
	if v.Type == TypeDelete {
		info.DeleteMarker = true
		return info
	}
	info.Size = v.Size
	info.ETag = v.ETag()
	info.ContentType = v.ContentType()
	if um := v.UserMetadata(); len(um) > 0 {
		info.UserMeta = um
	}
	for _, h := range sysHeaders {
		if val, ok := v.MetaUsr[h]; ok {
			if info.SysMeta == nil {
				info.SysMeta = map[string]string{}
			}
			info.SysMeta[h] = val
		}
	}
	if q, err := url.ParseQuery(v.Tags()); err == nil && len(q) > 0 {
		info.Tags = map[string]string{}
		for k := range q {
			info.Tags[k] = q.Get(k)
		}
	}
	if mode := v.MetaUsr["x-amz-object-lock-mode"]; mode != "" {
		if until, err := time.Parse(time.RFC3339Nano, v.MetaUsr["x-amz-object-lock-retain-until-date"]); err == nil {
			info.Retention = &storage.Retention{Mode: mode, Until: until.UTC()}
		}
	}
	info.LegalHold = v.MetaUsr["x-amz-object-lock-legal-hold"] == "ON"
	info.Multipart = strings.Contains(info.ETag, "-")
	if info.Multipart {
		for _, p := range v.Parts {
			info.Parts = append(info.Parts, storage.PartInfo{Number: p.Number, Size: p.ActualSize})
		}
	}
	return info
}

func (b *Backend) versions(bucket, key string) ([]Version, error) {
	if !b.hasBucket(bucket) {
		return nil, storage.ErrBucketNotFound
	}
	vs, err := b.d.Versions(bucket, key)
	if errors.Is(err, ErrNotFound) {
		return nil, storage.ErrObjectNotFound
	}
	if errors.Is(err, ErrQuorum) {
		return nil, fmt.Errorf("%w: %v", storage.ErrReadQuorum, err)
	}
	return vs, err
}

func pick(vs []Version, versionID string) (*Version, bool, error) {
	for i := range vs {
		if versionID == "" || vs[i].ID == versionID {
			return &vs[i], i == 0, nil
		}
	}
	if versionID == "" {
		return nil, false, storage.ErrObjectNotFound
	}
	return nil, false, storage.ErrVersionNotFound
}

// StatObject describes a version ("" = latest).
func (b *Backend) StatObject(ctx context.Context, bucket, key, versionID string) (storage.ObjectInfo, error) {
	vs, err := b.versions(bucket, key)
	if err != nil {
		return storage.ObjectInfo{}, err
	}
	v, latest, err := pick(vs, versionID)
	if err != nil {
		return storage.ObjectInfo{}, err
	}
	if v.Type == TypeDelete {
		return v.Info(bucket, key, latest), &storage.DeleteMarkerError{VersionID: v.ID}
	}
	return v.Info(bucket, key, latest), nil
}

type object struct {
	b    *Backend
	info storage.ObjectInfo
}

func (o *object) Info() storage.ObjectInfo { return o.info }
func (o *object) Close() error             { return nil }

// Reader reads [offset, offset+length). A read of the whole object is
// checked against the ETag when it reaches the end.
func (o *object) Reader(offset, length int64) (io.ReadCloser, error) {
	if offset < 0 || length < 0 || offset+length > o.info.Size {
		return nil, fmt.Errorf("invalid range %d+%d for size %d", offset, length, o.info.Size)
	}
	r, _, err := o.b.d.OpenVersion(o.info.Bucket, o.info.Key, o.info.VersionID)
	if err != nil {
		return nil, err
	}
	if offset == 0 && length == o.info.Size {
		return r, nil // read to EOF, so the ETag is checked
	}
	if offset > 0 {
		if _, err := io.CopyN(io.Discard, r, offset); err != nil {
			r.Close()
			return nil, err
		}
	}
	return struct {
		io.Reader
		io.Closer
	}{io.LimitReader(r, length), r}, nil
}

// OpenObject opens a version ("" = latest).
func (b *Backend) OpenObject(ctx context.Context, bucket, key, versionID string) (storage.Object, error) {
	info, err := b.StatObject(ctx, bucket, key, versionID)
	if err != nil {
		return nil, err
	}
	return &object{b: b, info: info}, nil
}

// ListVersions returns every version of key, newest first.
func (b *Backend) ListVersions(ctx context.Context, bucket, key string) ([]storage.ObjectInfo, error) {
	vs, err := b.versions(bucket, key)
	if err != nil {
		return nil, err
	}
	out := make([]storage.ObjectInfo, len(vs))
	for i := range vs {
		out[i] = vs[i].Info(bucket, key, i == 0)
	}
	return out, nil
}

// ListKeys lists keys after `after` with the prefix, with their latest
// version.
func (b *Backend) ListKeys(ctx context.Context, bucket, prefix, after string, limit int, includeDeleted bool) ([]storage.ObjectInfo, error) {
	keys, err := b.bucketKeys(bucket)
	if err != nil {
		return nil, err
	}
	start := sort.SearchStrings(keys, max(after, prefix))
	var out []storage.ObjectInfo
	for _, k := range keys[start:] {
		if limit > 0 && len(out) >= limit {
			break
		}
		if k <= after {
			continue
		}
		if !strings.HasPrefix(k, prefix) {
			break
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		vs, err := b.versions(bucket, k)
		if errors.Is(err, storage.ErrObjectNotFound) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", k, err)
		}
		if len(vs) == 0 || (vs[0].Type == TypeDelete && !includeDeleted) {
			continue
		}
		out = append(out, vs[0].Info(bucket, k, true))
	}
	return out, nil
}

// The writes are refused.

func (b *Backend) MakeBucket(context.Context, string) error   { return ErrReadOnly }
func (b *Backend) DeleteBucket(context.Context, string) error { return ErrReadOnly }
func (b *Backend) PutObject(context.Context, string, string, io.Reader, storage.PutOptions) (storage.ObjectInfo, error) {
	return storage.ObjectInfo{}, ErrReadOnly
}
func (b *Backend) PutBucketConfig(context.Context, string, storage.BucketConfig) error {
	return ErrReadOnly
}
func (b *Backend) DeleteObject(context.Context, string, string, storage.DeleteOptions) (storage.DeleteResult, error) {
	return storage.DeleteResult{}, ErrReadOnly
}
func (b *Backend) PutObjectTags(context.Context, string, string, string, map[string]string) error {
	return ErrReadOnly
}
func (b *Backend) PutObjectLock(context.Context, string, string, string, storage.LockUpdate) error {
	return ErrReadOnly
}
func (b *Backend) SetReplicationStatus(context.Context, string, string, string, string) error {
	return ErrReadOnly
}
func (b *Backend) NewMultipartUpload(context.Context, string, string, storage.PutOptions) (storage.UploadInfo, error) {
	return storage.UploadInfo{}, ErrReadOnly
}
func (b *Backend) PutObjectPart(context.Context, string, string, string, int, io.Reader, storage.PartOptions) (storage.PartInfo, error) {
	return storage.PartInfo{}, ErrReadOnly
}
func (b *Backend) GetUpload(context.Context, string, string, string) (storage.UploadInfo, error) {
	return storage.UploadInfo{}, storage.ErrUploadNotFound
}
func (b *Backend) ListParts(context.Context, string, string, string) ([]storage.PartInfo, error) {
	return nil, storage.ErrUploadNotFound
}
func (b *Backend) ListUploads(context.Context, string, string) ([]storage.UploadInfo, error) {
	return nil, nil
}
func (b *Backend) AbortMultipartUpload(context.Context, string, string, string) error {
	return storage.ErrUploadNotFound
}
func (b *Backend) CompleteMultipartUpload(context.Context, string, string, string, []storage.CompletePart, storage.PutOptions) (storage.ObjectInfo, error) {
	return storage.ObjectInfo{}, ErrReadOnly
}
