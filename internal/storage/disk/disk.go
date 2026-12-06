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
	"bytes"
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
	"github.com/paps-jp/pinion/internal/storage/kindex"
	"github.com/paps-jp/pinion/internal/storage/objmeta"
	"github.com/paps-jp/pinion/internal/storage/writeback"
	"github.com/paps-jp/pinion/internal/topology"
)

const (
	sysDirName     = ".pinion.sys"
	bucketsDirName = "buckets"
	bucketPrefix   = "bkt-"
	metaFile       = "meta.json"
	bucketVersion  = 2
)

// Options configures a disk set.
type Options struct {
	// Fsync makes every committed write durable before it is acknowledged.
	Fsync bool
	// InlineMax is the largest object stored inside meta.json instead of a
	// data file: 0 is the default (objmeta.DefaultInlineMax), negative off.
	InlineMax int64
	// NoMetaLog syncs each meta.json on its own. By default, with Fsync on
	// Linux, a metadata change is made durable by the key index's WAL
	// (group commit, the new meta.json in the record) and meta.json is
	// synced later with the file system (kindex meta log).
	NoMetaLog bool
	// Pack keeps the metadata of new small keys (every version inline or a
	// delete marker) in the key index's log instead of a directory with a
	// meta.json file (kindex pack index). It turns the drive into format v5
	// for good; existing keys keep their files. A v5 drive reads, recovers
	// and collects its pack keys without it, but makes no new ones.
	Pack bool
	// Now overrides the clock (tests).
	Now func() time.Time
}

// Set is a single-drive storage.SetBackend.
type Set struct {
	root      string
	opts      Options
	format    Format
	inlineMax int64
	// mlog: metadata changes go through the meta log of the key index.
	mlog bool
	// pack: the drive is format v5 and its key indexes are pack indexes;
	// packNew: new small keys become pack keys (Options.Pack).
	pack, packNew bool
	// fsSync shares one file system sync (syncfs) among the checkpoints
	// of the buckets (nil without Fsync or off Linux).
	fsSync *groupSync

	mu      sync.RWMutex
	buckets map[string]*bucket

	locks [256]sync.Mutex

	upMu    sync.Mutex
	uploads map[string]*storage.UploadInfo
}

type bucket struct {
	info storage.BucketInfo
	idx  *kindex.Index

	cfgMu sync.RWMutex
	cfg   storage.BucketConfig
}

func (b *bucket) versioning() string {
	b.cfgMu.RLock()
	defer b.cfgMu.RUnlock()
	return b.cfg.Versioning
}

// The metadata model and versioning rules are shared with the erasure
// backend (internal/storage/objmeta).
type (
	partRef = objmeta.PartRef
	version = objmeta.Version
	objMeta = objmeta.Meta
	entry   = objmeta.Entry
)

const metaVersion = objmeta.MetaVersion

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
	s := &Set{root: root, opts: opts, format: f, buckets: map[string]*bucket{}, uploads: map[string]*storage.UploadInfo{},
		inlineMax: objmeta.InlineLimit(opts.InlineMax, 1)}
	if opts.Fsync && syncFSSupported {
		s.fsSync = newGroupSync(func() error { return syncFS(root) })
		s.mlog = !opts.NoMetaLog
	}
	for _, d := range []string{s.tmpDir(), s.mpDir(), s.bucketsDir()} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return nil, err
		}
	}
	if opts.Pack && s.format.Version < formatVersionPack {
		// Before the indexes convert: from now on a build without pack
		// indexes must refuse the drive.
		if err := s.setFormatVersion(formatVersionPack); err != nil {
			return nil, err
		}
	}
	s.pack = s.format.Version == formatVersionPack
	s.packNew = s.pack && opts.Pack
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
	// Every bucket's index replayed its meta log above: the drive is at
	// rest (v3) until this server uses the meta log. A v5 drive stays v5.
	v := formatVersion
	switch {
	case s.pack:
		v = formatVersionPack
	case s.mlog:
		v = formatVersionLog
	}
	if err := s.setFormatVersion(v); err != nil {
		s.Close()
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
		b := &bucket{info: storage.BucketInfo{Name: bf.Name, Created: bf.Created}, cfg: bf.Config}
		if b.idx, err = s.openIndex(bf.Name); err != nil {
			return err
		}
		s.buckets[bf.Name] = b
	}
	return nil
}

