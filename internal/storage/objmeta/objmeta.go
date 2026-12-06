// SPDX-License-Identifier: MIT OR Apache-2.0

// Package objmeta holds the per-key metadata model (meta.json v2, v3 and v4) and the
// S3 versioning rules shared by the storage backends: which versions a PUT or
// DELETE creates and removes, conditional writes, and the in-memory listing
// index.
package objmeta

import (
	"bytes"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/paps-jp/pinion/internal/storage"
	"github.com/paps-jp/pinion/internal/topology"
)

// MetaVersion is the newest meta.json version this build reads. A build
// writes the oldest version that describes the metadata, so that it stays
// readable by older builds: version 4 when a version's shard files use a
// block hash other than SHA-256 (EC.Hash), 3 when a version holds inline
// data (Version.Inline), and 2 otherwise.
const MetaVersion = 4

const (
	// MetaVersionPlain is the version written for metadata without inline
	// data or a newer block hash; every build since v2 reads it.
	MetaVersionPlain = 2
	// MetaVersionInline is the version written for metadata with inline
	// data.
	MetaVersionInline = 3
	// MetaVersionHash is the version written for metadata whose shard
	// files use a block hash other than SHA-256.
	MetaVersionHash = 4

	metaVersionPlain  = MetaVersionPlain
	metaVersionInline = MetaVersionInline
)

// Inline data: a small object is stored inside meta.json instead of in a
// data file, which saves a file, a directory entry and an fsync per drive
// on writes and a file open on reads.
const (
	// InlineSetMax bounds the bytes an inline object stores across all the
	// drives of a set (an erasure set keeps a full copy on every drive).
	InlineSetMax = 128 << 10
	// InlineCap bounds an inline object's size on any set.
	InlineCap = 32 << 10
	// InlineFloor is the smallest default limit, for very wide sets.
	InlineFloor = 4 << 10
	// InlineKeyMax bounds the inline data of all versions of a key: a new
	// version that would exceed it is stored in a data file.
	InlineKeyMax = 1 << 20
)

// DefaultInlineMax is the default inline limit for a set of the given
// number of drives: InlineSetMax/drives, between InlineFloor and InlineCap.
func DefaultInlineMax(drives int) int64 {
	if drives < 1 {
		drives = 1
	}
	n := int64(InlineSetMax / drives)
	return min(max(n, InlineFloor), InlineCap)
}

// InlineLimit resolves a configured limit: 0 is the default for the set,
// a negative value turns inline data off.
func InlineLimit(configured int64, drives int) int64 {
	switch {
	case configured < 0:
		return 0
	case configured == 0:
		return DefaultInlineMax(drives)
	}
	return configured
}

// ReadInline reads r up to limit bytes. When the whole body fits it returns
// the body and inline == true. Otherwise it returns a reader that yields the
// bytes read so far followed by the rest of r.
func ReadInline(r io.Reader, limit int64) (data []byte, rest io.Reader, inline bool, err error) {
	if limit <= 0 {
		return nil, r, false, nil
	}
	bp := getInlineBuf(int(limit) + 1)
	n, err := io.ReadFull(r, *bp)
	switch {
	case err == io.EOF || err == io.ErrUnexpectedEOF:
		data = bytes.Clone((*bp)[:n])
		inlineBufs.Put(bp)
		return data, nil, true, nil
	case err != nil:
		inlineBufs.Put(bp)
		return nil, nil, false, err
	}
	return nil, &prefixReader{bp: bp, buf: (*bp)[:n], rest: r}, false, nil
}

// inlineBufs holds the read buffers of ReadInline, so that a PUT does not
// allocate one for every object.
var inlineBufs sync.Pool

func getInlineBuf(n int) *[]byte {
	if bp, ok := inlineBufs.Get().(*[]byte); ok && cap(*bp) >= n {
		*bp = (*bp)[:n]
		return bp
	}
	b := make([]byte, n)
	return &b
}

