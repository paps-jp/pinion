// SPDX-License-Identifier: MIT OR Apache-2.0

// Package disk implements a storage.SetBackend on one local drive.
//
// On-disk layout (format version 2):
//
//	<root>/.pinion.sys/format.json           drive identity and format version
//	<root>/.pinion.sys/tmp/                  in-flight uploads (cleared at startup)
//	<root>/.pinion.sys/multipart/<id>/       multipart uploads
//	<root>/buckets/bkt-<name>/bucket.json    bucket metadata and configuration
//	<root>/buckets/bkt-<name>/objects/<h2>/<sha256(key)>/meta.json   all versions of a key
//	<root>/buckets/bkt-<name>/objects/<h2>/<sha256(key)>/d-<id>      data files
//
// Object keys are never used as file names: keys are hashed, which avoids
// problems with case-insensitive file systems, reserved names on Windows,
// path separators and keys like "a" and "a/b" that coexist in S3.
//
// meta.json v2 holds every version of a key, newest first. v1 files (one
// unversioned object) are read as a single "null" version and rewritten as
// v2 on the next change.
package disk

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/paps-jp/pinion/internal/storage"
	"github.com/paps-jp/pinion/internal/topology"
)

const (
	sysDirName     = ".pinion.sys"
	bucketsDirName = "buckets"
	bucketPrefix   = "bkt-"
	metaFile       = "meta.json"
	metaVersion    = 2
	bucketVersion  = 2
)

// Options configures a disk set.
type Options struct {
	// Fsync makes every committed write durable before it is acknowledged.
	Fsync bool
	// Now overrides the clock (tests).
	Now func() time.Time
}

// Set is a single-drive storage.SetBackend.
type Set struct {
	root   string
	opts   Options
	format Format

	mu      sync.RWMutex
	buckets map[string]*bucket

	locks [256]sync.Mutex

	upMu    sync.Mutex
	uploads map[string]*storage.UploadInfo
}

type bucket struct {
	info storage.BucketInfo
	idx  *index

	cfgMu sync.RWMutex
	cfg   storage.BucketConfig
}

func (b *bucket) versioning() string {
	b.cfgMu.RLock()
	defer b.cfgMu.RUnlock()
	return b.cfg.Versioning
}

type partRef struct {
	N         int               `json:"n"`
	Size      int64             `json:"size"`
	ETag      string            `json:"etag"`
	File      string            `json:"file"`
	Checksums map[string]string `json:"checksums,omitempty"`
}

// version is one version of a key.
type version struct {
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
	Parts        []partRef         `json:"parts,omitempty"`
}

// objMeta is the content of meta.json (v2).
type objMeta struct {
	V        int       `json:"v"`
	Key      string    `json:"key"`
	Versions []version `json:"versions"` // newest first
}

// objMetaV1 is the P0 format (one unversioned object).
type objMetaV1 struct {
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
	Parts        []partRef         `json:"parts"`
}

var _ storage.SetBackend = (*Set)(nil)

// Open opens (and if necessary formats or upgrades) a drive.
func Open(root string, drive topology.Drive, deploymentID string, opts Options) (*Set, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	f, err := loadOrInitFormat(root, drive, deploymentID)
	if err != nil {
		return nil, err
	}
	s := &Set{root: root, opts: opts, format: f, buckets: map[string]*bucket{}, uploads: map[string]*storage.UploadInfo{}}
	for _, d := range []string{s.tmpDir(), s.mpDir(), s.bucketsDir()} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return nil, err
		}
	}
	// In-flight temporary files are garbage after a restart.
	if ents, err := os.ReadDir(s.tmpDir()); err == nil {
		for _, e := range ents {
			_ = os.RemoveAll(filepath.Join(s.tmpDir(), e.Name()))
		}
	}
	if err := s.loadBuckets(); err != nil {
		return nil, err
	}
	if err := s.loadUploads(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Set) now() time.Time {
	if s.opts.Now != nil {
		return s.opts.Now().UTC()
	}
	return time.Now().UTC()
}

// Format returns the drive's format record.
func (s *Set) Format() Format { return s.format }

// Root returns the drive root.
func (s *Set) Root() string { return s.root }

