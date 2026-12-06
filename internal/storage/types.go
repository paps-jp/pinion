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
	"encoding/json"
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
	ErrVersionNotFound    = errors.New("version not found")
	// ErrChecksumMismatch reports that the object checksum declared with
	// CompleteMultipartUpload differs from the computed one. Nothing was
	// committed and the upload is kept.
	ErrChecksumMismatch = errors.New("object checksum mismatch")
	// ErrReadQuorum and ErrWriteQuorum report that too few drives of an
	// erasure set are online to read or write consistently.
	ErrReadQuorum  = errors.New("read quorum not reached: too few drives online")
	ErrWriteQuorum = errors.New("write quorum not reached: too few drives online")
)

// Bucket versioning states (S3 semantics). The empty string means the bucket
// has never been versioned.
const (
	VersioningEnabled   = "Enabled"
	VersioningSuspended = "Suspended"
	// NullVersionID is the version ID of objects written while versioning
	// is off or suspended.
	NullVersionID = "null"
)

// DeleteMarkerError is returned when the requested (or latest) version of a
// key is a delete marker. errors.Is(err, ErrObjectNotFound) is true.
type DeleteMarkerError struct{ VersionID string }

func (e *DeleteMarkerError) Error() string { return "the latest version is a delete marker" }

// Is makes DeleteMarkerError match ErrObjectNotFound.
func (e *DeleteMarkerError) Is(target error) bool { return target == ErrObjectNotFound }

// BucketConfig holds per-bucket settings. Documents are stored opaque (as
// sent by the client) and interpreted by the layers that own them.
type BucketConfig struct {
	Versioning   string            `json:"versioning,omitempty"`
	Policy       []byte            `json:"policy,omitempty"`       // JSON bucket policy
	Lifecycle    []byte            `json:"lifecycle,omitempty"`    // LifecycleConfiguration XML
	CORS         []byte            `json:"cors,omitempty"`         // CORSConfiguration XML
	Notification []byte            `json:"notification,omitempty"` // NotificationConfiguration XML
	Tags         map[string]string `json:"tags,omitempty"`
	ObjectLock   []byte            `json:"objectLock,omitempty"`  // ObjectLockConfiguration XML
	Encryption   []byte            `json:"encryption,omitempty"`  // ServerSideEncryptionConfiguration XML
	Replication  []byte            `json:"replication,omitempty"` // ReplicationConfiguration XML
	Quota        *BucketQuota      `json:"quota,omitempty"`
	// TextIndex is set when the contents of the bucket's objects are
	// indexed for text search (pinion search-text enable).
	TextIndex *BucketTextIndex `json:"textIndex,omitempty"`
}

// BucketTextIndex records that text search is enabled for a bucket. The
// index itself is derived data kept by the search/v1 plugin.
type BucketTextIndex struct {
	Since time.Time `json:"since"`
	// Bundles describe the objects that hold many documents (JSON Lines),
	// each document searched on its own.
	Bundles []TextBundle `json:"bundles,omitempty"`
}

// TextMembers names the JSON members of a field of a bundle: one name
// (written as a string) or several (a list).
type TextMembers []string

// UnmarshalJSON reads "name" or ["name", ...].
func (m *TextMembers) UnmarshalJSON(b []byte) error {
	var one string
	if err := json.Unmarshal(b, &one); err == nil {
		*m = TextMembers{one}
		return nil
	}
	var list []string
	if err := json.Unmarshal(b, &list); err != nil {
		return errors.New(`a field names a member ("text") or a list of members (["h1", "ld"])`)
	}
	*m = list
	return nil
}

// MarshalJSON writes one name as a string, several as a list.
func (m TextMembers) MarshalJSON() ([]byte, error) {
	if len(m) == 1 {
		return json.Marshal(m[0])
	}
	return json.Marshal([]string(m))
}