// prefixReader yields buf, then rest. It returns its buffer to the pool once
// buf is consumed.
type prefixReader struct {
	bp   *[]byte
	buf  []byte
	rest io.Reader
}

func (p *prefixReader) Read(b []byte) (int, error) {
	if p.bp != nil {
		n := copy(b, p.buf)
		p.buf = p.buf[n:]
		if len(p.buf) == 0 {
			inlineBufs.Put(p.bp)
			p.bp, p.buf = nil, nil
		}
		return n, nil
	}
	return p.rest.Read(b)
}

// PartRef is one data file of a version. File is empty for inline data.
type PartRef struct {
	N    int   `json:"n"`
	Size int64 `json:"size"` // stored size of File
	// PlainSize is the plaintext size of an encrypted part (0 = Size).
	PlainSize int64             `json:"plain,omitempty"`
	ETag      string            `json:"etag"`
	File      string            `json:"file"`
	Checksums map[string]string `json:"checksums,omitempty"`
}

// EC describes the erasure coding of a version's data files (erasure sets
// only). Dist[p] is the shard index stored on the drive at position p. Hash
// names the per-block hash of the shard files: "crc32c", or empty for
// SHA-256 (files written before CRC-32C; meta.json v4 when set).
type EC struct {
	K         int    `json:"k"`
	M         int    `json:"m"`
	BlockSize int64  `json:"bs"`
	Dist      []int  `json:"dist"`
	Hash      string `json:"hash,omitempty"`
}

// Version is one version of a key.
type Version struct {
	VersionID    string            `json:"vid"`
	DeleteMarker bool              `json:"deleteMarker,omitempty"`
	Size         int64             `json:"size"`
	ETag         string            `json:"etag,omitempty"`
	ModTime      time.Time         `json:"mtime"`
	ContentType  string            `json:"contentType,omitempty"`
	UserMeta     map[string]string `json:"userMeta,omitempty"`
	SysMeta      map[string]string `json:"sysMeta,omitempty"`
	Checksums    map[string]string `json:"checksums,omitempty"`
	ChecksumType string            `json:"checksumType,omitempty"`
	Multipart    bool              `json:"multipart,omitempty"`
	Tags         map[string]string `json:"tags,omitempty"`
	Parts        []PartRef         `json:"parts,omitempty"`
	EC           *EC               `json:"ec,omitempty"`
	// Object Lock.
	Retention *storage.Retention `json:"retention,omitempty"`
	LegalHold bool               `json:"legalHold,omitempty"`
	// Server-side encryption: Size is the plaintext size, StoredSize the
	// sum of the stored part sizes.
	Encryption *storage.Encryption `json:"enc,omitempty"`
	StoredSize int64               `json:"stored,omitempty"`
	// Replication status (PENDING, COMPLETED, FAILED, REPLICA).
	Replication string `json:"repl,omitempty"`
	// Inline holds the stored bytes of a small single-part version kept in
	// meta.json (meta.json v3); its one part has no file. InlineCRC is the
	// CRC-32C of Inline in hex.
	Inline    []byte `json:"inline,omitempty"`
	InlineCRC string `json:"inlineCrc,omitempty"`
}

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

// IsInline reports whether the version's data is stored in meta.json.
func (v *Version) IsInline() bool { return v.InlineCRC != "" }

// SetInline stores data as the version's inline data. The version must have
// exactly one part; its file name is cleared.
func (v *Version) SetInline(data []byte) {
	v.Inline = data
	v.InlineCRC = fmt.Sprintf("%08x", crc32.Checksum(data, castagnoli))
	for i := range v.Parts {
		v.Parts[i].File = ""
	}
}

// InlineData returns the inline data after checking its CRC.
func (v *Version) InlineData() ([]byte, error) {
	if fmt.Sprintf("%08x", crc32.Checksum(v.Inline, castagnoli)) != v.InlineCRC {
		return nil, fmt.Errorf("version %s: inline data does not match its checksum", v.VersionID)
	}
	return v.Inline, nil
}