func (s *Set) sysDir() string     { return filepath.Join(s.root, sysDirName) }
func (s *Set) tmpDir() string     { return filepath.Join(s.sysDir(), "tmp") }
func (s *Set) mpDir() string      { return filepath.Join(s.sysDir(), "multipart") }
func (s *Set) bucketsDir() string { return filepath.Join(s.root, bucketsDirName) }
func (s *Set) bucketDir(b string) string {
	return filepath.Join(s.bucketsDir(), bucketPrefix+b)
}
func (s *Set) objDir(b, key string) string {
	sum := sha256.Sum256([]byte(key))
	h := hex.EncodeToString(sum[:])
	return filepath.Join(s.bucketDir(b), "objects", h[:2], h)
}

func (s *Set) lockFor(b, key string) *sync.Mutex {
	h := fnv.New32a()
	h.Write([]byte(b))
	h.Write([]byte{0})
	h.Write([]byte(key))
	return &s.locks[h.Sum32()%uint32(len(s.locks))]
}

func (s *Set) getBucket(name string) (*bucket, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	b, ok := s.buckets[name]
	if !ok {
		return nil, storage.ErrBucketNotFound
	}
	return b, nil
}

// ---------------------------------------------------------------- buckets

type bucketFile struct {
	V       int                  `json:"v"`
	Name    string               `json:"name"`
	Created time.Time            `json:"created"`
	Config  storage.BucketConfig `json:"config"`
}

func (s *Set) loadBuckets() error {
	ents, err := os.ReadDir(s.bucketsDir())
	if err != nil {
		return err
	}
	for _, e := range ents {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), bucketPrefix) {
			continue
		}
		dir := filepath.Join(s.bucketsDir(), e.Name())
		raw, err := os.ReadFile(filepath.Join(dir, "bucket.json"))
		if err != nil {
			return fmt.Errorf("read bucket metadata %s: %w", dir, err)
		}
		var bf bucketFile
		if err := json.Unmarshal(raw, &bf); err != nil {
			return fmt.Errorf("parse bucket metadata %s: %w", dir, err)
		}
		if bf.V > bucketVersion {
			return fmt.Errorf("%w: bucket %s uses version %d", storage.ErrUnsupportedFormat, bf.Name, bf.V)
		}
		b := &bucket{info: storage.BucketInfo{Name: bf.Name, Created: bf.Created}, idx: &index{}, cfg: bf.Config}
		es, err := s.scanObjects(filepath.Join(dir, "objects"))
		if err != nil {
			return err
		}
		b.idx.load(es)
		s.buckets[bf.Name] = b
	}
	return nil
}

// scanObjects rebuilds the index of a bucket and removes leftovers of
// interrupted writes (object dirs without meta, unreferenced data files).
func (s *Set) scanObjects(objRoot string) ([]entry, error) {
	var es []entry
	shards, err := os.ReadDir(objRoot)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	for _, sh := range shards {
		if !sh.IsDir() {
			continue
		}
		shDir := filepath.Join(objRoot, sh.Name())
		objs, err := os.ReadDir(shDir)
		if err != nil {
			return nil, err
		}
		for _, o := range objs {
			dir := filepath.Join(shDir, o.Name())
			m, err := readMeta(dir)
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					_ = os.RemoveAll(dir)
					continue
				}
				return nil, err
			}
			if len(m.Versions) == 0 {
				_ = os.RemoveAll(dir)
				continue
			}
			referenced := map[string]bool{metaFile: true}
			for _, v := range m.Versions {
				for _, p := range v.Parts {
					referenced[p.File] = true
				}
			}
			if files, err := os.ReadDir(dir); err == nil {
				for _, f := range files {
					if !referenced[f.Name()] {
						_ = os.Remove(filepath.Join(dir, f.Name()))
					}
				}
			}
			es = append(es, entryOf(m))
		}
	}
	return es, nil
}

func entryOf(m *objMeta) entry {
	l := m.Versions[0]
	return entry{Key: m.Key, Size: l.Size, ETag: l.ETag, ModTime: l.ModTime, Deleted: l.DeleteMarker, VersionID: l.VersionID}
}

func (s *Set) writeBucketFile(b *bucket) error {
	b.cfgMu.RLock()
	bf := bucketFile{V: bucketVersion, Name: b.info.Name, Created: b.info.Created, Config: b.cfg}
	b.cfgMu.RUnlock()
	return s.writeJSON(filepath.Join(s.bucketDir(b.info.Name), "bucket.json"), bf)
}

