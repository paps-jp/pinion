// SPDX-License-Identifier: MIT OR Apache-2.0

// Package erasure implements a storage.SetBackend that stores every object
// across the N drives of an erasure set with Reed–Solomon coding (k data +
// m parity shards), so the set survives the loss of up to m drives.
//
// Layout on every drive of the set (format v3):
//
//	.pinion.sys/format.json                                 drive identity and pool layout
//	.pinion.sys/tmp/                                        in-flight writes
//	.pinion.sys/multipart/<id>/upload.json, part-NNNNN.json multipart uploads
//	buckets/bkt-<name>/bucket.json                          bucket metadata (replicated)
//	buckets/bkt-<name>/objects/<h2>/<sha256(key)>/meta.json all versions of a key (replicated)
//	buckets/bkt-<name>/objects/<h2>/<sha256(key)>/d-<id>    one shard file per drive
//
// meta.json is the same v2 document as on single drives (internal/storage/
// objmeta) with an "ec" section per version, and it is byte-identical on
// every drive. Reads pick the copy that at least k drives agree on; writes
// succeed when the data and metadata reached the write quorum (k drives, or
// k+1 when k == m) and are rolled back otherwise.
package erasure

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"hash/fnv"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	ec "github.com/paps-jp/pinion/internal/erasure"
	"github.com/paps-jp/pinion/internal/storage"
	"github.com/paps-jp/pinion/internal/storage/drive"
	"github.com/paps-jp/pinion/internal/storage/objmeta"
	"github.com/paps-jp/pinion/internal/topology"
)

const (
	sysDir        = ".pinion.sys"
	tmpDir        = sysDir + "/tmp"
	dataPrefix    = "d-" // shard files in an object directory
	mpDir         = sysDir + "/multipart"
	bucketsDir    = "buckets"
	bucketPrefix  = "bkt-"
	metaFile      = "meta.json"
	bucketVersion = 2
)

// Options configures a set.
type Options struct {
	// Parity is the number of parity shards for new objects.
	Parity int
	// BlockSize overrides the erasure block size (tests).
	BlockSize int
	// InlineMax is the largest object stored inside meta.json (a full copy
	// on every drive) instead of erasure-coded data files: 0 is the default
	// (objmeta.DefaultInlineMax for the set's drive count), negative off.
	InlineMax int64
	// SHA256 makes new shard files use the SHA-256 block hash, which older
	// builds read, instead of CRC-32C (meta.json v4). Existing objects keep
	// the hash they were written with either way.
	SHA256 bool
	// Now overrides the clock (tests).
	Now func() time.Time
	Log *slog.Logger
	// OnPartial is called when a write reached the quorum but missed some
	// drives, or a read found a damaged shard; the key needs healing.
	OnPartial func(bucket, key string)

	// Distributed mode: other nodes write to the same drives, so cached
	// state (buckets, the listing index, uploads) is refreshed from the
	// drives on a miss and through OnChange notifications.
	Distributed bool
	// Locker serializes writes to a key across nodes (nil: in-process locks).
	Locker interface {
		Lock(ctx context.Context, resource string) (func(), error)
	}
	// OnChange is called after a bucket (key == "") or a key changed, so
	// other nodes can refresh their caches.
	OnChange func(bucket, key string)
	// MetaVersion returns the newest meta.json version every node of the
	// deployment reads (nil: this build's, objmeta.MetaVersion). While
	// nodes run different versions (a rolling upgrade), new objects are
	// written without the features older nodes cannot read: inline data,
	// block hashes other than SHA-256.
	MetaVersion func() int
	// Name identifies the set the same way on every node (its pool and its
	// place in the pool), for the key locks it takes through Locker and for
	// change notifications. The index given to Open is this node's
	// position of the set, which differs between nodes that run with and
	// without a decommissioned pool. Empty: "set<index>".
	Name string
}

// staleTmp is how long a file in the temporary folder must have been left
// alone before a starting node removes it. Writes in flight keep their
// files' modification times current.
const staleTmp = time.Hour