// InlineBytes returns the inline data held by all versions of m.
func InlineBytes(m *Meta) int64 {
	var n int64
	for i := range m.Versions {
		n += int64(len(m.Versions[i].Inline))
	}
	return n
}

// Meta is the content of meta.json (v2; v3 with inline data; v4 with a newer block hash).
type Meta struct {
	V        int       `json:"v"`
	Key      string    `json:"key"`
	Versions []Version `json:"versions"` // newest first
	// LowerHidden is set when this key replaces a key of a MinIO deployment
	// served underneath (MinIO takeover, internal/storage/overlay): the
	// lower key is not visible any more, even when Versions is empty (a
	// whiteout: the key was deleted).
	LowerHidden bool `json:"lowerHidden,omitempty"`
}

// metaV1 is the P0 format (one unversioned object).
type metaV1 struct {
	V            int               `json:"v"`
	Key          string            `json:"key"`
	Size         int64             `json:"size"`
	ETag         string            `json:"etag"`
	ModTime      time.Time         `json:"mtime"`
	ContentType  string            `json:"contentType,omitempty"`
	UserMeta     map[string]string `json:"userMeta,omitempty"`
	SysMeta      map[string]string `json:"sysMeta,omitempty"`
	Checksums    map[string]string `json:"checksums,omitempty"`
	ChecksumType string            `json:"checksumType,omitempty"`
	Multipart    bool              `json:"multipart,omitempty"`
	Tags         map[string]string `json:"tags,omitempty"`
	Parts        []PartRef         `json:"parts"`
}