func (s *Set) MakeBucket(_ context.Context, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.buckets[name]; ok {
		return storage.ErrBucketExists
	}
	dir := s.bucketDir(name)
	if err := os.MkdirAll(filepath.Join(dir, "objects"), 0o755); err != nil {
		return err
	}
	b := &bucket{info: storage.BucketInfo{Name: name, Created: s.now()}, idx: &index{}}
	if err := s.writeBucketFile(b); err != nil {
		return err
	}
	s.buckets[name] = b
	return nil
}

func (s *Set) DeleteBucket(_ context.Context, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.buckets[name]
	if !ok {
		return storage.ErrBucketNotFound
	}
	if b.idx.len() > 0 {
		return storage.ErrBucketNotEmpty
	}
	s.upMu.Lock()
	for id, u := range s.uploads {
		if u.Bucket == name {
			_ = os.RemoveAll(filepath.Join(s.mpDir(), id))
			delete(s.uploads, id)
		}
	}
	s.upMu.Unlock()
	// Rename first so a half-deleted bucket is never visible after a crash.
	trash := filepath.Join(s.tmpDir(), "rb-"+topology.NewID())
	if err := renameRetry(s.bucketDir(name), trash); err != nil {
		return err
	}
	delete(s.buckets, name)
	_ = os.RemoveAll(trash)
	return nil
}

func (s *Set) BucketInfo(_ context.Context, name string) (storage.BucketInfo, error) {
	b, err := s.getBucket(name)
	if err != nil {
		return storage.BucketInfo{}, err
	}
	return b.info, nil
}