// cleanTmp removes what interrupted writes left in the temporary folder of
// every drive. A single node owns its drives, so it empties the folder. In
// a cluster the drives are shared: other nodes may be writing there right
// now, so only entries untouched for staleTmp go.
func (s *Set) cleanTmp(ctx context.Context) {
	if !s.opts.Distributed {
		s.each(ctx, func(_ int, d drive.Drive) error {
			if err := d.Remove(ctx, tmpDir); err != nil {
				return err
			}
			return d.WriteFile(ctx, tmpDir+"/.keep", nil)
		})
		return
	}
	cutoff := s.now().Add(-staleTmp)
	s.each(ctx, func(_ int, d drive.Drive) error {
		ents, err := d.List(ctx, tmpDir)
		if drive.IsNotFound(err) {
			return d.WriteFile(ctx, tmpDir+"/.keep", nil)
		}
		if err != nil {
			return err
		}
		for _, e := range ents {
			if e.Name == ".keep" {
				continue
			}
			p := tmpDir + "/" + e.Name
			if fi, err := d.Stat(ctx, p); err == nil && fi.ModTime.Before(cutoff) {
				d.Remove(ctx, p)
			}
		}
		return nil
	})
}

// metaVersion is the newest meta.json version new objects may need.
func (s *Set) metaVersion() int {
	if s.opts.MetaVersion == nil {
		return objmeta.MetaVersion
	}
	return min(s.opts.MetaVersion(), objmeta.MetaVersion)
}

// recent reports whether path changed within staleTmp on any drive, so
// cleanup leaves it to the node that may still be writing it. A single
// node has no other writers: never.
func (s *Set) recent(ctx context.Context, path string) bool {
	return s.opts.Distributed && s.touchedSince(ctx, path, s.now().Add(-staleTmp))
}

// touchedSince reports whether path changed after cutoff on any drive.
func (s *Set) touchedSince(ctx context.Context, path string, cutoff time.Time) bool {
	var mu sync.Mutex
	found := false
	s.each(ctx, func(_ int, d drive.Drive) error {
		fi, err := d.Stat(ctx, path)
		if err == nil && fi.ModTime.After(cutoff) {
			mu.Lock()
			found = true
			mu.Unlock()
		}
		return err
	})
	return found
}

// Set is an erasure-coded storage.SetBackend.
type Set struct {
	inlineMax int64 // resolved Options.InlineMax (0: off)
	index     int
	drives    []drive.Drive
	opts      Options
	coders    sync.Map // "k+m" -> *ec.Coder

	mu      sync.RWMutex
	buckets map[string]*bucket

	locks [256]sync.Mutex

	upMu    sync.Mutex
	uploads map[string]*upload

	heal healState
}

type bucket struct {
	info storage.BucketInfo
	idx  *objmeta.Index

	cfgMu sync.RWMutex
	cfg   storage.BucketConfig

	// While ReloadAll builds a new bucket from the drives, the keys changed
	// in this one are recorded in dirty (and read again into the new one);
	// once it is replaced, changes also go to fwd.
	trackMu sync.Mutex
	dirty   map[string]struct{}
	fwd     *bucket
}

// put adds or replaces a key in the listing index.
func (b *bucket) put(e objmeta.Entry) {
	b.idx.Put(e)
	if f := b.track(e.Key); f != nil {
		f.put(e)
	}
}

// del removes a key from the listing index.
func (b *bucket) del(key string) {
	b.idx.Del(key)
	if f := b.track(key); f != nil {
		f.del(key)
	}
}

func (b *bucket) track(key string) *bucket {
	b.trackMu.Lock()
	defer b.trackMu.Unlock()
	if b.dirty != nil {
		b.dirty[key] = struct{}{}
	}
	return b.fwd
}

func (b *bucket) versioning() string {
	b.cfgMu.RLock()
	defer b.cfgMu.RUnlock()
	return b.cfg.Versioning
}

var _ storage.SetBackend = (*Set)(nil)