// Parse decodes meta.json (v1 to v4). where names the file in errors.
func Parse(raw []byte, where string) (*Meta, error) {
	var probe struct {
		V int `json:"v"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		return nil, fmt.Errorf("corrupt object metadata in %s: %w", where, err)
	}
	switch {
	case probe.V > MetaVersion:
		return nil, fmt.Errorf("%w: object metadata version %d", storage.ErrUnsupportedFormat, probe.V)
	case probe.V <= 1:
		var o metaV1
		if err := json.Unmarshal(raw, &o); err != nil {
			return nil, fmt.Errorf("corrupt object metadata in %s: %w", where, err)
		}
		return &Meta{V: MetaVersion, Key: o.Key, Versions: []Version{{
			VersionID: storage.NullVersionID, Size: o.Size, ETag: o.ETag, ModTime: o.ModTime,
			ContentType: o.ContentType, UserMeta: o.UserMeta, SysMeta: o.SysMeta, Checksums: o.Checksums,
			ChecksumType: o.ChecksumType, Multipart: o.Multipart, Tags: o.Tags, Parts: o.Parts,
		}}}, nil
	}
	var m Meta
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("corrupt object metadata in %s: %w", where, err)
	}
	return &m, nil
}

// Marshal encodes m as meta.json, in the oldest version that describes it
// (see MetaVersion). The encoding is deterministic, so identical metadata
// on several drives has identical bytes.
func Marshal(m *Meta) ([]byte, error) {
	m.V = metaVersionPlain
	for i := range m.Versions {
		v := &m.Versions[i]
		if v.EC != nil && v.EC.Hash != "" {
			m.V = MetaVersionHash
			break
		}
		if v.IsInline() {
			m.V = metaVersionInline
		}
	}
	return json.Marshal(m)
}

// Info converts a version to storage.ObjectInfo.
func (v *Version) Info(bucket, key string, latest bool) storage.ObjectInfo {
	oi := storage.ObjectInfo{
		Bucket: bucket, Key: key, Size: v.Size, ETag: v.ETag, ModTime: v.ModTime,
		ContentType: v.ContentType, UserMeta: v.UserMeta, SysMeta: v.SysMeta,
		Checksums: v.Checksums, ChecksumType: v.ChecksumType, Multipart: v.Multipart, Tags: v.Tags,
		VersionID: v.VersionID, DeleteMarker: v.DeleteMarker, IsLatest: latest,
		Retention: v.Retention, LegalHold: v.LegalHold, Encryption: v.Encryption, StoredSize: v.StoredSize,
		ReplicationStatus: v.Replication,
	}
	if v.Multipart || v.Encryption != nil {
		for _, p := range v.Parts {
			pi := storage.PartInfo{Number: p.N, Size: p.Size, ETag: p.ETag, Checksums: p.Checksums}
			if p.PlainSize > 0 || v.Encryption != nil {
				pi.Size, pi.StoredSize = p.PlainSize, p.Size
			}
			oi.Parts = append(oi.Parts, pi)
		}
	}
	return oi
}

// FindVersion returns the requested version (latest when vid is empty) and
// whether it is the latest.
func FindVersion(m *Meta, vid string) (*Version, bool, error) {
	if len(m.Versions) == 0 {
		return nil, false, storage.ErrObjectNotFound
	}
	if vid == "" {
		return &m.Versions[0], true, nil
	}
	for i := range m.Versions {
		if m.Versions[i].VersionID == vid {
			return &m.Versions[i], i == 0, nil
		}
	}
	return nil, false, storage.ErrVersionNotFound
}

// Without returns versions minus the one with vid, and the removed ones.
func Without(vs []Version, vid string) (keep, removed []Version) {
	for _, v := range vs {
		if v.VersionID == vid {
			removed = append(removed, v)
		} else {
			keep = append(keep, v)
		}
	}
	return keep, removed
}

// TrimETag removes quotes and a weak prefix from an ETag.
func TrimETag(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "W/")
	return strings.Trim(s, `"`)
}

// CheckPrecondition applies If-Match / If-None-Match of a write against the
// current latest version (nil when the key does not exist).
func CheckPrecondition(opts storage.PutOptions, cur *Version) error {
	exists := cur != nil && !cur.DeleteMarker
	if opts.IfNoneMatch != "" {
		if exists && (opts.IfNoneMatch == "*" || TrimETag(opts.IfNoneMatch) == cur.ETag) {
			return storage.ErrPreconditionFailed
		}
	}
	if opts.IfMatch != "" {
		if !exists {
			return storage.ErrObjectNotFound
		}
		if opts.IfMatch != "*" && TrimETag(opts.IfMatch) != cur.ETag {
			return storage.ErrPreconditionFailed
		}
	}
	return nil
}

// NewVersionID returns a new random version ID.
func NewVersionID() string { return topology.NewID() }

// ApplyPut installs v as the newest version of m according to the bucket's
// versioning state, after checking the write preconditions. It sets
// v.VersionID and returns the versions that were replaced (their data must
// be removed once the new metadata is durable).
func ApplyPut(m *Meta, v Version, versioning string, opts storage.PutOptions) (Version, []Version, error) {
	var cur *Version
	if len(m.Versions) > 0 {
		cur = &m.Versions[0]
	}
	if err := CheckPrecondition(opts, cur); err != nil {
		return Version{}, nil, err
	}
	var removed []Version
	switch versioning {
	case storage.VersioningEnabled:
		v.VersionID = NewVersionID()
	case storage.VersioningSuspended:
		v.VersionID = storage.NullVersionID
		m.Versions, removed = Without(m.Versions, storage.NullVersionID)
	default: // never versioned: only the null version exists
		v.VersionID = storage.NullVersionID
		removed, m.Versions = m.Versions, nil
	}
	for _, r := range removed {
		if err := storage.CheckDeletable(r.Retention, r.LegalHold, false, v.ModTime); err != nil {
			return Version{}, nil, err
		}
	}
	m.Versions = append([]Version{v}, m.Versions...)
	return v, removed, nil
}

// LockOptions copies the Object Lock settings of a write to a new version.
func LockOptions(v *Version, opts storage.PutOptions) {
	v.Retention, v.LegalHold = opts.Retention, opts.LegalHold
	v.Replication = opts.ReplicationStatus
}

// EncryptionOptions records the encryption of a single-part write once its
// body was read: Size becomes the plaintext size, the stored size is kept.
func EncryptionOptions(v *Version, opts storage.PutOptions) {
	e := opts.Encryption
	if e == nil {
		return
	}
	c := *e
	c.PlainSize, c.PlainETag = 0, ""
	v.Encryption = &c
	v.StoredSize = v.Size
	v.Size = e.PlainSize
	if e.PlainETag != "" {
		v.ETag = e.PlainETag
	}
	for i := range v.Parts {
		v.Parts[i].PlainSize = e.PlainSize
	}
}

// PartResult builds the PartInfo of an uploaded part (plaintext sizes for
// encrypted parts).
func PartResult(pi storage.PartInfo, opts storage.PartOptions) storage.PartInfo {
	if opts.Checksums != nil {
		pi.Checksums = opts.Checksums()
	}
	if opts.PlainSize != nil {
		pi.StoredSize, pi.Size = pi.Size, opts.PlainSize()
	}
	if opts.ETag != nil {
		if e := opts.ETag(); e != "" {
			pi.ETag = e
		}
	}
	return pi
}

// PartRefOf returns the reference of an uploaded part in a version.
func PartRefOf(p storage.PartInfo, file string) PartRef {
	r := PartRef{N: p.Number, Size: p.Size, ETag: p.ETag, File: file, Checksums: p.Checksums}
	if p.StoredSize > 0 {
		r.Size, r.PlainSize = p.StoredSize, p.Size
	}
	return r
}

// ApplyDelete applies S3 delete semantics to m:
//   - with a version ID: that version is removed permanently;
//   - unversioned bucket: the object is removed;
//   - versioning enabled: a delete marker is added;
//   - versioning suspended: the null version is replaced by a null delete marker.
//
// It returns the result and the removed versions.
func ApplyDelete(m *Meta, versioning string, opts storage.DeleteOptions, now time.Time) (storage.DeleteResult, []Version, error) {
	if opts.VersionID != "" {
		v, _, err := FindVersion(m, opts.VersionID)
		if err != nil {
			return storage.DeleteResult{}, nil, err
		}
		if err := storage.CheckDeletable(v.Retention, v.LegalHold, opts.BypassGovernance, now); err != nil {
			return storage.DeleteResult{}, nil, err
		}
		res := storage.DeleteResult{VersionID: v.VersionID, DeleteMarker: v.DeleteMarker}
		var removed []Version
		m.Versions, removed = Without(m.Versions, opts.VersionID)
		return res, removed, nil
	}
	switch versioning {
	case storage.VersioningEnabled, storage.VersioningSuspended:
		dm := Version{DeleteMarker: true, ModTime: now, VersionID: NewVersionID()}
		var removed []Version
		if versioning == storage.VersioningSuspended {
			dm.VersionID = storage.NullVersionID
			m.Versions, removed = Without(m.Versions, storage.NullVersionID)
			for _, r := range removed {
				if err := storage.CheckDeletable(r.Retention, r.LegalHold, opts.BypassGovernance, now); err != nil {
					return storage.DeleteResult{}, nil, err
				}
			}
		}
		m.Versions = append([]Version{dm}, m.Versions...)
		return storage.DeleteResult{VersionID: dm.VersionID, DeleteMarker: true}, removed, nil
	}
	if len(m.Versions) == 0 {
		return storage.DeleteResult{}, nil, storage.ErrObjectNotFound
	}
	for _, r := range m.Versions {
		if err := storage.CheckDeletable(r.Retention, r.LegalHold, opts.BypassGovernance, now); err != nil {
			return storage.DeleteResult{}, nil, err
		}
	}
	removed := m.Versions
	m.Versions = nil
	return storage.DeleteResult{}, removed, nil
}

// UnreferencedFiles returns the data files of removed versions that no kept
// version references.
func UnreferencedFiles(removed, kept []Version) []string {
	keep := map[string]bool{}
	for _, v := range kept {
		for _, p := range v.Parts {
			keep[p.File] = true
		}
	}
	var out []string
	for _, v := range removed {
		for _, p := range v.Parts {
			if p.File != "" && !keep[p.File] {
				out = append(out, p.File)
			}
		}
	}
	return out
}
