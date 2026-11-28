// SPDX-License-Identifier: MIT OR Apache-2.0

// Package disk implements a storage.SetBackend on one local drive.
//
// On-disk layout (format version 1):
//
//	<root>/.pinion.sys/format.json           drive identity and format version
//	<root>/.pinion.sys/tmp/                  in-flight uploads (cleared at startup)
//	<root>/.pinion.sys/multipart/<id>/       multipart uploads
//	<root>/buckets/bkt-<name>/bucket.json    bucket metadata
//	<root>/buckets/bkt-<name>/objects/<h2>/<sha256(key)>/meta.json
//	<root>/buckets/bkt-<name>/objects/<h2>/<sha256(key)>/d-<id>   data files
//
// Object keys are never used as file names: keys are hashed, which avoids
// problems with case-insensitive file systems, reserved names on Windows,
// path separators and keys like "a" and "a/b" that coexist in S3.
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
	metaVersion    = 1
)

// Options configures a disk set.
type Options struct {
	// Fsync makes every committed write durable before it is acknowledged.
	Fsync bool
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
}

type partRef struct {
	N         int               `json:"n"`
	Size      int64             `json:"size"`
	ETag      string            `json:"etag"`
	File      string            `json:"file"`
	Checksums map[string]string `json:"checksums,omitempty"`
}

type objMeta struct {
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

// Open opens (and if necessary formats) a drive.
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
	V       int       `json:"v"`
	Name    string    `json:"name"`
	Created time.Time `json:"created"`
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
		if bf.V > metaVersion {
			return fmt.Errorf("%w: bucket %s uses version %d", storage.ErrUnsupportedFormat, bf.Name, bf.V)
		}
		b := &bucket{info: storage.BucketInfo{Name: bf.Name, Created: bf.Created}, idx: &index{}}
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
			referenced := map[string]bool{metaFile: true}
			for _, p := range m.Parts {
				referenced[p.File] = true
			}
			if files, err := os.ReadDir(dir); err == nil {
				for _, f := range files {
					if !referenced[f.Name()] {
						_ = os.Remove(filepath.Join(dir, f.Name()))
					}
				}
			}
			es = append(es, entry{Key: m.Key, Size: m.Size, ETag: m.ETag, ModTime: m.ModTime})
		}
	}
	return es, nil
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
	bf := bucketFile{V: metaVersion, Name: name, Created: time.Now().UTC()}
	if err := s.writeJSON(filepath.Join(dir, "bucket.json"), bf); err != nil {
		return err
	}
	s.buckets[name] = &bucket{info: storage.BucketInfo{Name: name, Created: bf.Created}, idx: &index{}}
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