// scanObjects returns the index entries of a bucket's keys with a meta.json
// file (walkObjects).
func (s *Set) scanObjects(objRoot string) ([]entry, error) {
	var es []entry
	err := s.walkObjects(objRoot, func(e entry) error {
		es = append(es, e)
		return nil
	})
	return es, err
}

// walkObjects calls fn with the index entry of every key with a meta.json
// file and removes leftovers of interrupted writes (object dirs without
// meta, unreferenced data files).
func (s *Set) walkObjects(objRoot string, fn func(entry) error) error {
	shards, err := os.ReadDir(objRoot)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	for _, sh := range shards {
		if !sh.IsDir() {
			continue
		}
		shDir := filepath.Join(objRoot, sh.Name())
		objs, err := os.ReadDir(shDir)
		if err != nil {
			return err
		}
		for _, o := range objs {
			dir := filepath.Join(shDir, o.Name())
			m, err := readMeta(dir)
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					_ = os.RemoveAll(dir)
					continue
				}
				return err
			}
			if len(m.Versions) == 0 && !m.LowerHidden {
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
			if err := fn(objmeta.EntryOf(m)); err != nil {
				return err
			}
		}
	}
	return nil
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
	b := &bucket{info: storage.BucketInfo{Name: name, Created: s.now()}}
	var err error
	if b.idx, err = kindex.Build(s.indexDir(name), nil, s.indexOptions(name)); err != nil {
		return err
	}
	if err := s.writeBucketFile(b); err != nil {
		b.idx.Close()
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
	if es, err := b.idx.List("", "", 1, true); err != nil {
		return err
	} else if len(es) > 0 { // whiteouts do not count
		return storage.ErrBucketNotEmpty
	}
	// The index goes with the bucket: no checkpoint (its file system sync
	// can take minutes on a busy volume, with the set locked).
	b.idx.Abandon()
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
	if s.opts.Fsync {
		if err := syncDirs(s.bucketsDir()); err != nil {
			return err
		}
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
	es, err := b.idx.List("", "", 1, true)
	return len(es) == 0, err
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
	var dst io.Writer = f
	if s.opts.Fsync {
		dst = writeback.New(f) // the disk writes while the body arrives
	}
	size, err = io.Copy(io.MultiWriter(dst, h), r)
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

func (s *Set) PutObject(_ context.Context, bucketName, key string, r io.Reader, opts storage.PutOptions) (storage.ObjectInfo, error) {
	b, err := s.getBucket(bucketName)
	if err != nil {
		return storage.ObjectInfo{}, err
	}
	data, rest, inline, err := objmeta.ReadInline(r, s.inlineMax)
	if err != nil {
		return storage.ObjectInfo{}, err
	}
	if inline {
		return s.putInline(b, key, data, opts)
	}
	tmp, size, md5hex, err := s.writeTemp(rest)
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
	objmeta.LockOptions(&v, opts)
	objmeta.EncryptionOptions(&v, opts)
	if len(sums) > 0 {
		v.ChecksumType = "FULL_OBJECT"
	}
	l := s.lockFor(bucketName, key)
	l.Lock()
	defer l.Unlock()
	return s.commitLocked(b, key, v, opts, map[string]string{tmp: v.Parts[0].File})
}

// putInline stores a small object inside meta.json.
func (s *Set) putInline(b *bucket, key string, data []byte, opts storage.PutOptions) (storage.ObjectInfo, error) {
	sum := md5.Sum(data)
	md5hex := hex.EncodeToString(sum[:])
	var sums map[string]string
	if opts.Checksums != nil {
		sums = opts.Checksums()
	}
	size := int64(len(data))
	v := version{
		Size: size, ETag: md5hex, ModTime: s.now(),
		ContentType: opts.ContentType, UserMeta: opts.UserMeta, SysMeta: opts.SysMeta,
		Checksums: sums, Tags: opts.Tags,
		Parts: []partRef{{N: 1, Size: size, ETag: md5hex}},
	}
	v.SetInline(data)
	objmeta.LockOptions(&v, opts)
	objmeta.EncryptionOptions(&v, opts)
	if len(sums) > 0 {
		v.ChecksumType = "FULL_OBJECT"
	}
	l := s.lockFor(b.info.Name, key)
	l.Lock()
	defer l.Unlock()
	return s.commitLocked(b, key, v, opts, nil)
}

// spillInline moves the inline data of v to a new data file (the key holds
// too much inline data already) and records the move.
func (s *Set) spillInline(v *version, moves map[string]string) (map[string]string, error) {
	tmp, _, _, err := s.writeTemp(bytes.NewReader(v.Inline))
	if err != nil {
		return moves, err
	}
	if moves == nil {
		moves = map[string]string{}
	}
	v.Parts[0].File = "d-" + topology.NewID()
	moves[tmp] = v.Parts[0].File
	v.Inline, v.InlineCRC = nil, ""
	return moves, nil
}

// keyKind says where the metadata of a key lives.
type keyKind int

const (
	keyNone keyKind = iota // the key has no metadata
	keyFile                // meta.json in the key's directory
	keyPack                // a record in the log of a pack index (no directory)
)

// loadMeta reads the metadata of key, or returns an empty meta (keyNone).
// The caller holds the key lock.
func (s *Set) loadMeta(b *bucket, key string) (*objMeta, keyKind, error) {
	if b.idx.IsPack() {
		_, raw, ok, err := b.idx.GetMeta(key)
		if err != nil {
			return nil, keyNone, err
		}
		if ok && raw != nil {
			m, err := objmeta.Parse(raw, b.info.Name+"/"+key)
			return m, keyPack, err
		}
	}
	m, err := readMeta(s.objDir(b.info.Name, key))
	if errors.Is(err, fs.ErrNotExist) {
		return &objMeta{V: metaVersion, Key: key}, keyNone, nil
	}
	if err != nil {
		return nil, keyNone, err
	}
	return m, keyFile, nil
}

// readKey returns the metadata of a key the index lists; ok is false when
// it lists none (or its meta.json is gone meanwhile).
func (s *Set) readKey(b *bucket, key string) (m *objMeta, ok bool, err error) {
	if b.idx.IsPack() {
		_, raw, ok, err := b.idx.GetMeta(key)
		if err != nil || !ok {
			return nil, false, err
		}
		if raw != nil {
			m, err := objmeta.Parse(raw, b.info.Name+"/"+key)
			return m, err == nil, err
		}
	} else if _, ok, err := b.idx.Get(key); err != nil || !ok {
		return nil, false, err
	}
	m, err = readMeta(s.objDir(b.info.Name, key))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	return m, err == nil, err
}

// commitLocked installs v as the newest version of key according to the
// bucket's versioning state. The caller holds the key lock. moves maps
// source files to their final names inside the object directory.
func (s *Set) commitLocked(b *bucket, key string, v version, opts storage.PutOptions, moves map[string]string) (storage.ObjectInfo, error) {
	m, kind, err := s.loadMeta(b, key)
	if err != nil {
		return storage.ObjectInfo{}, err
	}
	if v.IsInline() && objmeta.InlineBytes(m)+int64(len(v.Inline)) > objmeta.InlineKeyMax {
		if moves, err = s.spillInline(&v, moves); err != nil {
			return storage.ObjectInfo{}, err
		}
		for tmp := range moves {
			defer os.Remove(tmp) // no-op once moved
		}
	}
	v, removed, err := objmeta.ApplyPut(m, v, b.versioning(), opts)
	if err != nil {
		return storage.ObjectInfo{}, err
	}
	dir := s.objDir(b.info.Name, key)
	if len(moves) > 0 {
		// Without data files the key may need no directory (a pack key);
		// saveMetaLocked makes one for a meta.json file.
		dirs, err := mkdirKey(dir)
		if err != nil {
			return storage.ObjectInfo{}, err
		}
		for src, name := range moves {
			if err := renameRetry(src, filepath.Join(dir, name)); err != nil {
				return storage.ObjectInfo{}, err
			}
		}
		if err := s.syncKeyDirs(dirs, moves); err != nil {
			return storage.ObjectInfo{}, err
		}
	}
	if err := s.saveMetaLocked(b, dir, m, kind); err != nil {
		for _, name := range moves {
			_ = os.Remove(filepath.Join(dir, name))
		}
		return storage.ObjectInfo{}, err
	}
	removeData(dir, removed, m.Versions)
	return v.Info(b.info.Name, key, true), nil
}

// removeData deletes the data files of removed versions that are not
// referenced by kept versions. Best effort: on Windows a file may still be
// open by a reader; leftovers are collected at the next startup.
func removeData(dir string, removed, kept []version) {
	for _, f := range objmeta.UnreferencedFiles(removed, kept) {
		_ = os.Remove(filepath.Join(dir, f))
	}
}

// saveMetaLocked writes meta.json (or removes the object when no versions
// remain and no MinIO key underneath has to stay hidden) and updates the
// index. kind is where the metadata was (loadMeta). In a pack index the
// metadata of a small key goes to the log instead (saveMetaPack).
func (s *Set) saveMetaLocked(b *bucket, dir string, m *objMeta, kind keyKind) error {
	gone := len(m.Versions) == 0 && !m.LowerHidden
	if b.idx.IsPack() {
		return s.saveMetaPack(b, dir, m, kind, gone)
	}
	if !gone && kind != keyFile {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	if s.mlog {
		return s.saveMetaLogged(b, dir, m, false)
	}
	t, err := b.idx.Log(m.Key) // before the change, so a crash cannot hide it from the index
	if err != nil {
		return err
	}
	if len(m.Versions) == 0 && !m.LowerHidden {
		if err := s.removeKey(dir); err != nil {
			return err
		}
		return b.idx.Del(t, m.Key)
	}
	raw, err := objmeta.Marshal(m) // v3 with inline data, v2 otherwise
	if err != nil {
		return err
	}
	if err := s.writeAtomic(filepath.Join(dir, metaFile), raw, s.opts.Fsync); err != nil {
		return err
	}
	return b.idx.Put(t, objmeta.EntryOf(m))
}

// saveMetaLogged is saveMetaLocked with the meta log: the WAL record
// carries the new meta.json (or the removal), so once the group commit
// returns the change survives a crash, and meta.json is written without
// its own fsync (the index's checkpoint syncs the file system). A
// meta.json too large for the log is synced on its own, with its
// directories. Data files moved into the key directory must be durable
// already (syncKeyDirs).
//
// With own (a pack index without the meta log) the records are the same,
// but the writer makes each change durable itself: the index's checkpoint
// does not sync the file system then.
func (s *Set) saveMetaLogged(b *bucket, dir string, m *objMeta, own bool) error {
	own = own && s.opts.Fsync
	if len(m.Versions) == 0 && !m.LowerHidden {
		t, err := b.idx.LogGone(m.Key)
		if err != nil {
			return err
		}
		err = s.removeKey(dir)
		if err == nil && own {
			err = syncDirs(filepath.Dir(dir), s.tmpDir())
		}
		if err != nil {
			b.idx.Abort(t)
			return err
		}
		return b.idx.Del(t, m.Key)
	}
	raw, err := objmeta.Marshal(m)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, metaFile)
	if len(raw) > kindex.MetaLogMax {
		t, err := b.idx.LogSum(m.Key, raw)
		if err != nil {
			return err
		}
		err = s.writeAtomic(path, raw, true)
		if err == nil {
			err = syncDirs(keyDirs(dir)...)
		}
		if err != nil {
			b.idx.Abort(t)
			return err
		}
		return b.idx.Put(t, objmeta.EntryOf(m))
	}
	t, err := b.idx.LogMeta(m.Key, raw)
	if err != nil {
		return err
	}
	err = s.writeAtomic(path, raw, own)
	if err == nil && own {
		err = syncDirs(keyDirs(dir)...)
	}
	if err != nil {
		b.idx.Abort(t)
		return err
	}
	return b.idx.Put(t, objmeta.EntryOf(m))
}

// saveMetaPack is saveMetaLocked in a pack index. A small key (packable)
// that is new, with Options.Pack, or a pack key already is kept in the log:
// one record (P), no directory or file. Any other key has a meta.json file
// and logs its changes as the meta log does; a pack key that needs a file
// (a data file, or metadata too large for the log) becomes one for good.
func (s *Set) saveMetaPack(b *bucket, dir string, m *objMeta, kind keyKind, gone bool) error {
	if gone && kind == keyPack {
		t, err := b.idx.LogGone(m.Key)
		if err != nil {
			return err
		}
		return b.idx.Del(t, m.Key)
	}
	if !gone && (kind == keyPack || (kind == keyNone && s.packNew)) {
		raw, err := objmeta.Marshal(m)
		if err != nil {
			return err
		}
		if packable(m, raw) {
			t, err := b.idx.LogPack(m.Key, raw)
			if err != nil {
				return err
			}
			// Logged: the change happens even if Put fails (the next
			// open recovers it).
			return b.idx.Put(t, objmeta.EntryOf(m))
		}
	}
	if !gone && kind != keyFile {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	return s.saveMetaLogged(b, dir, m, !s.mlog)
}

// packable reports whether the metadata of a key (raw, marshalled) can be
// kept in the log: every version is inline or a delete marker, and it fits
// in a record.
func packable(m *objMeta, raw []byte) bool {
	if len(raw) > kindex.MetaLogMax {
		return false
	}
	for i := range m.Versions {
		v := &m.Versions[i]
		if v.DeleteMarker {
			continue
		}
		if !v.IsInline() {
			return false
		}
		for _, p := range v.Parts {
			if p.File != "" {
				return false
			}
		}
	}
	return true
}

// removeKey deletes the directory of a key (its meta.json and data files).
func (s *Set) removeKey(dir string) error {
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
	return nil
}

// keyDirs returns the directory of a key with its parents up to the
// bucket's objects directory: the directories whose entries hold the key.
func keyDirs(dir string) []string {
	shard := filepath.Dir(dir)
	return []string{dir, shard, filepath.Dir(shard)}
}

// mkdirKey creates the directory of a key. It returns the directories
// whose entries changed: the key's, and its parents that gained it.
func mkdirKey(dir string) ([]string, error) {
	dirs := []string{dir}
	if _, err := os.Stat(dir); err == nil {
		return dirs, nil
	}
	shard := filepath.Dir(dir)
	dirs = append(dirs, shard)
	if _, err := os.Stat(shard); err != nil {
		dirs = append(dirs, filepath.Dir(shard))
	}
	return dirs, os.MkdirAll(dir, 0o755)
}

// syncKeyDirs makes the data files just moved into a key's directory (the
// directories of mkdirKey) durable before the meta log records the
// change: the log carries only meta.json. With the meta log off,
// meta.json's own fsync has done it.
func (s *Set) syncKeyDirs(dirs []string, moves map[string]string) error {
	if !s.mlog || len(moves) == 0 {
		return nil
	}
	return syncDirs(dirs...)
}

// readMetaRaw returns the meta.json of a key, or nil when it has none
// (meta log replay).
func (s *Set) readMetaRaw(bucket, key string) ([]byte, error) {
	raw, err := os.ReadFile(filepath.Join(s.objDir(bucket, key), metaFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return raw, err
}

// applyMeta writes the meta.json of a key replayed from the meta log (raw
// nil: removes the key) and deletes the data files it does not reference.
// The replay syncs the file system afterwards; without syncfs the file is
// synced here.
func (s *Set) applyMeta(bucket, key string, raw []byte) error {
	dir := s.objDir(bucket, key)
	if raw == nil {
		return s.removeKey(dir)
	}
	m, err := objmeta.Parse(raw, dir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := s.writeAtomic(filepath.Join(dir, metaFile), raw, s.opts.Fsync && s.fsSync == nil); err != nil {
		return err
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
	return nil
}

func readMeta(dir string) (*objMeta, error) {
	raw, err := os.ReadFile(filepath.Join(dir, metaFile))
	if err != nil {
		return nil, err
	}
	return objmeta.Parse(raw, dir)
}

func (s *Set) statVersion(bucketName, key, vid string) (*objMeta, *version, bool, error) {
	b, err := s.getBucket(bucketName)
	if err != nil {
		return nil, nil, false, err
	}
	m, ok, err := s.readKey(b, key)
	if err != nil {
		return nil, nil, false, err
	}
	if !ok {
		if vid != "" {
			return nil, nil, false, storage.ErrVersionNotFound
		}
		return nil, nil, false, storage.ErrObjectNotFound
	}
	if len(m.Versions) == 0 && vid != "" { // a whiteout
		return nil, nil, false, storage.ErrVersionNotFound
	}
	v, latest, err := objmeta.FindVersion(m, vid)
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
	return v.Info(bucketName, key, latest), nil
}

func (s *Set) OpenObject(_ context.Context, bucketName, key, vid string) (storage.Object, error) {
	_, v, latest, err := s.statVersion(bucketName, key, vid)
	if err != nil {
		return nil, err
	}
	if v.IsInline() {
		data, err := v.InlineData()
		if err != nil {
			return nil, fmt.Errorf("object %s/%s: %w", bucketName, key, err)
		}
		return &diskObject{info: v.Info(bucketName, key, latest), inline: data, isInline: true}, nil
	}
	return &diskObject{info: v.Info(bucketName, key, latest), dir: s.objDir(bucketName, key), parts: v.Parts}, nil
}

func (s *Set) ListVersions(_ context.Context, bucketName, key string) ([]storage.ObjectInfo, error) {
	b, err := s.getBucket(bucketName)
	if err != nil {
		return nil, err
	}
	m, ok, err := s.readKey(b, key)
	if err != nil || !ok {
		return nil, err
	}
	out := make([]storage.ObjectInfo, len(m.Versions))
	for i := range m.Versions {
		out[i] = m.Versions[i].Info(bucketName, key, i == 0)
	}
	return out, nil
}

type diskObject struct {
	info     storage.ObjectInfo
	dir      string
	parts    []partRef
	inline   []byte
	isInline bool
}

func (o *diskObject) Info() storage.ObjectInfo { return o.info }
func (o *diskObject) Close() error             { return nil }

func (o *diskObject) Reader(offset, length int64) (io.ReadCloser, error) {
	if offset < 0 || length < 0 || offset+length > o.info.Stored() {
		return nil, fmt.Errorf("invalid range %d+%d for size %d", offset, length, o.info.Stored())
	}
	if o.isInline {
		return io.NopCloser(bytes.NewReader(o.inline[offset : offset+length])), nil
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
	m, kind, err := s.loadMeta(b, key)
	if err != nil {
		return storage.DeleteResult{}, err
	}
	dir := s.objDir(bucketName, key)
	res, removed, err := objmeta.ApplyDelete(m, b.versioning(), opts, s.now())
	if err != nil {
		return storage.DeleteResult{}, err
	}
	if err := s.saveMetaLocked(b, dir, m, kind); err != nil {
		return storage.DeleteResult{}, err
	}
	removeData(dir, removed, m.Versions)
	return res, nil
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
	m, kind, err := s.loadMeta(b, key)
	if err != nil {
		return err
	}
	if kind == keyNone {
		return storage.ErrObjectNotFound
	}
	v, _, err := objmeta.FindVersion(m, vid)
	if err != nil {
		return err
	}
	if v.DeleteMarker {
		return &storage.DeleteMarkerError{VersionID: v.VersionID}
	}
	v.Tags = tags
	return s.saveMetaLocked(b, s.objDir(bucketName, key), m, kind)
}

// SetReplicationStatus implements storage.SetBackend.
func (s *Set) SetReplicationStatus(_ context.Context, bucketName, key, vid, status string) error {
	b, err := s.getBucket(bucketName)
	if err != nil {
		return err
	}
	l := s.lockFor(bucketName, key)
	l.Lock()
	defer l.Unlock()
	m, kind, err := s.loadMeta(b, key)
	if err != nil {
		return err
	}
	if kind == keyNone {
		return storage.ErrObjectNotFound
	}
	v, _, err := objmeta.FindVersion(m, vid)
	if err != nil {
		return err
	}
	if v.Replication == status {
		return nil
	}
	v.Replication = status
	return s.saveMetaLocked(b, s.objDir(bucketName, key), m, kind)
}

// PutObjectLock implements storage.SetBackend.
func (s *Set) PutObjectLock(_ context.Context, bucketName, key, vid string, u storage.LockUpdate) error {
	b, err := s.getBucket(bucketName)
	if err != nil {
		return err
	}
	l := s.lockFor(bucketName, key)
	l.Lock()
	defer l.Unlock()
	m, kind, err := s.loadMeta(b, key)
	if err != nil {
		return err
	}
	if kind == keyNone {
		return storage.ErrObjectNotFound
	}
	v, _, err := objmeta.FindVersion(m, vid)
	if err != nil {
		return err
	}
	if v.DeleteMarker {
		return &storage.DeleteMarkerError{VersionID: v.VersionID}
	}
	if u.Now.IsZero() {
		u.Now = s.now()
	}
	if err := u.Apply(&v.Retention, &v.LegalHold); err != nil {
		return err
	}
	return s.saveMetaLocked(b, s.objDir(bucketName, key), m, kind)
}

func (s *Set) ListKeys(_ context.Context, bucketName, prefix, after string, limit int, includeDeleted bool) ([]storage.ObjectInfo, error) {
	b, err := s.getBucket(bucketName)
	if err != nil {
		return nil, err
	}
	es, err := b.idx.List(prefix, after, limit, includeDeleted)
	if err != nil {
		return nil, err
	}
	out := make([]storage.ObjectInfo, len(es))
	for i, e := range es {
		out[i] = e.Info(bucketName)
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
	return s.writeAtomic(path, raw, s.opts.Fsync)
}

// writeAtomic replaces the file at path with raw atomically, fsyncing the
// file first when fsync is set.
func (s *Set) writeAtomic(path string, raw []byte, fsync bool) error {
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
	if fsync {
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
	o, n := b.idx.Usage()
	return o, n, nil
}

// ---------------------------------------------------------------- key index

func (s *Set) indexDir(bucket string) string { return filepath.Join(s.bucketDir(bucket), "index") }

func (s *Set) indexOptions(bucket string) kindex.Options {
	var durable func() error
	if s.fsSync != nil {
		durable = s.fsSync.Wait
	}
	return kindex.Options{
		Fsync:   s.opts.Fsync,
		MetaLog: s.mlog,
		Durable: durable,
		// A meta log left by a crash is replayed even with the meta log
		// off now.
		ReadMeta:  func(key string) ([]byte, error) { return s.readMetaRaw(bucket, key) },
		ApplyMeta: func(key string, raw []byte) error { return s.applyMeta(bucket, key, raw) },
		// The WAL names keys whose meta.json may have changed: their
		// entries are re-read from meta.json, the source of truth.
		Load: func(key string) (objmeta.Entry, bool, error) {
			m, err := readMeta(s.objDir(bucket, key))
			if errors.Is(err, fs.ErrNotExist) {
				return objmeta.Entry{}, false, nil
			}
			if err != nil {
				return objmeta.Entry{}, false, err
			}
			if len(m.Versions) == 0 && !m.LowerHidden {
				return objmeta.Entry{}, false, nil
			}
			return objmeta.EntryOf(m), true, nil
		},
		Pack: s.pack,
		// The metadata of a pack key, from its record in the log.
		Entry: func(key string, raw []byte) (objmeta.Entry, bool, error) {
			m, err := objmeta.Parse(raw, bucket+"/"+key)
			if err != nil {
				return objmeta.Entry{}, false, err
			}
			if len(m.Versions) == 0 && !m.LowerHidden {
				return objmeta.Entry{}, false, nil
			}
			return objmeta.EntryOf(m), true, nil
		},
	}
}

// openIndex opens a bucket's key index. A bucket without one (written by a
// format v2 server) or with a damaged one is scanned once and indexed.
func (s *Set) openIndex(bucket string) (*kindex.Index, error) {
	dir := s.indexDir(bucket)
	idx, err := kindex.Open(dir, s.indexOptions(bucket))
	if err == nil {
		return idx, nil
	}
	if errors.Is(err, fs.ErrPermission) {
		// Not damage: the server may not open its own files (for example
		// data written as root, served by a non-root container). Rebuilding
		// would rescan every key of the bucket and fail the same way.
		return nil, fmt.Errorf("open the key index of bucket %s: %w", bucket, err)
	}
	if s.pack && !errors.Is(err, kindex.ErrNoIndex) && !errors.Is(err, kindex.ErrCorrupt) {
		// The log of a pack index holds the metadata of its pack keys: an
		// error that is not damage (a failing read, too many open files)
		// must not start a rebuild from a log that could not be read.
		return nil, fmt.Errorf("open the key index of bucket %s: %w", bucket, err)
	}
	if !errors.Is(err, kindex.ErrNoIndex) {
		fmt.Fprintf(os.Stderr, "pinion: rebuilding the key index of bucket %s: %v\n", bucket, err)
	}
	objRoot := filepath.Join(s.bucketDir(bucket), "objects")
	if s.pack {
		// Sorted on disk: the keys of a large bucket do not fit in memory.
		idx, err = kindex.BuildPack(dir, s.indexOptions(bucket), func(add func(objmeta.Entry) error) error {
			return s.walkObjects(objRoot, add)
		})
		if err != nil {
			return nil, fmt.Errorf("index bucket %s: %w", bucket, err)
		}
		return idx, nil
	}
	es, err := s.scanObjects(objRoot)
	if err != nil {
		return nil, err
	}
	idx, err = kindex.Build(dir, es, s.indexOptions(bucket))
	if err != nil {
		return nil, fmt.Errorf("index bucket %s: %w", bucket, err)
	}
	return idx, nil
}

// Close closes the key indexes (pending changes stay in their WAL).
func (s *Set) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	// With the meta log, closing an index checkpoints it: its WAL then
	// holds key records only. The indexes close in parallel, so their
	// checkpoints share one file system sync (fsSync), which Close waits for
	// at most kindex.CloseWait.
	var (
		mu      sync.Mutex
		first   error
		pending bool
		wg      sync.WaitGroup
	)
	for _, b := range s.buckets {
		if b.idx == nil {
			continue
		}
		wg.Add(1)
		go func(b *bucket) {
			defer wg.Done()
			err := b.idx.Close()
			mu.Lock()
			defer mu.Unlock()
			switch {
			case errors.Is(err, kindex.ErrNotCheckpointed):
				pending = true
			case err != nil && first == nil:
				first = fmt.Errorf("close the key index of bucket %s: %w", b.info.Name, err)
			}
		}(b)
	}
	wg.Wait()
	if first != nil {
		return first // the drive stays v4: the next start replays the log
	}
	if pending {
		// The file system sync did not finish in time: the drive stays v4
		// and the next start replays the log (nothing is lost).
		return nil
	}
	if s.mlog && !s.pack {
		return s.setFormatVersion(formatVersion)
	}
	return nil
}
