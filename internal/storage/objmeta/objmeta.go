// SPDX-License-Identifier: MIT OR Apache-2.0

// Package objmeta holds the per-key metadata model (meta.json v2) and the
// S3 versioning rules shared by the storage backends: which versions a PUT or
// DELETE creates and removes, conditional writes, and the in-memory listing
// index.
package objmeta

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/paps-jp/pinion/internal/storage"
	"github.com/paps-jp/pinion/internal/topology"
)

// MetaVersion is the meta.json version written by this build.
const MetaVersion = 2

// PartRef is one data file of a version.
type PartRef struct {
	N         int               `json:"n"`
	Size      int64             `json:"size"`
	ETag      string            `json:"etag"`
	File      string            `json:"file"`
	Checksums map[string]string `json:"checksums,omitempty"`
}

// EC describes the erasure coding of a version's data files (erasure sets
// only). Dist[p] is the shard index stored on the drive at position p.
type EC struct {
	K         int   `json:"k"`
	M         int   `json:"m"`
	BlockSize int64 `json:"bs"`
	Dist      []int `json:"dist"`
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
}

// Meta is the content of meta.json (v2).
type Meta struct {
	V        int       `json:"v"`
	Key      string    `json:"key"`
	Versions []Version `json:"versions"` // newest first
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

// Parse decodes meta.json (v1 or v2). where names the file in errors.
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

// Marshal encodes m as meta.json v2. The encoding is deterministic, so
// identical metadata on several drives has identical bytes.
func Marshal(m *Meta) ([]byte, error) {
	m.V = MetaVersion
	return json.Marshal(m)
}

// Info converts a version to storage.ObjectInfo.
func (v *Version) Info(bucket, key string, latest bool) storage.ObjectInfo {
	oi := storage.ObjectInfo{
		Bucket: bucket, Key: key, Size: v.Size, ETag: v.ETag, ModTime: v.ModTime,
		ContentType: v.ContentType, UserMeta: v.UserMeta, SysMeta: v.SysMeta,
		Checksums: v.Checksums, ChecksumType: v.ChecksumType, Multipart: v.Multipart, Tags: v.Tags,
		VersionID: v.VersionID, DeleteMarker: v.DeleteMarker, IsLatest: latest,
		Retention: v.Retention, LegalHold: v.LegalHold,
	}
	if v.Multipart {
		for _, p := range v.Parts {
			oi.Parts = append(oi.Parts, storage.PartInfo{Number: p.N, Size: p.Size, ETag: p.ETag, Checksums: p.Checksums})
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
			if !keep[p.File] {
				out = append(out, p.File)
			}
		}
	}
	return out
}