// Open opens the erasure set made of drives (already formatted by LoadPool).
func Open(ctx context.Context, index int, drives []drive.Drive, opts Options) (*Set, error) {
	n := len(drives)
	if n < 2 {
		return nil, fmt.Errorf("an erasure set needs at least 2 drives, got %d", n)
	}
	if opts.Parity < 1 || opts.Parity > n/2 {
		return nil, fmt.Errorf("parity EC:%d is invalid for a set of %d drives (1 to %d)", opts.Parity, n, n/2)
	}
	if opts.BlockSize <= 0 {
		opts.BlockSize = ec.BlockSize
	}
	if opts.Log == nil {
		opts.Log = slog.New(slog.DiscardHandler)
	}
	s := &Set{index: index, drives: drives, opts: opts, buckets: map[string]*bucket{}, uploads: map[string]*upload{},
		inlineMax: objmeta.InlineLimit(opts.InlineMax, n)}
	s.heal.init()
	s.cleanTmp(ctx)
	if err := s.loadBuckets(ctx); err != nil {
		return nil, err
	}
	if err := s.loadUploads(ctx); err != nil {
		return nil, err
	}
	return s, nil
}

// Drives returns the drives of the set in order.
func (s *Set) Drives() []drive.Drive { return s.drives }

// Parity returns the parity used for new objects.
func (s *Set) Parity() int { return s.opts.Parity }

func (s *Set) now() time.Time {
	if s.opts.Now != nil {
		return s.opts.Now().UTC()
	}
	return time.Now().UTC()
}

func (s *Set) coder(k, m int) (*ec.Coder, error) {
	key := fmt.Sprintf("%d+%d", k, m)
	if c, ok := s.coders.Load(key); ok {
		return c.(*ec.Coder), nil
	}
	c, err := ec.New(k, m)
	if err != nil {
		return nil, err
	}
	s.coders.Store(key, c)
	return c, nil
}

// quorums returns the read and write quorum for k+m.
func quorums(k, m int) (read, write int) {
	write = k
	if k == m {
		write = k + 1
	}
	return k, write
}

func (s *Set) writeQuorum() int {
	_, w := quorums(len(s.drives)-s.opts.Parity, s.opts.Parity)
	return w
}

func (s *Set) readQuorum() int {
	r, _ := quorums(len(s.drives)-s.opts.Parity, s.opts.Parity)
	return r
}

// ecFor returns the coding parameters of a new object. The shards are
// rotated by a hash of the key so parity is spread over all drives.
func (s *Set) ecFor(key string) objmeta.EC {
	n := len(s.drives)
	rot := int(crc32.ChecksumIEEE([]byte(key)) % uint32(n))
	dist := make([]int, n)
	for p := range dist {
		dist[p] = (p + rot) % n
	}
	h := ec.HashCRC32C
	if s.opts.SHA256 || s.metaVersion() < objmeta.MetaVersionHash {
		h = ec.HashSHA256
	}
	return objmeta.EC{K: n - s.opts.Parity, M: s.opts.Parity, BlockSize: int64(s.opts.BlockSize), Dist: dist, Hash: h.Name()}
}

// layoutOf returns the shard layout of a data file of size bytes coded
// with e.
func layoutOf(e objmeta.EC, size int64) (ec.Layout, error) {
	h, err := ec.ParseHash(e.Hash)
	if err != nil {
		return ec.Layout{}, fmt.Errorf("%w: %v", storage.ErrUnsupportedFormat, err)
	}
	return ec.Layout{Size: size, K: e.K, BlockSize: e.BlockSize, Hash: h}, nil
}

// each runs fn on every drive in parallel and returns the errors by position.
func (s *Set) each(ctx context.Context, fn func(p int, d drive.Drive) error) []error {
	errs := make([]error, len(s.drives))
	var wg sync.WaitGroup
	for p, d := range s.drives {
		wg.Add(1)
		go func(p int, d drive.Drive) {
			defer wg.Done()
			errs[p] = fn(p, d)
		}(p, d)
	}
	wg.Wait()
	return errs
}

func countNil(errs []error) int {
	n := 0
	for _, e := range errs {
		if e == nil {
			n++
		}
	}
	return n
}

func bucketDir(b string) string { return bucketsDir + "/" + bucketPrefix + b }