// TextBundle describes bundle objects: JSON Lines, one document a line.
// The names are JSON members of a line (a.b for nested objects).
type TextBundle struct {
	// Match selects the bundle objects by key (* any run, ? one character).
	Match string `json:"match"`
	// Key is the document's key: of documents with the same key only the
	// newest is returned. Group (a site, say) and Time (RFC 3339 or Unix
	// seconds or milliseconds) are optional.
	Key   string `json:"key"`
	Group string `json:"group,omitempty"`
	Time  string `json:"time,omitempty"`
	// Fields maps a field (title, heading, description, alt, body) to the
	// members holding its text, in order ("text", or ["h1", "ld"]).
	Fields map[string]TextMembers `json:"fields"`
	// Attrs are members returned with a document, not indexed.
	Attrs []string `json:"attrs,omitempty"`
}

// BucketQuota limits the size of a bucket: a write that would take the
// size of the current versions above Size is refused (a hard quota).
type BucketQuota struct {
	Size int64 `json:"size"` // bytes
}

// Encryption describes how a version is encrypted at rest (server-side
// encryption, internal/sse). The data key is stored sealed only.
type Encryption struct {
	Algorithm string `json:"alg"`             // AES256 (SSE-S3), aws:kms (SSE-KMS) or SSE-C
	KeyID     string `json:"keyId,omitempty"` // KMS key (SSE-S3, SSE-KMS)
	Context   string `json:"ctx,omitempty"`   // SSE-KMS encryption context (JSON)
	SealedKey []byte `json:"sealed"`
	// CustomerKeyMD5 is the MD5 of the SSE-C customer key (base64).
	CustomerKeyMD5 string `json:"ckeyMd5,omitempty"`
	// KMSPlugin and External are set when an external KMS (a kms/v1
	// plugin) issued the key-encryption key: External is its sealed form,
	// opened by the plugin on every read.
	KMSPlugin string `json:"kmsPlugin,omitempty"`
	External  []byte `json:"ext,omitempty"`

	// Set by the encrypting reader once the body was read (not stored).
	PlainSize int64  `json:"-"`
	PlainETag string `json:"-"`
}

// DeleteOptions controls DeleteObject.
type DeleteOptions struct {
	// VersionID deletes a specific version permanently. Empty applies the
	// bucket's versioning semantics (delete marker when versioned).
	VersionID string
	// BypassGovernance allows deleting a version under GOVERNANCE retention.
	BypassGovernance bool
}

// DeleteResult reports what DeleteObject did.
type DeleteResult struct {
	VersionID    string // version created (delete marker) or removed
	DeleteMarker bool   // a delete marker was created or removed
}

// BucketInfo describes a bucket.
type BucketInfo struct {
	Name    string
	Created time.Time
}

// PartInfo describes one part of a multipart object or upload.
type PartInfo struct {
	Number int   `json:"n"`
	Size   int64 `json:"size"`
	// StoredSize is the size at rest when it differs from Size (encrypted
	// parts); 0 means equal.
	StoredSize int64             `json:"stored,omitempty"`
	ETag       string            `json:"etag"`
	ModTime    time.Time         `json:"mtime,omitempty"`
	Checksums  map[string]string `json:"checksums,omitempty"`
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
	// Versioning.
	VersionID    string
	DeleteMarker bool
	IsLatest     bool
	// Object Lock.
	Retention *Retention
	LegalHold bool
	// Server-side encryption: Size is the plaintext size, StoredSize the
	// encrypted size that Object.Reader addresses.
	Encryption *Encryption
	StoredSize int64
	// ReplicationStatus is PENDING, COMPLETED, FAILED or REPLICA ("" when the
	// version is not replicated).
	ReplicationStatus string
}

// Stored returns the number of bytes at rest (what Object.Reader reads).
func (o ObjectInfo) Stored() int64 {
	if o.StoredSize > 0 {
		return o.StoredSize
	}
	return o.Size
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
	// WantChecksums is for CompleteMultipartUpload: the checksum of the
	// whole object that the client declared (algorithm -> base64; a
	// composite checksum with or without its "-N" suffix). The backend
	// compares it with the checksum it computes for the upload's algorithm
	// and returns ErrChecksumMismatch before anything is committed.
	WantChecksums map[string]string
	// Object Lock settings of the new version.
	Retention *Retention
	LegalHold bool
	// Encryption is set when the body is encrypted (its PlainSize and
	// PlainETag are filled in when the body reaches EOF).
	Encryption *Encryption
	// ReplicationStatus of the new version (PENDING or REPLICA).
	ReplicationStatus string
}

