// SPDX-License-Identifier: MIT OR Apache-2.0

// Package storage defines the object layer: the extension point between the
// S3 API and the storage backends.
//
// SetBackend is implemented by a backend that stores the objects of one
// erasure set (P0: one local drive). ClusterLayer routes requests to sets
// using the topology and implements cross-set behaviour such as listing.
package storage

import (
	"context"
	"errors"
	"io"
	"time"
)

// Limits shared by all backends (AWS S3 compatible).
const (
	MaxObjectSize    = 5 << 40 // 5 TiB
	MaxPutSize       = 5 << 30 // 5 GiB single PUT
	MinPartSize      = 5 << 20 // 5 MiB
	MaxPartNumber    = 10000
	MaxKeyLength     = 1024
	MaxUserMetaBytes = 2 << 10
)

// Backend-independent errors. The HTTP layer maps them to S3 error codes.
var (
	ErrBucketNotFound     = errors.New("bucket not found")
	ErrBucketExists       = errors.New("bucket already exists")
	ErrBucketNotEmpty     = errors.New("bucket not empty")
	ErrObjectNotFound     = errors.New("object not found")
	ErrUploadNotFound     = errors.New("upload not found")
	ErrInvalidPart        = errors.New("invalid part")
	ErrInvalidPartOrder   = errors.New("invalid part order")
	ErrPartTooSmall       = errors.New("part too small")
	ErrPreconditionFailed = errors.New("precondition failed")
	ErrUnsupportedFormat  = errors.New("unsupported on-disk format")
)

// BucketInfo describes a bucket.
type BucketInfo struct {
	Name    string
	Created time.Time
}

// PartInfo describes one part of a multipart object or upload.
type PartInfo struct {
	Number    int               `json:"n"`
	Size      int64             `json:"size"`
	ETag      string            `json:"etag"`
	ModTime   time.Time         `json:"mtime,omitempty"`
	Checksums map[string]string `json:"checksums,omitempty"`
}

// ObjectInfo describes an object.
type ObjectInfo struct {
	Bucket      string
	Key         string
	Size        int64
	ETag        string // hex, without quotes; "<hex>-N" for multipart
	ModTime     time.Time
	ContentType string
	// UserMeta holds x-amz-meta-* headers, keys lowercased without the prefix.
	UserMeta map[string]string
	// SysMeta holds standard headers such as cache-control (lowercase keys).
	SysMeta map[string]string
	// Checksums maps an algorithm name (CRC32, CRC32C, CRC64NVME, SHA1,
	// SHA256) to its base64 value. Composite checksums end with "-N".
	Checksums    map[string]string
	ChecksumType string // FULL_OBJECT or COMPOSITE
	Parts        []PartInfo
	Multipart    bool
	// Tags holds the object tag set (S3 object tagging).
	Tags map[string]string
}

// PutOptions controls PutObject and NewMultipartUpload.
type PutOptions struct {
	ContentType string
	UserMeta    map[string]string
	SysMeta     map[string]string
	// Checksums is called after the body has been fully read and verified.
	// It may be nil.
	Checksums func() map[string]string
	// Conditional write: IfNoneMatch "*" fails if the object exists; IfMatch
	// fails unless the current ETag matches.
	IfMatch     string
	IfNoneMatch string
	// For multipart uploads.
	ChecksumAlgorithm string
	ChecksumType      string
	Tags              map[string]string
}

// CompletePart is one entry of a CompleteMultipartUpload request.
type CompletePart struct {
	Number    int
	ETag      string
	Checksums map[string]string
}

// UploadInfo describes an in-progress multipart upload.
type UploadInfo struct {
	Bucket            string            `json:"bucket"`
	Key               string            `json:"key"`
	UploadID          string            `json:"uploadId"`
	Initiated         time.Time         `json:"initiated"`
	ContentType       string            `json:"contentType,omitempty"`
	UserMeta          map[string]string `json:"userMeta,omitempty"`
	SysMeta           map[string]string `json:"sysMeta,omitempty"`
	ChecksumAlgorithm string            `json:"checksumAlgorithm,omitempty"`
	ChecksumType      string            `json:"checksumType,omitempty"`
	Tags              map[string]string `json:"tags,omitempty"`
}

// Object is an opened object snapshot.
type Object interface {
	Info() ObjectInfo
	// Reader returns a reader for [offset, offset+length).
	Reader(offset, length int64) (io.ReadCloser, error)
	Close() error
}

// ListResult is the result of a listing.
type ListResult struct {
	Objects     []ObjectInfo
	Prefixes    []string
	IsTruncated bool
	// NextMarker is the last key or common prefix returned.
	NextMarker string
}

// SetBackend stores the objects that belong to one erasure set.
type SetBackend interface {
	MakeBucket(ctx context.Context, bucket string) error
	DeleteBucket(ctx context.Context, bucket string) error
	BucketInfo(ctx context.Context, bucket string) (BucketInfo, error)
	ListBuckets(ctx context.Context) ([]BucketInfo, error)
	BucketEmpty(ctx context.Context, bucket string) (bool, error)

	PutObject(ctx context.Context, bucket, key string, r io.Reader, opts PutOptions) (ObjectInfo, error)
	OpenObject(ctx context.Context, bucket, key string) (Object, error)
	StatObject(ctx context.Context, bucket, key string) (ObjectInfo, error)
	DeleteObject(ctx context.Context, bucket, key string) error
	// PutObjectTags replaces the tag set of an existing object (nil removes it).
	PutObjectTags(ctx context.Context, bucket, key string, tags map[string]string) error
	// ListKeys returns up to limit objects with the given prefix whose key is
	// strictly greater than after, in ascending byte order. Only Key, Size,
	// ETag and ModTime need to be filled.
	ListKeys(ctx context.Context, bucket, prefix, after string, limit int) ([]ObjectInfo, error)

	NewMultipartUpload(ctx context.Context, bucket, key string, opts PutOptions) (UploadInfo, error)
	PutObjectPart(ctx context.Context, bucket, key, uploadID string, part int, r io.Reader, checksums func() map[string]string) (PartInfo, error)
	GetUpload(ctx context.Context, bucket, key, uploadID string) (UploadInfo, error)
	ListParts(ctx context.Context, bucket, key, uploadID string) ([]PartInfo, error)
	ListUploads(ctx context.Context, bucket, prefix string) ([]UploadInfo, error)
	AbortMultipartUpload(ctx context.Context, bucket, key, uploadID string) error
	CompleteMultipartUpload(ctx context.Context, bucket, key, uploadID string, parts []CompletePart, opts PutOptions) (ObjectInfo, error)
}