func objDir(b, key string) string {
	sum := sha256.Sum256([]byte(key))
	h := hex.EncodeToString(sum[:])
	return bucketDir(b) + "/objects/" + h[:2] + "/" + h
}

// lock serializes writers of a key (across nodes when a Locker is set).
func (s *Set) lock(ctx context.Context, b, key string) (func(), error) {
	if s.opts.Locker != nil {
		unlock, err := s.opts.Locker.Lock(ctx, s.Name()+"/"+b+"/"+key)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", storage.ErrWriteQuorum, err)
		}
		return unlock, nil
	}
	m := s.lockFor(b, key)
	m.Lock()
	return m.Unlock, nil
}

// Name identifies the set the same way on every node (Options.Name).
func (s *Set) Name() string {
	if s.opts.Name != "" {
		return s.opts.Name
	}
	return fmt.Sprintf("set%d", s.index)
}

func (s *Set) changed(bucket, key string) {
	if s.opts.OnChange != nil {
		s.opts.OnChange(bucket, key)
	}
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
	b, ok := s.buckets[name]
	s.mu.RUnlock()
	if ok {
		return b, nil
	}
	if s.opts.Distributed {
		// Another node may have created it.
		if b, err := s.loadBucket(context.Background(), name); err == nil && b != nil {
			return b, nil
		}
	}
	return nil, storage.ErrBucketNotFound
}

// loadBucket reads one bucket (and its index) from the drives and caches
// it; it returns nil when no quorum of drives has the bucket.
func (s *Set) loadBucket(ctx context.Context, name string) (*bucket, error) {
	v := s.vote(ctx, bucketDir(name)+"/bucket.json")
	if v.votes() < s.readQuorum() {
		return nil, nil
	}
	var bf bucketFile
	if err := json.Unmarshal(v.raw, &bf); err != nil {
		return nil, fmt.Errorf("parse bucket metadata of %s: %w", name, err)
	}
	b := &bucket{info: storage.BucketInfo{Name: bf.Name, Created: bf.Created}, idx: &objmeta.Index{}, cfg: bf.Config}
	es, err := s.scanObjects(ctx, bf.Name)
	if err != nil {
		return nil, err
	}
	b.idx.Load(es)
	s.mu.Lock()
	defer s.mu.Unlock()
	if cur, ok := s.buckets[name]; ok {
		return cur, nil
	}
	s.buckets[name] = b
	return b, nil
}

// ReloadBucket refreshes a bucket from the drives after another node
// created, deleted or reconfigured it.
func (s *Set) ReloadBucket(ctx context.Context, name string) {
	v := s.vote(ctx, bucketDir(name)+"/bucket.json")
	if v.votes() < s.readQuorum() {
		if v.missing > len(s.drives)-s.readQuorum() {
			s.mu.Lock()
			delete(s.buckets, name)
			s.mu.Unlock()
		}
		return
	}
	var bf bucketFile
	if json.Unmarshal(v.raw, &bf) != nil {
		return
	}
	s.mu.RLock()
	b, ok := s.buckets[name]
	s.mu.RUnlock()
	if !ok {
		_, _ = s.loadBucket(ctx, name)
		return
	}
	b.cfgMu.Lock()
	b.cfg = bf.Config
	b.cfgMu.Unlock()
}

// ReloadKey refreshes the listing index entry of a key.
func (s *Set) ReloadKey(ctx context.Context, bucketName, key string) {
	s.mu.RLock()
	b, ok := s.buckets[bucketName]
	s.mu.RUnlock()
	if !ok {
		return
	}
	m, err := s.readMetaEarly(ctx, bucketName, key)
	if err != nil {
		return
	}
	if len(m.Versions) == 0 {
		b.del(key)
	} else {
		b.put(objmeta.EntryOf(m))
	}
}