func (s *Set) ListBuckets(context.Context) ([]storage.BucketInfo, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]storage.BucketInfo, 0, len(s.buckets))
	for _, b := range s.buckets {
		out = append(out, b.info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// BucketEmpty reports whether the bucket holds no versions at all (delete
// markers included, as in S3).
func (s *Set) BucketEmpty(_ context.Context, name string) (bool, error) {
	b, err := s.getBucket(name)
	if err != nil {
		return false, err
	}
	return b.idx.len() == 0, nil
}

func (s *Set) GetBucketConfig(_ context.Context, name string) (storage.BucketConfig, error) {
	b, err := s.getBucket(name)
	if err != nil {
		return storage.BucketConfig{}, err
	}
	b.cfgMu.RLock()
	defer b.cfgMu.RUnlock()
	return b.cfg, nil
}

func (s *Set) PutBucketConfig(_ context.Context, name string, cfg storage.BucketConfig) error {
	b, err := s.getBucket(name)
	if err != nil {
		return err
	}
	b.cfgMu.Lock()
	b.cfg = cfg
	b.cfgMu.Unlock()
	return s.writeBucketFile(b)
}

// ---------------------------------------------------------------- objects

// writeTemp streams r into a new temporary file and returns its path, size
// and MD5. Any read error (including checksum verification failures raised
// by the reader) aborts the write.
func (s *Set) writeTemp(r io.Reader) (path string, size int64, md5hex string, err error) {
	f, err := os.CreateTemp(s.tmpDir(), "up-")
	if err != nil {
		return "", 0, "", err
	}
	tmpName := f.Name() // not the named result, which a failing return clears
	defer func() {
		if err != nil {
			f.Close()
			_ = os.Remove(tmpName)
		}
	}()
	h := md5.New()
	size, err = io.Copy(io.MultiWriter(f, h), r)
	if err != nil {
		return "", 0, "", err
	}
	if s.opts.Fsync {
		if err = f.Sync(); err != nil {
			return "", 0, "", err
		}
	}
	if err = f.Close(); err != nil {
		return "", 0, "", err
	}
	return tmpName, size, hex.EncodeToString(h.Sum(nil)), nil
}

func checkPrecondition(opts storage.PutOptions, cur *version) error {
	exists := cur != nil && !cur.DeleteMarker
	if opts.IfNoneMatch != "" {
		if exists && (opts.IfNoneMatch == "*" || trimETag(opts.IfNoneMatch) == cur.ETag) {
			return storage.ErrPreconditionFailed
		}
	}
	if opts.IfMatch != "" {
		if !exists {
			return storage.ErrObjectNotFound
		}
		if opts.IfMatch != "*" && trimETag(opts.IfMatch) != cur.ETag {
			return storage.ErrPreconditionFailed
		}
	}
	return nil
}

func trimETag(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "W/")
	return strings.Trim(s, `"`)
}

// newVersionID returns a sortable-by-nothing, URL-safe version ID.
func newVersionID() string { return topology.NewID() }

func (s *Set) PutObject(_ context.Context, bucketName, key string, r io.Reader, opts storage.PutOptions) (storage.ObjectInfo, error) {
	b, err := s.getBucket(bucketName)
	if err != nil {
		return storage.ObjectInfo{}, err
	}
	tmp, size, md5hex, err := s.writeTemp(r)
	if err != nil {
		return storage.ObjectInfo{}, err
	}
	defer os.Remove(tmp) // no-op once moved
	var sums map[string]string
	if opts.Checksums != nil {
		sums = opts.Checksums()
	}
	v := version{
		Size: size, ETag: md5hex, ModTime: s.now(),
		ContentType: opts.ContentType, UserMeta: opts.UserMeta, SysMeta: opts.SysMeta,
		Checksums: sums, Tags: opts.Tags,
		Parts: []partRef{{N: 1, Size: size, ETag: md5hex, File: "d-" + topology.NewID()}},
	}
	if len(sums) > 0 {
		v.ChecksumType = "FULL_OBJECT"
	}
	l := s.lockFor(bucketName, key)
	l.Lock()
	defer l.Unlock()
	return s.commitLocked(b, key, v, opts, map[string]string{tmp: v.Parts[0].File})
}

// loadMeta reads the metadata of key, or returns an empty meta.
func (s *Set) loadMeta(bucketName, key string) (*objMeta, error) {
	m, err := readMeta(s.objDir(bucketName, key))
	if errors.Is(err, fs.ErrNotExist) {
		return &objMeta{V: metaVersion, Key: key}, nil
	}
	return m, err
}

// commitLocked installs v as the newest version of key according to the
// bucket's versioning state. The caller holds the key lock. moves maps
// source files to their final names inside the object directory.
func (s *Set) commitLocked(b *bucket, key string, v version, opts storage.PutOptions, moves map[string]string) (storage.ObjectInfo, error) {
	m, err := s.loadMeta(b.info.Name, key)
	if err != nil {
		return storage.ObjectInfo{}, err
	}
	var cur *version
	if len(m.Versions) > 0 {
		cur = &m.Versions[0]
	}
	if err := checkPrecondition(opts, cur); err != nil {
		return storage.ObjectInfo{}, err
	}
	var removed []version
	switch b.versioning() {
	case storage.VersioningEnabled:
		v.VersionID = newVersionID()
	case storage.VersioningSuspended:
		v.VersionID = storage.NullVersionID
		m.Versions, removed = without(m.Versions, storage.NullVersionID)
	default: // never versioned: only the null version exists
		v.VersionID = storage.NullVersionID
		removed, m.Versions = m.Versions, nil
	}
	m.Versions = append([]version{v}, m.Versions...)
	dir := s.objDir(b.info.Name, key)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return storage.ObjectInfo{}, err
	}
	for src, name := range moves {
		if err := renameRetry(src, filepath.Join(dir, name)); err != nil {
			return storage.ObjectInfo{}, err
		}
	}
	if err := s.saveMetaLocked(b, dir, m); err != nil {
		for _, name := range moves {
			_ = os.Remove(filepath.Join(dir, name))
		}
		return storage.ObjectInfo{}, err
	}
	removeData(dir, removed, m.Versions)
	return v.info(b.info.Name, key, true), nil
}

// without returns versions minus the one with vid, and the removed ones.
func without(vs []version, vid string) (keep, removed []version) {
	for _, v := range vs {
		if v.VersionID == vid {
			removed = append(removed, v)
		} else {
			keep = append(keep, v)
		}
	}
	return keep, removed
}

// removeData deletes the data files of removed versions that are not
// referenced by kept versions. Best effort: on Windows a file may still be
// open by a reader; leftovers are collected at the next startup.
func removeData(dir string, removed, kept []version) {
	if len(removed) == 0 {
		return
	}
	keep := map[string]bool{}
	for _, v := range kept {
		for _, p := range v.Parts {
			keep[p.File] = true
		}
	}
	for _, v := range removed {
		for _, p := range v.Parts {
			if !keep[p.File] {
				_ = os.Remove(filepath.Join(dir, p.File))
			}
		}
	}
}