// PartOptions controls PutObjectPart.
type PartOptions struct {
	// Checksums is called after the body has been fully read (may be nil).
	Checksums func() map[string]string
	// For encrypted parts: the plaintext size and ETag, called after EOF.
	PlainSize func() int64
	ETag      func() string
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
	Retention         *Retention        `json:"retention,omitempty"`
	LegalHold         bool              `json:"legalHold,omitempty"`
	Encryption        *Encryption       `json:"encryption,omitempty"`
}

// Object is an opened object snapshot.
type Object interface {
	Info() ObjectInfo
	// Reader returns a reader for [offset, offset+length) of the stored
	// bytes (Info().Stored() of them; encrypted objects are decrypted above
	// the storage layer).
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
	GetBucketConfig(ctx context.Context, bucket string) (BucketConfig, error)
	PutBucketConfig(ctx context.Context, bucket string, cfg BucketConfig) error

	// OpenObject and StatObject return the latest version when versionID is
	// empty. A delete marker yields *DeleteMarkerError.
	OpenObject(ctx context.Context, bucket, key, versionID string) (Object, error)
	StatObject(ctx context.Context, bucket, key, versionID string) (ObjectInfo, error)
	DeleteObject(ctx context.Context, bucket, key string, opts DeleteOptions) (DeleteResult, error)
	// PutObjectTags replaces the tag set of a version (nil removes it).
	PutObjectTags(ctx context.Context, bucket, key, versionID string, tags map[string]string) error
	// PutObjectLock changes the retention or legal hold of a version.
	PutObjectLock(ctx context.Context, bucket, key, versionID string, u LockUpdate) error
	// SetReplicationStatus records the replication status of a version.
	SetReplicationStatus(ctx context.Context, bucket, key, versionID, status string) error
	// ListKeys returns up to limit keys with the given prefix that are
	// strictly greater than after, in ascending byte order, with a summary of
	// the latest version. Keys whose latest version is a delete marker are
	// only returned when includeDeleted is set (with DeleteMarker=true).
	ListKeys(ctx context.Context, bucket, prefix, after string, limit int, includeDeleted bool) ([]ObjectInfo, error)
	// ListVersions returns every version of key, newest first.
	ListVersions(ctx context.Context, bucket, key string) ([]ObjectInfo, error)

	NewMultipartUpload(ctx context.Context, bucket, key string, opts PutOptions) (UploadInfo, error)
	PutObjectPart(ctx context.Context, bucket, key, uploadID string, part int, r io.Reader, opts PartOptions) (PartInfo, error)
	GetUpload(ctx context.Context, bucket, key, uploadID string) (UploadInfo, error)
	ListParts(ctx context.Context, bucket, key, uploadID string) ([]PartInfo, error)
	ListUploads(ctx context.Context, bucket, prefix string) ([]UploadInfo, error)
	AbortMultipartUpload(ctx context.Context, bucket, key, uploadID string) error
	CompleteMultipartUpload(ctx context.Context, bucket, key, uploadID string, parts []CompletePart, opts PutOptions) (ObjectInfo, error)
}

// HealOptions selects what Heal checks.
type HealOptions struct {
	Bucket string
	Prefix string
	// Deep reads and verifies every stored block (bitrot scrub) instead of
	// checking file presence and sizes.
	Deep bool
	// DryRun reports damage without repairing it.
	DryRun bool
}

// Heal states.
const (
	HealOK      = "ok"      // nothing to do
	HealHealed  = "healed"  // repaired
	HealDamaged = "damaged" // damage found, not repaired (dry run, or no redundancy)
	HealFailed  = "failed"  // could not be repaired (not enough healthy drives)
	HealRemoved = "removed" // leftover of an interrupted write was removed
)

// HealItem reports the state of one key (or bucket when Key is empty).
type HealItem struct {
	Bucket string   `json:"bucket"`
	Key    string   `json:"key,omitempty"`
	State  string   `json:"state"`
	Drives []string `json:"drives,omitempty"` // drives that were (or need to be) repaired
	Detail string   `json:"detail,omitempty"`
}

// Healer is implemented by backends that can verify and repair stored data.
// fn is called for every checked item.
type Healer interface {
	Heal(ctx context.Context, opts HealOptions, fn func(HealItem)) error
}