// ReloadAll rebuilds every cached bucket and index from the drives (after
// this node was cut off from its peers and may have missed changes).
// Writes that run meanwhile are not lost: the keys they change in the old
// buckets are read again into the new ones.
func (s *Set) ReloadAll(ctx context.Context) error {
	s.mu.RLock()
	old := make(map[string]*bucket, len(s.buckets))
	for n, b := range s.buckets {
		old[n] = b
	}
	s.mu.RUnlock()
	for _, b := range old {
		b.trackMu.Lock()
		b.dirty = map[string]struct{}{}
		b.trackMu.Unlock()
	}
	fresh := &Set{index: s.index, drives: s.drives, opts: s.opts, buckets: map[string]*bucket{}}
	fresh.heal.init()
	err := fresh.loadBuckets(ctx)
	if err == nil {
		s.mu.Lock()
		s.buckets = fresh.buckets
		s.mu.Unlock()
	}
	for name, b := range old {
		b.trackMu.Lock()
		keys := b.dirty
		b.dirty = nil
		if err == nil {
			b.fwd = fresh.buckets[name]
		}
		b.trackMu.Unlock()
		if err != nil {
			continue
		}
		for k := range keys {
			s.ReloadKey(ctx, name, k)
		}
	}
	return err
}

func (s *Set) partial(bucket, key string) {
	s.queue(bucket, key)
	if s.opts.OnPartial != nil {
		s.opts.OnPartial(bucket, key)
	}
}

// ---------------------------------------------------------------- quorum reads

// fileVote reads a small file from every drive and returns the content that
// at least readQuorum drives agree on. found reports drives that have the
// file (with any content); missing counts drives where it does not exist.
type fileVote struct {
	raw     []byte
	have    []bool // drive holds the winning content
	present []bool // drive holds some content
	raws    [][]byte
	errs    []error // per drive: nil, not found, or a drive error
	missing int
	failed  int
}

// online reports whether drive p answered (with the file or not found).
func (v fileVote) online(p int) bool { return v.errs[p] == nil || drive.IsNotFound(v.errs[p]) }

func (s *Set) vote(ctx context.Context, path string) fileVote {
	n := len(s.drives)
	v := fileVote{have: make([]bool, n), present: make([]bool, n), raws: make([][]byte, n)}
	errs := s.each(ctx, func(p int, d drive.Drive) error {
		raw, err := d.ReadFile(ctx, path)
		if err == nil {
			v.raws[p] = raw
		}
		return err
	})
	v.errs = errs
	// Group identical contents without copying them (a set has at most 16
	// drives, and the copies usually all agree): rep is the first drive of
	// each distinct content, count how many drives hold it.
	var rep, count []int
	for p, err := range errs {
		switch {
		case err == nil:
			v.present[p] = true
			g := 0
			for g < len(rep) && !bytes.Equal(v.raws[rep[g]], v.raws[p]) {
				g++
			}
			if g == len(rep) {
				rep, count = append(rep, p), append(count, 0)
			}
			count[g]++
		case drive.IsNotFound(err):
			v.missing++
		default:
			v.failed++
		}
	}
	best := -1
	for g := range rep {
		if best < 0 || count[g] > count[best] || count[g] == count[best] && bytes.Compare(v.raws[rep[g]], v.raws[rep[best]]) > 0 {
			best = g
		}
	}
	if best >= 0 {
		v.raw = v.raws[rep[best]]
		for p := range v.raws {
			v.have[p] = v.present[p] && bytes.Equal(v.raws[p], v.raw)
		}
	}
	return v
}

func (v fileVote) votes() int {
	n := 0
	for _, h := range v.have {
		if h {
			n++
		}
	}
	return n
}

// metaState is the resolved metadata of a key.
type metaState struct {
	m    *objmeta.Meta
	vote fileVote
}

// readMeta resolves the metadata of a key. A key that no quorum of drives
// holds is reported as not found (empty meta); disagreeing drives without a
// quorum yield ErrReadQuorum.
func (s *Set) readMeta(ctx context.Context, bucketName, key string) (metaState, error) {
	dir := objDir(bucketName, key)
	v := s.vote(ctx, dir+"/"+metaFile)
	n := len(s.drives)
	rq := s.readQuorum()
	if v.votes() >= rq {
		m, err := objmeta.Parse(v.raw, dir)
		if err != nil {
			return metaState{}, err
		}
		if v.votes() < n {
			s.partial(bucketName, key)
		}
		return metaState{m: m, vote: v}, nil
	}
	if n-v.missing < rq {
		if v.missing < n {
			s.partial(bucketName, key)
		}
		return metaState{m: &objmeta.Meta{V: objmeta.MetaVersion, Key: key}, vote: v}, nil
	}
	return metaState{}, storage.ErrReadQuorum
}