// saveMetaLocked writes meta.json (or removes the object when no versions
// remain) and updates the index.
func (s *Set) saveMetaLocked(b *bucket, dir string, m *objMeta) error {
	if len(m.Versions) == 0 {
		trash := filepath.Join(s.tmpDir(), "rm-"+topology.NewID())
		if err := renameRetry(dir, trash); err == nil {
			_ = os.RemoveAll(trash)
		} else if !errors.Is(err, fs.ErrNotExist) {
			// The directory cannot be moved (on Windows, a reader may hold a
			// data file open). Removing meta.json is enough to delete the
			// object; leftovers are collected at the next startup.
			if err := os.Remove(filepath.Join(dir, metaFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			_ = os.RemoveAll(dir)
		}
		b.idx.del(m.Key)
		return nil
	}
	m.V = metaVersion
	if err := s.writeJSON(filepath.Join(dir, metaFile), m); err != nil {
		return err
	}
	b.idx.put(entryOf(m))
	return nil
}

func (v *version) info(bucket, key string, latest bool) storage.ObjectInfo {
	oi := storage.ObjectInfo{
		Bucket: bucket, Key: key, Size: v.Size, ETag: v.ETag, ModTime: v.ModTime,
		ContentType: v.ContentType, UserMeta: v.UserMeta, SysMeta: v.SysMeta,
		Checksums: v.Checksums, ChecksumType: v.ChecksumType, Multipart: v.Multipart, Tags: v.Tags,
		VersionID: v.VersionID, DeleteMarker: v.DeleteMarker, IsLatest: latest,
	}
	if v.Multipart {
		for _, p := range v.Parts {
			oi.Parts = append(oi.Parts, storage.PartInfo{Number: p.N, Size: p.Size, ETag: p.ETag, Checksums: p.Checksums})
		}
	}
	return oi
}

func readMeta(dir string) (*objMeta, error) {
	raw, err := os.ReadFile(filepath.Join(dir, metaFile))
	if err != nil {
		return nil, err
	}
	var probe struct {
		V int `json:"v"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		return nil, fmt.Errorf("corrupt object metadata in %s: %w", dir, err)
	}
	switch {
	case probe.V > metaVersion:
		return nil, fmt.Errorf("%w: object metadata version %d", storage.ErrUnsupportedFormat, probe.V)
	case probe.V <= 1:
		var o objMetaV1
		if err := json.Unmarshal(raw, &o); err != nil {
			return nil, fmt.Errorf("corrupt object metadata in %s: %w", dir, err)
		}
		return &objMeta{V: metaVersion, Key: o.Key, Versions: []version{{
			VersionID: storage.NullVersionID, Size: o.Size, ETag: o.ETag, ModTime: o.ModTime,
			ContentType: o.ContentType, UserMeta: o.UserMeta, SysMeta: o.SysMeta, Checksums: o.Checksums,
			ChecksumType: o.ChecksumType, Multipart: o.Multipart, Tags: o.Tags, Parts: o.Parts,
		}}}, nil
	}
	var m objMeta
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("corrupt object metadata in %s: %w", dir, err)
	}
	return &m, nil
}

// findVersion returns the requested version (latest when vid is empty).
func findVersion(m *objMeta, vid string) (*version, bool, error) {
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

func (s *Set) statVersion(bucketName, key, vid string) (*objMeta, *version, bool, error) {
	b, err := s.getBucket(bucketName)
	if err != nil {
		return nil, nil, false, err
	}
	if _, ok := b.idx.get(key); !ok {
		if vid != "" {
			return nil, nil, false, storage.ErrVersionNotFound
		}
		return nil, nil, false, storage.ErrObjectNotFound
	}
	m, err := readMeta(s.objDir(bucketName, key))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil, false, storage.ErrObjectNotFound
		}
		return nil, nil, false, err
	}
	v, latest, err := findVersion(m, vid)
	if err != nil {
		return nil, nil, false, err
	}
	if v.DeleteMarker {
		return m, v, latest, &storage.DeleteMarkerError{VersionID: v.VersionID}
	}
	return m, v, latest, nil
}

func (s *Set) StatObject(_ context.Context, bucketName, key, vid string) (storage.ObjectInfo, error) {
	_, v, latest, err := s.statVersion(bucketName, key, vid)
	if err != nil {
		return storage.ObjectInfo{}, err
	}
	return v.info(bucketName, key, latest), nil
}

func (s *Set) OpenObject(_ context.Context, bucketName, key, vid string) (storage.Object, error) {
	_, v, latest, err := s.statVersion(bucketName, key, vid)
	if err != nil {
		return nil, err
	}
	return &diskObject{info: v.info(bucketName, key, latest), dir: s.objDir(bucketName, key), parts: v.Parts}, nil
}

func (s *Set) ListVersions(_ context.Context, bucketName, key string) ([]storage.ObjectInfo, error) {
	b, err := s.getBucket(bucketName)
	if err != nil {
		return nil, err
	}
	if _, ok := b.idx.get(key); !ok {
		return nil, nil
	}
	m, err := readMeta(s.objDir(bucketName, key))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	out := make([]storage.ObjectInfo, len(m.Versions))
	for i := range m.Versions {
		out[i] = m.Versions[i].info(bucketName, key, i == 0)
	}
	return out, nil
}

type diskObject struct {
	info  storage.ObjectInfo
	dir   string
	parts []partRef
}

func (o *diskObject) Info() storage.ObjectInfo { return o.info }
func (o *diskObject) Close() error             { return nil }

func (o *diskObject) Reader(offset, length int64) (io.ReadCloser, error) {
	if offset < 0 || length < 0 || offset+length > o.info.Size {
		return nil, fmt.Errorf("invalid range %d+%d for size %d", offset, length, o.info.Size)
	}
	return &multiFileReader{dir: o.dir, parts: o.parts, offset: offset, remaining: length}, nil
}

// multiFileReader reads a byte range across the part files of an object,
// opening one file at a time.
type multiFileReader struct {
	dir       string
	parts     []partRef
	idx       int
	offset    int64 // offset within the remaining parts
	remaining int64
	cur       *os.File
	curLeft   int64
}

func (r *multiFileReader) Read(p []byte) (int, error) {
	for {
		if r.remaining <= 0 {
			return 0, io.EOF
		}
		if r.cur != nil && r.curLeft > 0 {
			if int64(len(p)) > r.curLeft {
				p = p[:r.curLeft]
			}
			if int64(len(p)) > r.remaining {
				p = p[:r.remaining]
			}
			n, err := r.cur.Read(p)
			r.curLeft -= int64(n)
			r.remaining -= int64(n)
			if err == io.EOF {
				if r.curLeft > 0 {
					return n, io.ErrUnexpectedEOF
				}
				err = nil
			}
			return n, err
		}
		if r.cur != nil {
			r.cur.Close()
			r.cur = nil
		}
		if r.idx >= len(r.parts) {
			return 0, io.ErrUnexpectedEOF
		}
		p0 := r.parts[r.idx]
		r.idx++
		if r.offset >= p0.Size {
			r.offset -= p0.Size
			continue
		}
		f, err := os.Open(filepath.Join(r.dir, p0.File))
		if err != nil {
			return 0, err
		}
		if r.offset > 0 {
			if _, err := f.Seek(r.offset, io.SeekStart); err != nil {
				f.Close()
				return 0, err
			}
		}
		r.cur, r.curLeft = f, p0.Size-r.offset
		r.offset = 0
	}
}

func (r *multiFileReader) Close() error {
	if r.cur != nil {
		return r.cur.Close()
	}
	return nil
}

// DeleteObject applies S3 delete semantics:
//   - with a version ID: that version is removed permanently;
//   - unversioned bucket: the object is removed;
//   - versioning enabled: a delete marker is added;
//   - versioning suspended: the null version is replaced by a null delete marker.
func (s *Set) DeleteObject(_ context.Context, bucketName, key string, opts storage.DeleteOptions) (storage.DeleteResult, error) {
	b, err := s.getBucket(bucketName)
	if err != nil {
		return storage.DeleteResult{}, err
	}
	l := s.lockFor(bucketName, key)
	l.Lock()
	defer l.Unlock()
	m, err := s.loadMeta(bucketName, key)
	if err != nil {
		return storage.DeleteResult{}, err
	}
	dir := s.objDir(bucketName, key)
	if opts.VersionID != "" {
		v, _, err := findVersion(m, opts.VersionID)
		if err != nil {
			return storage.DeleteResult{}, err
		}
		res := storage.DeleteResult{VersionID: v.VersionID, DeleteMarker: v.DeleteMarker}
		var removed []version
		m.Versions, removed = without(m.Versions, opts.VersionID)
		if err := s.saveMetaLocked(b, dir, m); err != nil {
			return storage.DeleteResult{}, err
		}
		removeData(dir, removed, m.Versions)
		return res, nil
	}
	switch b.versioning() {
	case storage.VersioningEnabled, storage.VersioningSuspended:
		dm := version{DeleteMarker: true, ModTime: s.now(), VersionID: newVersionID()}
		var removed []version
		if b.versioning() == storage.VersioningSuspended {
			dm.VersionID = storage.NullVersionID
			m.Versions, removed = without(m.Versions, storage.NullVersionID)
		}
		m.Versions = append([]version{dm}, m.Versions...)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return storage.DeleteResult{}, err
		}
		if err := s.saveMetaLocked(b, dir, m); err != nil {
			return storage.DeleteResult{}, err
		}
		removeData(dir, removed, m.Versions)
		return storage.DeleteResult{VersionID: dm.VersionID, DeleteMarker: true}, nil
	}
	if len(m.Versions) == 0 {
		return storage.DeleteResult{}, storage.ErrObjectNotFound
	}
	removed := m.Versions
	m.Versions = nil
	if err := s.saveMetaLocked(b, dir, m); err != nil {
		return storage.DeleteResult{}, err
	}
	removeData(dir, removed, nil)
	return storage.DeleteResult{}, nil
}

// PutObjectTags implements storage.SetBackend.
func (s *Set) PutObjectTags(_ context.Context, bucketName, key, vid string, tags map[string]string) error {
	b, err := s.getBucket(bucketName)
	if err != nil {
		return err
	}
	l := s.lockFor(bucketName, key)
	l.Lock()
	defer l.Unlock()
	if _, ok := b.idx.get(key); !ok {
		return storage.ErrObjectNotFound
	}
	m, err := s.loadMeta(bucketName, key)
	if err != nil {
		return err
	}
	v, _, err := findVersion(m, vid)
	if err != nil {
		return err
	}
	if v.DeleteMarker {
		return &storage.DeleteMarkerError{VersionID: v.VersionID}
	}
	v.Tags = tags
	return s.saveMetaLocked(b, s.objDir(bucketName, key), m)
}

func (s *Set) ListKeys(_ context.Context, bucketName, prefix, after string, limit int, includeDeleted bool) ([]storage.ObjectInfo, error) {
	b, err := s.getBucket(bucketName)
	if err != nil {
		return nil, err
	}
	es := b.idx.list(prefix, after, limit, includeDeleted)
	out := make([]storage.ObjectInfo, len(es))
	for i, e := range es {
		out[i] = storage.ObjectInfo{Bucket: bucketName, Key: e.Key, Size: e.Size, ETag: e.ETag, ModTime: e.ModTime,
			DeleteMarker: e.Deleted, VersionID: e.VersionID, IsLatest: true}
	}
	return out, nil
}

// ---------------------------------------------------------------- helpers

// writeJSON writes v atomically (temp file + rename).
func (s *Set) writeJSON(path string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp := path + ".tmp-" + topology.NewID()
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(raw); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if s.opts.Fsync {
		if err := f.Sync(); err != nil {
			f.Close()
			os.Remove(tmp)
			return err
		}
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := renameRetry(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// renameRetry renames, retrying briefly on Windows where a concurrent reader
// holding the target open causes a transient sharing violation.
func renameRetry(src, dst string) error {
	var err error
	for i := 0; i < 20; i++ {
		err = os.Rename(src, dst)
		if err == nil || runtime.GOOS != "windows" || errors.Is(err, fs.ErrNotExist) {
			return err
		}
		time.Sleep(time.Duration(i+1) * 5 * time.Millisecond)
	}
	return err
}

// BucketUsage implements storage.UsageReporter.
func (s *Set) BucketUsage(bucket string) (objects, bytes int64, err error) {
	b, err := s.getBucket(bucket)
	if err != nil {
		return 0, 0, err
	}
	o, n := b.idx.usage()
	return o, n, nil
}