func (s *Set) BucketEmpty(_ context.Context, name string) (bool, error) {
	b, err := s.getBucket(name)
	if err != nil {
		return false, err
	}
	return b.idx.len() == 0, nil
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

func checkPrecondition(opts storage.PutOptions, cur entry, exists bool) error {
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
	m := &objMeta{
		V: metaVersion, Key: key, Size: size, ETag: md5hex, ModTime: time.Now().UTC(),
		ContentType: opts.ContentType, UserMeta: opts.UserMeta, SysMeta: opts.SysMeta,
		Checksums: sums, Tags: opts.Tags,
		Parts: []partRef{{N: 1, Size: size, ETag: md5hex, File: "d-" + topology.NewID()}},
	}
	if len(sums) > 0 {
		m.ChecksumType = "FULL_OBJECT"
	}
	if err := s.commit(b, key, m, opts, map[string]string{tmp: m.Parts[0].File}); err != nil {
		return storage.ObjectInfo{}, err
	}
	return m.info(bucketName), nil
}

// commit atomically installs m as the current version of key. moves maps
// source files to their final names inside the object directory.
func (s *Set) commit(b *bucket, key string, m *objMeta, opts storage.PutOptions, moves map[string]string) error {
	l := s.lockFor(b.info.Name, key)
	l.Lock()
	defer l.Unlock()
	return s.commitLocked(b, key, m, opts, moves)
}

// commitLocked is commit for callers that already hold the key lock.
func (s *Set) commitLocked(b *bucket, key string, m *objMeta, opts storage.PutOptions, moves map[string]string) error {
	cur, exists := b.idx.get(key)
	if err := checkPrecondition(opts, cur, exists); err != nil {
		return err
	}
	dir := s.objDir(b.info.Name, key)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var old *objMeta
	if exists {
		old, _ = readMeta(dir)
	}
	for src, name := range moves {
		if err := renameRetry(src, filepath.Join(dir, name)); err != nil {
			return err
		}
	}
	if err := s.writeJSON(filepath.Join(dir, metaFile), m); err != nil {
		for _, name := range moves {
			_ = os.Remove(filepath.Join(dir, name))
		}
		return err
	}
	b.idx.put(entry{Key: key, Size: m.Size, ETag: m.ETag, ModTime: m.ModTime})
	if old != nil {
		keep := map[string]bool{}
		for _, p := range m.Parts {
			keep[p.File] = true
		}
		for _, p := range old.Parts {
			if !keep[p.File] {
				// Best effort: on Windows the file may still be open by a
				// reader; it is collected at the next startup.
				_ = os.Remove(filepath.Join(dir, p.File))
			}
		}
	}
	return nil
}

func (m *objMeta) info(bucket string) storage.ObjectInfo {
	oi := storage.ObjectInfo{
		Bucket: bucket, Key: m.Key, Size: m.Size, ETag: m.ETag, ModTime: m.ModTime,
		ContentType: m.ContentType, UserMeta: m.UserMeta, SysMeta: m.SysMeta,
		Checksums: m.Checksums, ChecksumType: m.ChecksumType, Multipart: m.Multipart, Tags: m.Tags,
	}
	if m.Multipart {
		for _, p := range m.Parts {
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
	var m objMeta
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("corrupt object metadata in %s: %w", dir, err)
	}
	if m.V > metaVersion {
		return nil, fmt.Errorf("%w: object metadata version %d", storage.ErrUnsupportedFormat, m.V)
	}
	return &m, nil
}

func (s *Set) StatObject(_ context.Context, bucketName, key string) (storage.ObjectInfo, error) {
	b, err := s.getBucket(bucketName)
	if err != nil {
		return storage.ObjectInfo{}, err
	}
	if _, ok := b.idx.get(key); !ok {
		return storage.ObjectInfo{}, storage.ErrObjectNotFound
	}
	m, err := readMeta(s.objDir(bucketName, key))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return storage.ObjectInfo{}, storage.ErrObjectNotFound
		}
		return storage.ObjectInfo{}, err
	}
	return m.info(bucketName), nil
}

func (s *Set) OpenObject(_ context.Context, bucketName, key string) (storage.Object, error) {
	b, err := s.getBucket(bucketName)
	if err != nil {
		return nil, err
	}
	if _, ok := b.idx.get(key); !ok {
		return nil, storage.ErrObjectNotFound
	}
	dir := s.objDir(bucketName, key)
	m, err := readMeta(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, storage.ErrObjectNotFound
		}
		return nil, err
	}
	return &diskObject{info: m.info(bucketName), dir: dir, parts: m.Parts}, nil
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

func (s *Set) DeleteObject(_ context.Context, bucketName, key string) error {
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
	dir := s.objDir(bucketName, key)
	// Move the directory aside first so the delete is atomic.
	trash := filepath.Join(s.tmpDir(), "rm-"+topology.NewID())
	if err := renameRetry(dir, trash); err == nil {
		b.idx.del(key)
		_ = os.RemoveAll(trash)
		return nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		// The directory cannot be moved (on Windows, a reader may hold a data
		// file open). Removing meta.json is enough to delete the object;
		// leftover data files are collected at the next startup.
		if err := os.Remove(filepath.Join(dir, metaFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		_ = os.RemoveAll(dir)
	}
	b.idx.del(key)
	return nil
}

// PutObjectTags implements storage.SetBackend.
func (s *Set) PutObjectTags(_ context.Context, bucketName, key string, tags map[string]string) error {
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
	dir := s.objDir(bucketName, key)
	m, err := readMeta(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return storage.ErrObjectNotFound
		}
		return err
	}
	m.Tags = tags
	return s.writeJSON(filepath.Join(dir, metaFile), m)
}

func (s *Set) ListKeys(_ context.Context, bucketName, prefix, after string, limit int) ([]storage.ObjectInfo, error) {
	b, err := s.getBucket(bucketName)
	if err != nil {
		return nil, err
	}
	es := b.idx.list(prefix, after, limit)
	out := make([]storage.ObjectInfo, len(es))
	for i, e := range es {
		out[i] = storage.ObjectInfo{Bucket: bucketName, Key: e.Key, Size: e.Size, ETag: e.ETag, ModTime: e.ModTime}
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