// readMetaEarly resolves the metadata of a key for a reader (no write
// follows): it answers as soon as the full vote of readMeta is decided,
// without waiting for the slowest drives, and returns the same result. The
// remaining reads finish in the background and queue the key for healing
// when the drives disagree, as readMeta does.
func (s *Set) readMetaEarly(ctx context.Context, bucketName, key string) (*objmeta.Meta, error) {
	dir := objDir(bucketName, key)
	n := len(s.drives)
	rq := s.readQuorum()
	type answer struct {
		p   int
		raw []byte
		err error
	}
	answers := make(chan answer, n)
	// The reads outlive a cancelled request: their results still tell
	// whether the key needs healing.
	rctx := context.WithoutCancel(ctx)
	for p, d := range s.drives {
		go func(p int, d drive.Drive) {
			raw, err := d.ReadFile(rctx, dir+"/"+metaFile)
			answers <- answer{p, raw, err}
		}(p, d)
	}
	type outcome struct {
		raw []byte // the winning content; nil: no quorum holds the key
		err error
	}
	decided := make(chan outcome, 1)
	go func() {
		var reps [][]byte // distinct contents
		var count []int
		missing, failed, answered := 0, 0, 0
		sent := false
		decide := func(o outcome) {
			if !sent {
				sent = true
				decided <- o
			}
		}
		for answered < n {
			a := <-answers
			answered++
			switch {
			case a.err == nil:
				g := 0
				for g < len(reps) && !bytes.Equal(reps[g], a.raw) {
					g++
				}
				if g == len(reps) {
					reps, count = append(reps, a.raw), append(count, 0)
				}
				count[g]++
			case drive.IsNotFound(a.err):
				missing++
			default:
				failed++
			}
			if sent {
				continue
			}
			pending := n - answered
			best, other := -1, 0
			for g := range reps {
				if best < 0 || count[g] > count[best] {
					if best >= 0 {
						other = max(other, count[best])
					}
					best = g
				} else {
					other = max(other, count[g])
				}
			}
			switch {
			case best >= 0 && count[best] >= rq && count[best] > other+pending:
				// No other content can reach (or tie) it: the full vote
				// picks it.
				decide(outcome{raw: reps[best]})
			case n-missing < rq:
				// No content can reach a quorum any more.
				decide(outcome{})
			}
		}
		if !sent {
			// A tie: the full vote's rule (the greater content wins).
			best := -1
			for g := range reps {
				if best < 0 || count[g] > count[best] || count[g] == count[best] && bytes.Compare(reps[g], reps[best]) > 0 {
					best = g
				}
			}
			if best < 0 || count[best] < rq {
				decide(outcome{err: storage.ErrReadQuorum})
				return
			}
			decide(outcome{raw: reps[best]})
		}
		// Every drive answered: queue the key for healing when they do not
		// all hold the same metadata (readMeta's rule).
		agree := len(reps) == 1 && count[0] == n
		if !agree && missing < n {
			s.partial(bucketName, key)
		}
	}()
	select {
	case o := <-decided:
		if o.err != nil {
			return nil, o.err
		}
		if o.raw == nil {
			return &objmeta.Meta{V: objmeta.MetaVersion, Key: key}, nil
		}
		return objmeta.Parse(o.raw, dir)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// writeMeta stores m on every drive (removing the object directory when no
// versions remain) after running pre on each drive, and returns per-drive
// errors. pre may be nil.
func (s *Set) writeMeta(ctx context.Context, bucketName string, m *objmeta.Meta, pre func(p int, d drive.Drive) error) ([]error, []byte, error) {
	dir := objDir(bucketName, m.Key)
	if len(m.Versions) == 0 {
		errs := s.each(ctx, func(p int, d drive.Drive) error {
			if pre != nil {
				if err := pre(p, d); err != nil {
					return err
				}
			}
			return d.Remove(ctx, dir)
		})
		return errs, nil, nil
	}
	raw, err := objmeta.Marshal(m)
	if err != nil {
		return nil, nil, err
	}
	errs := s.each(ctx, func(p int, d drive.Drive) error {
		if pre != nil {
			if err := pre(p, d); err != nil {
				return err
			}
		}
		return d.WriteFile(ctx, dir+"/"+metaFile, raw)
	})
	return errs, raw, nil
}

// restoreMeta puts back the previous metadata on the drives listed in ok.
func (s *Set) restoreMeta(ctx context.Context, bucketName, key string, prev fileVote, ok []error) {
	dir := objDir(bucketName, key)
	for p, err := range ok {
		if err != nil {
			continue
		}
		d := s.drives[p]
		if prev.present[p] {
			_ = d.WriteFile(ctx, dir+"/"+metaFile, prev.raws[p])
		} else {
			_ = d.Remove(ctx, dir+"/"+metaFile)
		}
	}
}

// ---------------------------------------------------------------- buckets

type bucketFile struct {
	V       int                  `json:"v"`
	Name    string               `json:"name"`
	Created time.Time            `json:"created"`
	Config  storage.BucketConfig `json:"config"`
}

func (s *Set) loadBuckets(ctx context.Context) error {
	var mu sync.Mutex
	names := map[string]bool{}
	s.each(ctx, func(_ int, d drive.Drive) error {
		ents, err := d.List(ctx, bucketsDir)
		if err != nil {
			return err
		}
		mu.Lock()
		defer mu.Unlock()
		for _, e := range ents {
			if e.Dir && strings.HasPrefix(e.Name, bucketPrefix) {
				names[strings.TrimPrefix(e.Name, bucketPrefix)] = true
			}
		}
		return nil
	})
	rq := s.readQuorum()
	for name := range names {
		v := s.vote(ctx, bucketDir(name)+"/bucket.json")
		if v.votes() < rq {
			present := 0
			for _, p := range v.present {
				if p {
					present++
				}
			}
			if present < rq {
				s.opts.Log.Warn("bucket exists on too few drives; ignoring it until healed", "bucket", name, "drives", present)
				continue
			}
		}
		var bf bucketFile
		if err := json.Unmarshal(v.raw, &bf); err != nil {
			return fmt.Errorf("parse bucket metadata of %s: %w", name, err)
		}
		if bf.V > bucketVersion {
			return fmt.Errorf("%w: bucket %s uses version %d", storage.ErrUnsupportedFormat, bf.Name, bf.V)
		}
		b := &bucket{info: storage.BucketInfo{Name: bf.Name, Created: bf.Created}, idx: &objmeta.Index{}, cfg: bf.Config}
		es, err := s.scanObjects(ctx, bf.Name)
		if err != nil {
			return err
		}
		b.idx.Load(es)
		s.buckets[bf.Name] = b
	}
	return nil
}

// scanObjects rebuilds the index of a bucket from the metadata on the drives.
func (s *Set) scanObjects(ctx context.Context, name string) ([]objmeta.Entry, error) {
	root := bucketDir(name) + "/objects"
	var mu sync.Mutex
	dirs := map[string]bool{}
	s.each(ctx, func(_ int, d drive.Drive) error {
		shards, err := d.List(ctx, root)
		if err != nil {
			return err
		}
		for _, sh := range shards {
			if !sh.Dir {
				continue
			}
			objs, err := d.List(ctx, root+"/"+sh.Name)
			if err != nil {
				continue
			}
			mu.Lock()
			for _, o := range objs {
				if o.Dir {
					dirs[sh.Name+"/"+o.Name] = true
				}
			}
			mu.Unlock()
		}
		return nil
	})
	rq := s.readQuorum()
	var es []objmeta.Entry
	for rel := range dirs {
		dir := root + "/" + rel
		v := s.vote(ctx, dir+"/"+metaFile)
		if v.votes() < rq {
			continue // partial write or delete; healing resolves it
		}
		m, err := objmeta.Parse(v.raw, dir)
		if err != nil {
			return nil, err
		}
		if len(m.Versions) == 0 {
			continue
		}
		if v.votes() < len(s.drives) {
			s.partial(name, m.Key)
		}
		es = append(es, objmeta.EntryOf(m))
	}
	return es, nil
}

func (s *Set) writeBucketFile(ctx context.Context, b *bucket) error {
	b.cfgMu.RLock()
	raw, err := json.Marshal(bucketFile{V: bucketVersion, Name: b.info.Name, Created: b.info.Created, Config: b.cfg})
	b.cfgMu.RUnlock()
	if err != nil {
		return err
	}
	errs := s.each(ctx, func(_ int, d drive.Drive) error {
		return d.WriteFile(ctx, bucketDir(b.info.Name)+"/bucket.json", raw)
	})
	if countNil(errs) < s.writeQuorum() {
		return storage.ErrWriteQuorum
	}
	return nil
}

func (s *Set) MakeBucket(ctx context.Context, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.buckets[name]; ok {
		return storage.ErrBucketExists
	}
	b := &bucket{info: storage.BucketInfo{Name: name, Created: s.now()}, idx: &objmeta.Index{}}
	if err := s.writeBucketFile(ctx, b); err != nil {
		s.each(ctx, func(_ int, d drive.Drive) error { return d.Remove(ctx, bucketDir(name)) })
		return err
	}
	s.buckets[name] = b
	defer s.changed(name, "")
	return nil
}

func (s *Set) DeleteBucket(ctx context.Context, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.buckets[name]
	if !ok {
		return storage.ErrBucketNotFound
	}
	if b.idx.Len() > 0 {
		return storage.ErrBucketNotEmpty
	}
	s.upMu.Lock()
	for id, u := range s.uploads {
		if u.Bucket == name {
			s.each(ctx, func(_ int, d drive.Drive) error { return d.Remove(ctx, mpDir+"/"+id) })
			delete(s.uploads, id)
		}
	}
	s.upMu.Unlock()
	// Rename first so a half-deleted bucket is never visible after a crash.
	trash := tmpDir + "/rb-" + topology.NewID()
	errs := s.each(ctx, func(_ int, d drive.Drive) error {
		if err := d.Rename(ctx, bucketDir(name), trash); err != nil && !drive.IsNotFound(err) {
			return err
		}
		return d.Remove(ctx, trash)
	})
	if countNil(errs) < s.writeQuorum() {
		return storage.ErrWriteQuorum
	}
	delete(s.buckets, name)
	defer s.changed(name, "")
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
	return b.idx.Len() == 0, nil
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

func (s *Set) PutBucketConfig(ctx context.Context, name string, cfg storage.BucketConfig) error {
	b, err := s.getBucket(name)
	if err != nil {
		return err
	}
	b.cfgMu.Lock()
	old := b.cfg
	b.cfg = cfg
	b.cfgMu.Unlock()
	if err := s.writeBucketFile(ctx, b); err != nil {
		b.cfgMu.Lock()
		b.cfg = old
		b.cfgMu.Unlock()
		return err
	}
	s.changed(name, "")
	return nil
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

// DriveStatus describes one drive of the set.
type DriveStatus struct {
	Set      int    `json:"set"`
	Index    int    `json:"index"`
	Endpoint string `json:"endpoint"`
	Online   bool   `json:"online"`
	Total    uint64 `json:"total"`
	Free     uint64 `json:"free"`
	Error    string `json:"error,omitempty"`
}

// DriveStatus reports the health of every drive.
func (s *Set) DriveStatus(ctx context.Context) []DriveStatus {
	out := make([]DriveStatus, len(s.drives))
	s.each(ctx, func(p int, d drive.Drive) error {
		ds := DriveStatus{Set: s.index, Index: p, Endpoint: d.String()}
		info, err := d.Info(ctx)
		if err == nil {
			// A drive is online when it answers and its format is readable.
			if _, err = d.Stat(ctx, formatPath); err == nil {
				ds.Online, ds.Total, ds.Free = true, info.Total, info.Free
			}
		}
		if err != nil {
			ds.Error = err.Error()
		}
		out[p] = ds
		return nil
	})
	return out
}
