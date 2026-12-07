// SPDX-License-Identifier: MIT OR Apache-2.0

package kindex

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/paps-jp/pinion/internal/storage/objmeta"
)

// ErrNoIndex is returned by Open when the directory holds no index yet
// (build one with Build).
var ErrNoIndex = errors.New("kindex: no index")

// Options configures an index.
type Options struct {
	// Fsync syncs the WAL after every change and run files before use.
	Fsync bool
	// FlushEntries is the number of changed keys kept in memory before
	// they are written to a run (default 250000).
	FlushEntries int
	// FanIn is the number of runs of a similar size merged together
	// (default 4).
	FanIn int
	// Load reads the current listing entry of key from the source of truth
	// (meta.json); ok is false when the key has no metadata. Used to
	// recover the keys named by the WAL.
	Load func(key string) (e objmeta.Entry, ok bool, err error)
	Log  *slog.Logger
	// MetaLog lets writers log their new metadata (LogMeta, LogGone,
	// LogSum) so that meta.json needs no fsync of its own: segments use
	// the meta log format and are checkpointed with Durable. Every ticket
	// must then be ended by Put, Del or Abort. See metalog.go.
	MetaLog bool
	// Durable makes every change of the file system durable (syncfs).
	// Needed with MetaLog, and to replay a meta log left by a crash.
	Durable func() error
	// ReadMeta returns the current meta.json of key (nil when there is
	// none); ApplyMeta writes it (raw nil: removes the key's metadata).
	// Open uses them to replay a meta log.
	ReadMeta  func(key string) ([]byte, error)
	ApplyMeta func(key string, raw []byte) error
	// Pack turns the index into a pack index (pack.go): the log keeps the
	// meta.json of small keys (LogPack) and its segments stay until the
	// garbage collector reclaims them. The change is one-way; an index
	// that is a pack index already opens as one without it.
	Pack bool
	// Entry returns the listing entry of a meta.json kept in the log; ok
	// is false when it describes no key (pack index).
	Entry func(key string, raw []byte) (e objmeta.Entry, ok bool, err error)
	// GCRate bounds the bytes per second the garbage collector of a pack
	// index reads (default 16 MiB/s).
	GCRate int64
}

// Index is the on-disk key index of one bucket. It is safe for concurrent
// use; changes of one key must be serialized by the caller (the key lock).
type Index struct {
	dir string
	o   Options

	mu       sync.RWMutex
	active   *memtable
	frozen   *memtable
	runs     []*run // oldest first
	nextSeq  uint64
	walSeq   uint64
	walOpen  bool // the WAL accepts records (false once closed)
	walMu    sync.Mutex
	walN     uint64   // records written (walMu)
	dirty    []uint64 // segments with records written since the last sync (walMu)
	syncMu   sync.Mutex
	synced   uint64 // records known to be on disk (syncMu)
	keys     int64  // keys with an entry (whiteouts and delete markers included)
	objects  int64  // latest versions that are not delete markers
	bytes    int64
	frozenAt manifest // counters when the frozen memtable was frozen
	saved    manifest // counters of the last manifest written
	// frozenSeg is the first WAL segment not covered by the frozen
	// memtable (the older ones are dropped once it is flushed).
	frozenSeg uint64

	// Meta log (metalog.go).
	open     map[uint64]int  // tickets not yet ended, per segment (walMu)
	walCond  *sync.Cond      // broadcast when a segment's tickets end (walMu)
	payload  map[uint64]bool // meta log segments not yet checkpointed (walMu)
	rewrite  []uint64        // checkpointed segments to rewrite as key records (walMu)
	walBytes int64           // bytes in the current segment (walMu)
	ckMu     sync.Mutex      // serializes checkpoints and segment removal
	stop     chan struct{}
	kick     chan struct{}

	// Pack index (pack.go).
	pack       bool
	lsn        atomic.Uint64 // the last LSN assigned (assigned under walMu)
	walFrom    uint64        // first segment the runs do not cover (mu)
	replayFrom position      // first record whose file changes may not be durable (mu)
	syncNeeded bool          // records since the last checkpoint change files (walMu)
	segMu      sync.Mutex
	segs       map[uint64]*segStat // per segment on disk (segMu)
	gcKick     chan struct{}
	gcMu       sync.Mutex // one collection at a time

	bg         sync.WaitGroup
	compacting bool
	bgErr      error
	closed     bool
}

type manifest struct {
	Version int      `json:"version"`
	Runs    []uint64 `json:"runs"` // oldest first
	Next    uint64   `json:"next"`
	Keys    int64    `json:"keys"`
	Objects int64    `json:"objects"`
	Bytes   int64    `json:"bytes"`
	// Version 2 (pack index): the first segment the runs do not cover, the
	// first record whose file changes may not be durable, the last LSN
	// assigned, and per segment the lowest LSN and the bytes of live pack
	// records (when the runs were written).
	WALFrom    uint64    `json:"walFrom,omitempty"`
	ReplayFrom *position `json:"replayFrom,omitempty"`
	LSN        uint64    `json:"lsn,omitempty"`
	Segs       []segInfo `json:"segs,omitempty"`
}

// readManifest reads the manifest of dir.
func readManifest(dir string) (manifest, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if errors.Is(err, os.ErrNotExist) {
		return manifest{}, ErrNoIndex
	}
	if err != nil {
		return manifest{}, err
	}
	var m manifest
	if err := json.Unmarshal(raw, &m); err != nil || (m.Version != 1 && m.Version != 2) ||
		(m.Version == 2 && m.ReplayFrom == nil) {
		return manifest{}, fmt.Errorf("%w: manifest.json", ErrCorrupt)
	}
	return m, nil
}

func (o *Options) defaults() {
	if o.FlushEntries <= 0 {
		o.FlushEntries = 250000
	}
	if o.FanIn < 2 {
		o.FanIn = 4
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.GCRate == 0 {
		o.GCRate = 16 << 20
	}
}

func runPath(dir string, seq uint64) string {
	return filepath.Join(dir, fmt.Sprintf("run-%08d.idx", seq))
}
func walPath(dir string, seq uint64) string {
	return filepath.Join(dir, fmt.Sprintf("wal-%08d.log", seq))
}

func seqOf(name, prefix, suffix string) (uint64, bool) {
	if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, suffix) {
		return 0, false
	}
	n, err := strconv.ParseUint(strings.TrimSuffix(strings.TrimPrefix(name, prefix), suffix), 10, 64)
	return n, err == nil
}

// Exists reports whether dir holds an index.
func Exists(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, "manifest.json"))
	return err == nil
}

// Build writes a new index of the given entries (any order) to dir,
// replacing anything there, and opens it.
//
// With Options.Pack the log stays (it holds the metadata of the pack keys):
// es are the keys whose meta.json is a file, and the pack keys come from
// the log (BuildPack).
func Build(dir string, es []objmeta.Entry, o Options) (*Index, error) {
	o.defaults()
	if o.Pack {
		return BuildPack(dir, o, func(add func(objmeta.Entry) error) error {
			for _, e := range es {
				if err := add(e); err != nil {
					return err
				}
			}
			return nil
		})
	}
	if err := os.RemoveAll(dir); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	sort.Slice(es, func(i, j int) bool { return es[i].Key < es[j].Key })
	m := manifest{Version: 1, Next: 2}
	if len(es) > 0 {
		i := 0
		if _, err := writeRun(runPath(dir, 1), runVersion1, len(es), o.Fsync, func() (entry, bool, error) {
			if i == len(es) {
				return entry{}, false, nil
			}
			e := es[i]
			i++
			return entry{Entry: e}, true, nil
		}); err != nil {
			return nil, err
		}
		m.Runs = []uint64{1}
	}
	for _, e := range es {
		m.Keys++
		if !e.Deleted {
			m.Objects++
			m.Bytes += e.Size
		}
	}
	if err := writeManifest(dir, m, o.Fsync); err != nil {
		return nil, err
	}
	return Open(dir, o)
}

func writeManifest(dir string, m manifest, fsync bool) error {
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, "manifest.json.tmp")
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := f.Write(raw); err != nil {
		f.Close()
		return err
	}
	if fsync {
		if err := f.Sync(); err != nil {
			f.Close()
			return err
		}
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, "manifest.json"))
}

// Open opens the index in dir and recovers the changes named by its WAL.
// With Options.Pack an index that is not a pack index yet becomes one.
func Open(dir string, o Options) (*Index, error) {
	o.defaults()
	m, err := readManifest(dir)
	switch {
	case err != nil && o.Pack:
		// Not openV1: it would read the pack segments as a WAL.
		return nil, err
	case err == nil && m.Version == 2:
		return openPack(dir, o, m)
	case err == nil && o.Pack:
		if err := convertToPack(dir, o); err != nil {
			return nil, err
		}
		if m, err = readManifest(dir); err != nil {
			return nil, err
		}
		return openPack(dir, o, m)
	}
	return openV1(dir, o)
}

// openV1 opens an index that is not a pack index.
func openV1(dir string, o Options) (*Index, error) {
	// The meta log first: what it holds may be missing from meta.json,
	// and everything below (and a rebuild) reads meta.json. An index that
	// runs the meta log keeps the replayed segments until its checkpoint
	// has synced the file system (pending), so opening does not wait for a
	// sync.
	deferSync := o.MetaLog && o.Durable != nil
	n, pending, err := replay(dir, o, deferSync)
	if err != nil {
		return nil, err
	}
	if n > 0 {
		o.Log.Info("metadata replayed from the WAL", "dir", dir, "keys", n)
	}
	m, err := readManifest(dir)
	if err != nil {
		return nil, err
	}
	if m.Version != 1 {
		return nil, fmt.Errorf("%w: manifest.json", ErrCorrupt)
	}
	x := &Index{dir: dir, o: o, active: &memtable{}, nextSeq: m.Next,
		keys: m.Keys, objects: m.Objects, bytes: m.Bytes, saved: m,
		open: map[uint64]int{}, payload: map[uint64]bool{},
		stop: make(chan struct{}), kick: make(chan struct{}, 1)}
	x.walCond = sync.NewCond(&x.walMu)
	live := map[uint64]bool{}
	for _, seq := range m.Runs {
		r, err := openRun(runPath(dir, seq), seq)
		if err != nil {
			x.closeRuns()
			return nil, err
		}
		x.runs = append(x.runs, r)
		live[seq] = true
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		x.closeRuns()
		return nil, err
	}
	var wals []uint64
	for _, e := range ents {
		name := e.Name()
		if seq, ok := seqOf(name, "run-", ".idx"); ok && !live[seq] {
			os.Remove(filepath.Join(dir, name)) // left by an interrupted flush or compaction
		} else if strings.HasSuffix(name, ".tmp") {
			os.Remove(filepath.Join(dir, name))
		} else if seq, ok := seqOf(name, "wal-", ".log"); ok {
			wals = append(wals, seq)
		}
		if seq, ok := seqOf(name, "wal-", ".log"); ok && seq >= x.nextSeq {
			x.nextSeq = seq + 1
		}
	}
	sort.Slice(wals, func(i, j int) bool { return wals[i] < wals[j] })
	// Recover: every key a WAL names is re-read from meta.json.
	keys := map[string]bool{}
	for _, seq := range wals {
		if _, err := readSegment(walPath(dir, seq), func(_ byte, k string, _ []byte) { keys[k] = true }); err != nil {
			x.closeRuns()
			return nil, err
		}
	}
	if len(keys) > 0 {
		if o.Load == nil {
			x.closeRuns()
			return nil, errors.New("kindex: recovery needs Options.Load")
		}
		ks := make([]string, 0, len(keys))
		for k := range keys {
			ks = append(ks, k)
		}
		sort.Strings(ks)
		for _, k := range ks {
			e, ok, err := o.Load(k)
			if err != nil {
				x.closeRuns()
				return nil, fmt.Errorf("kindex: recover %q: %w", k, err)
			}
			if ok {
				e.Key = k
				err = x.apply(entry{Entry: e})
			} else {
				err = x.apply(entry{Entry: objmeta.Entry{Key: k}, tomb: true})
			}
			if err != nil {
				x.closeRuns()
				return nil, err
			}
		}
		o.Log.Info("index recovered", "dir", dir, "keys", len(ks))
	}
	if err := x.openWAL(); err != nil {
		x.closeRuns()
		return nil, err
	}
	if len(pending) > 0 {
		// Replayed metadata is not synced yet: its segments stay, marked
		// for the checkpoint, and the recovered changes stay in the active
		// memtable; the flush that freezes it deletes the segments once
		// the sync is done (flushFrozen, makeDurable).
		for _, seq := range pending {
			x.payload[seq] = true
		}
	} else {
		if x.active.len() > 0 {
			// Persist the recovered changes; the old WAL segments go with it.
			x.freezeLocked()
			if err := x.flushFrozen(time.Time{}); err != nil {
				x.Close()
				return nil, err
			}
		}
		for _, seq := range wals {
			if seq < x.walSeq {
				os.Remove(walPath(dir, seq))
			}
		}
	}
	if o.MetaLog {
		x.bg.Add(1)
		go x.checkpointer()
	}
	return x, nil
}

// ---------------------------------------------------------------- WAL

// openWAL starts a new WAL segment (a meta log segment with
// Options.MetaLog). Segments are opened per record, so no file handle
// stays open between changes.
func (x *Index) openWAL() error {
	seq := x.nextSeq
	f, err := os.OpenFile(walPath(x.dir, seq), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	x.walBytes = 0
	switch {
	case x.pack:
		_, err = f.WriteString(packMagic)
		x.walBytes = int64(len(packMagic))
	case x.o.MetaLog:
		_, err = f.WriteString(walMagic)
		x.walBytes = int64(len(walMagic))
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && x.o.Fsync && (x.pack || x.o.MetaLog) {
		// The segment's records are what makes a change durable: its
		// name must survive a crash with them.
		err = syncDir(x.dir)
	}
	if err != nil {
		return err
	}
	x.walSeq, x.walOpen = seq, true
	x.nextSeq++
	if x.pack {
		// The records written from now on get higher LSNs; a copy with a
		// lower one lowers min when it dies (moveLive).
		x.segMu.Lock()
		x.segs[seq] = &segStat{min: x.lsn.Load()}
		x.segMu.Unlock()
	}
	return nil
}

// Ticket names the WAL record of a change: its segment and contents.
type Ticket struct {
	seg     uint64
	body    []byte
	pos     loc    // the record (pack index)
	lsn     uint64 // its LSN (pack index)
	open    bool   // counted in Index.open until Put, Del or Abort
	openKey uint64 // its key in Index.open: the segment, or the LSN in a pack index
}

// Log records that key is about to change. Call it before writing the
// key's metadata, then Put or Del with the ticket. With Options.Fsync it
// returns once the record is on disk; concurrent callers share one fsync
// (group commit), so the WAL does not serialize the writers of a bucket.
func (x *Index) Log(key string) (Ticket, error) {
	return x.log(recBody(recKey, key, nil))
}

// log appends a record and waits for the group commit.
func (x *Index) log(body []byte) (Ticket, error) {
	x.walMu.Lock()
	pos, lsn, err := x.appendLocked(body, false)
	n := x.walN
	t := Ticket{seg: pos.seg, body: body, pos: pos, lsn: lsn}
	if err == nil && x.ticketOpens(body[0]) {
		// The writer changes a file after this record: a checkpoint waits
		// for it before the file system sync.
		t.open, t.openKey = true, pos.seg
		if x.pack {
			t.openKey = lsn
		}
		x.open[t.openKey]++
	}
	x.walMu.Unlock()
	if err != nil {
		return Ticket{}, err
	}
	if x.o.Fsync {
		if err := x.syncWAL(n); err != nil {
			x.walMu.Lock()
			x.releaseLocked(t)
			x.walMu.Unlock()
			return Ticket{}, err
		}
	}
	return t, nil
}

// ticketOpens reports whether a record of kind is followed by a file change
// that a checkpoint must wait for.
func (x *Index) ticketOpens(kind byte) bool {
	if x.pack {
		// With or without the meta log: the writer of a pack index logs
		// every file change (F, R, G) and syncs the file itself when the
		// meta log is off.
		return kind == recMeta || kind == recSum || kind == recGone
	}
	return x.o.MetaLog
}

// appendLocked appends a record to the current segment and returns where it
// lies and, in a pack index, its new LSN. syncNow syncs it before returning
// (used with walMu held, where syncWAL cannot run); otherwise the caller
// waits for syncWAL.
func (x *Index) appendLocked(body []byte, syncNow bool) (loc, uint64, error) {
	return x.writeLocked(body, 0, syncNow)
}

// writeLocked is appendLocked; a pack record keeps lsn when it is not 0 (a
// record the garbage collector copies).
func (x *Index) writeLocked(body []byte, lsn uint64, syncNow bool) (loc, uint64, error) {
	if !x.walOpen {
		return loc{}, 0, errors.New("kindex: index is closed")
	}
	var rec []byte
	if x.pack {
		if lsn == 0 {
			lsn = x.lsn.Add(1)
		}
		rec = packFrame(body, lsn)
	} else {
		rec = frame(body, x.o.MetaLog)
	}
	f, err := os.OpenFile(walPath(x.dir, x.walSeq), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return loc{}, 0, err
	}
	_, err = f.Write(rec)
	if err != nil {
		// A torn record would end the segment for recovery, hiding the
		// records after it.
		f.Truncate(x.walBytes)
	}
	if err == nil && syncNow && x.o.Fsync {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return loc{}, 0, err
	}
	at := loc{seg: x.walSeq, off: uint32(x.walBytes), n: uint32(len(rec))}
	x.walN++
	x.walBytes += int64(len(rec))
	switch {
	case x.pack:
		if k := body[0]; k == recMeta || k == recSum || k == recGone {
			x.syncNeeded = true
		}
	case x.o.MetaLog:
		x.payload[x.walSeq] = true
	}
	if (x.pack || x.o.MetaLog) && x.walBytes > checkpointBytes {
		select {
		case x.kick <- struct{}{}:
		default:
		}
	}
	if !syncNow && x.o.Fsync && (len(x.dirty) == 0 || x.dirty[len(x.dirty)-1] != x.walSeq) {
		x.dirty = append(x.dirty, x.walSeq)
	}
	return at, lsn, nil
}

// walSyncs counts the WAL fsyncs of syncWAL (tests).
var walSyncs atomic.Int64

// syncWAL returns once the first n records are on disk. One caller syncs
// the segments written since the last sync while the others wait for it;
// a caller whose record a finished sync covered returns at once.
func (x *Index) syncWAL(n uint64) error {
	x.syncMu.Lock()
	defer x.syncMu.Unlock()
	if x.synced >= n {
		return nil
	}
	x.walMu.Lock()
	upto, segs := x.walN, x.dirty
	x.dirty = nil
	x.walMu.Unlock()
	for i, seq := range segs {
		if err := syncFile(walPath(x.dir, seq)); err != nil {
			x.walMu.Lock()
			x.dirty = append(append([]uint64(nil), segs[i:]...), x.dirty...)
			x.walMu.Unlock()
			return err
		}
	}
	walSyncs.Add(1)
	x.synced = upto
	return nil
}

// syncFile fsyncs the file at path. A segment that is gone was flushed to a
// run (written to disk before the segment is removed).
func syncFile(path string) error {
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	err = f.Sync()
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// ---------------------------------------------------------------- reads

// lookup finds the newest entry of key (tombstones included).
func (x *Index) lookup(key string) (entry, bool, error) {
	x.mu.RLock()
	act, fro := x.active, x.frozen
	runs := x.snapshotRunsLocked()
	x.mu.RUnlock()
	defer releaseAll(runs)
	if e, ok := act.get(key); ok {
		return e, true, nil
	}
	if fro != nil {
		if e, ok := fro.get(key); ok {
			return e, true, nil
		}
	}
	for i := len(runs) - 1; i >= 0; i-- {
		e, ok, err := runs[i].get(key)
		if err != nil {
			return entry{}, false, err
		}
		if ok {
			return e, true, nil
		}
	}
	return entry{}, false, nil
}

func (x *Index) snapshotRunsLocked() []*run {
	out := append([]*run(nil), x.runs...)
	for _, r := range out {
		r.acquire()
	}
	return out
}

func releaseAll(rs []*run) {
	for _, r := range rs {
		r.release()
	}
}

// Get returns the entry of key (whiteouts included).
func (x *Index) Get(key string) (objmeta.Entry, bool, error) {
	e, ok, err := x.lookup(key)
	if err != nil || !ok || e.tomb {
		return objmeta.Entry{}, false, err
	}
	return e.Entry, true, nil
}

// List returns up to limit entries with prefix whose key is > after,
// without whiteouts, and without delete markers unless includeDeleted.
func (x *Index) List(prefix, after string, limit int, includeDeleted bool) ([]objmeta.Entry, error) {
	return x.list(prefix, after, limit, func(e entry) bool {
		return !e.Whiteout && (includeDeleted || !e.Deleted)
	})
}

// ListAll is List with delete markers and whiteouts included.
func (x *Index) ListAll(prefix, after string, limit int) ([]objmeta.Entry, error) {
	return x.list(prefix, after, limit, func(entry) bool { return true })
}

// source is one input of a merge, newest first.
type source interface {
	ok() bool
	cur() entry
	next()
}

func (x *Index) list(prefix, after string, limit int, keep func(entry) bool) ([]objmeta.Entry, error) {
	from, strict := after, true
	if prefix > after {
		from, strict = prefix, false
	}
	x.mu.RLock()
	srcs := []source{x.active.iter(from, strict)}
	if x.frozen != nil {
		srcs = append(srcs, x.frozen.iter(from, strict))
	}
	runs := x.snapshotRunsLocked()
	x.mu.RUnlock()
	defer releaseAll(runs)
	var its []*runIter
	for i := len(runs) - 1; i >= 0; i-- {
		it := runs[i].iter(from, strict)
		if it.failed() != nil {
			return nil, it.failed()
		}
		its = append(its, it)
		srcs = append(srcs, it)
	}
	var out []objmeta.Entry
	for limit <= 0 || len(out) < limit {
		best := -1
		for i, s := range srcs {
			if s.ok() && (best < 0 || s.cur().Key < srcs[best].cur().Key) {
				best = i
			}
		}
		for _, it := range its {
			if err := it.failed(); err != nil {
				return nil, err
			}
		}
		if best < 0 {
			break
		}
		e := srcs[best].cur()
		for _, s := range srcs {
			for s.ok() && s.cur().Key == e.Key {
				s.next()
			}
		}
		if !strings.HasPrefix(e.Key, prefix) {
			if e.Key > prefix {
				break
			}
			continue
		}
		if e.tomb || !keep(e) {
			continue
		}
		out = append(out, e.Entry)
	}
	return out, nil
}

// Len returns the number of keys (whiteouts and delete markers included).
func (x *Index) Len() int {
	x.mu.RLock()
	defer x.mu.RUnlock()
	return int(x.keys)
}

// Usage sums the latest versions that are not delete markers.
func (x *Index) Usage() (objects, bytes int64) {
	x.mu.RLock()
	defer x.mu.RUnlock()
	return x.objects, x.bytes
}

// ---------------------------------------------------------------- writes

// Put records the current entry of a key (after Log and the metadata
// write).
func (x *Index) Put(t Ticket, e objmeta.Entry) error { return x.change(t, entry{Entry: e}) }

// Del records that a key has no metadata any more.
func (x *Index) Del(t Ticket, key string) error {
	return x.change(t, entry{Entry: objmeta.Entry{Key: key}, tomb: true})
}

func (x *Index) change(t Ticket, e entry) error {
	// Lock order: walMu, then mu. The segment rotates only with both held,
	// so a change logged in an older segment is logged again in the
	// current one before it reaches the current memtable.
	// With the meta log, the same record (metadata included) is logged
	// again, so the older segment may be checkpointed without it.
	x.walMu.Lock()
	if t.seg != x.walSeq {
		body := t.body
		if body == nil {
			body = recBody(recKey, e.Key, nil)
		}
		pos, lsn, err := x.appendLocked(body, true)
		if err != nil {
			x.releaseLocked(t)
			x.walMu.Unlock()
			return err
		}
		t.pos, t.lsn = pos, lsn
	}
	if x.pack {
		e.lsn = t.lsn
		if t.body != nil && t.body[0] == recPack {
			e.loc = t.pos
		}
	}
	err := x.apply(e)
	x.releaseLocked(t)
	x.walMu.Unlock()
	if err != nil {
		return err
	}
	x.mu.RLock()
	small, bgErr := x.active.len() < x.o.FlushEntries, x.bgErr
	x.mu.RUnlock()
	if small {
		return bgErr
	}
	x.walMu.Lock()
	defer x.walMu.Unlock()
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.closed {
		return errors.New("kindex: index is closed")
	}
	if x.active.len() >= x.o.FlushEntries && x.frozen == nil {
		if err := x.openWAL(); err != nil {
			return err
		}
		x.freezeLocked()
		x.bg.Add(1)
		go func() {
			defer x.bg.Done()
			if err := x.flushFrozen(time.Time{}); err != nil {
				x.o.Log.Error("index flush failed", "dir", x.dir, "err", err)
				x.mu.Lock()
				x.bgErr = err
				x.mu.Unlock()
			}
		}()
	}
	return x.bgErr
}

// apply updates the counters and the active memtable.
func (x *Index) apply(e entry) error {
	old, had, err := x.lookup(e.Key)
	if err != nil {
		return err
	}
	if x.pack {
		x.moveLive(old, e.loc, had)
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if had && !old.tomb {
		x.keys--
		if !old.Deleted {
			x.objects--
			x.bytes -= old.Size
		}
	}
	if !e.tomb {
		x.keys++
		if !e.Deleted {
			x.objects++
			x.bytes += e.Size
		}
	}
	x.active.put(e)
	return nil
}

// freezeLocked turns the active memtable into the frozen one.
func (x *Index) freezeLocked() {
	x.frozen, x.active = x.active, &memtable{}
	x.frozenAt = manifest{Keys: x.keys, Objects: x.objects, Bytes: x.bytes}
	x.frozenSeg = x.walSeq
	if x.pack {
		// The live bytes of the segments the run covers (the new segment
		// has none yet).
		x.frozenAt.Segs = x.segInfos()
	}
}

// errFlushLate stops a flush that would end after its deadline.
var errFlushLate = errors.New("kindex: the flush did not finish in time")

// flushFrozen writes the frozen memtable to a new run, then drops the WAL
// segments it covers (those older than the active one). With a deadline
// (not zero), it gives up with errFlushLate once the deadline passes while
// it writes the run; nothing changes then.
func (x *Index) flushFrozen(deadline time.Time) error {
	x.mu.Lock()
	fro := x.frozen
	seq := x.nextSeq
	x.nextSeq++
	x.mu.Unlock()
	if fro == nil {
		return nil
	}
	var es []entry
	fro.all(func(e entry) bool { es = append(es, e); return true })
	i := 0
	tmp := runPath(x.dir, seq) + ".tmp"
	if _, err := writeRun(tmp, x.runVersion(), len(es), x.o.Fsync, func() (entry, bool, error) {
		if i == len(es) {
			return entry{}, false, nil
		}
		if !deadline.IsZero() && i%1024 == 0 && time.Now().After(deadline) {
			return entry{}, false, errFlushLate
		}
		i++
		return es[i-1], true, nil
	}); err != nil {
		return err
	}
	if err := os.Rename(tmp, runPath(x.dir, seq)); err != nil {
		return err
	}
	r, err := openRun(runPath(x.dir, seq), seq)
	if err != nil {
		return err
	}
	x.mu.Lock()
	x.runs = append(x.runs, r)
	walFrom := x.walFrom
	if x.pack {
		x.walFrom = x.frozenSeg
	}
	m := x.manifestLocked(x.frozenAt)
	if err := writeManifest(x.dir, m, x.o.Fsync); err != nil {
		x.runs = x.runs[:len(x.runs)-1]
		x.walFrom = walFrom
		x.mu.Unlock()
		r.release()
		return err
	}
	x.saved = m
	x.frozen = nil
	upto := x.frozenSeg
	x.mu.Unlock()
	if x.pack {
		// The segments stay: they hold the metadata of the pack keys, and
		// the garbage collector reclaims them.
		x.maybeCompact()
		x.kickGC()
		return nil
	}
	// The segments the run covers go, once the metadata they may carry
	// (meta log) is durable. Newer segments (a checkpoint rotates them
	// too) hold changes of the active memtable and stay.
	if err := x.makeDurable(upto, x.stop, 0); errors.Is(err, ErrNotCheckpointed) {
		// Closing: the segments stay, and the next Open replays them.
		return nil
	} else if err != nil {
		return err
	}
	x.ckMu.Lock()
	if ents, err := os.ReadDir(x.dir); err == nil {
		for _, e := range ents {
			if s, ok := seqOf(e.Name(), "wal-", ".log"); ok && s < upto {
				os.Remove(filepath.Join(x.dir, e.Name()))
			}
		}
	}
	x.ckMu.Unlock()
	x.maybeCompact()
	return nil
}

func (x *Index) manifestLocked(c manifest) manifest {
	m := manifest{Version: 1, Next: x.nextSeq, Keys: c.Keys, Objects: c.Objects, Bytes: c.Bytes}
	for _, r := range x.runs {
		m.Runs = append(m.Runs, r.seq)
	}
	if x.pack {
		rf := x.replayFrom
		m.Version, m.WALFrom, m.ReplayFrom, m.LSN, m.Segs = 2, x.walFrom, &rf, x.lsn.Load(), c.Segs
	}
	return m
}

// runVersion is the format of the runs this index writes.
func (x *Index) runVersion() byte {
	if x.pack {
		return runVersion2
	}
	return runVersion1
}

// ---------------------------------------------------------------- compaction

// sizeClass groups runs of a similar size (a factor of FanIn apart).
func (x *Index) sizeClass(n int64) int {
	c := 0
	for limit := int64(x.o.FlushEntries); n > limit; limit *= int64(x.o.FanIn) {
		c++
	}
	return c
}

// maybeCompact merges the newest runs when FanIn of them share a size
// class (in the background, one compaction at a time).
func (x *Index) maybeCompact() {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.compacting || x.closed || len(x.runs) < x.o.FanIn {
		return
	}
	newest := x.runs[len(x.runs)-1]
	cls := x.sizeClass(newest.entries)
	start := len(x.runs) - 1
	for start > 0 && x.sizeClass(x.runs[start-1].entries) <= cls {
		start--
	}
	if len(x.runs)-start < x.o.FanIn {
		return
	}
	group := append([]*run(nil), x.runs[start:]...)
	for _, r := range group {
		r.acquire()
	}
	dropTombs := start == 0
	seq := x.nextSeq
	x.nextSeq++
	x.compacting = true
	x.bg.Add(1)
	go func() {
		defer x.bg.Done()
		err := x.compact(group, seq, dropTombs)
		releaseAll(group)
		x.mu.Lock()
		x.compacting = false
		if err != nil {
			x.o.Log.Error("index compaction failed", "dir", x.dir, "err", err)
		}
		x.mu.Unlock()
		if err == nil {
			x.maybeCompact()
		}
	}()
}

func (x *Index) compact(group []*run, seq uint64, dropTombs bool) error {
	var its []*runIter
	var total int64
	for i := len(group) - 1; i >= 0; i-- { // newest first
		its = append(its, group[i].iter("", false))
		total += group[i].entries
	}
	next := func() (entry, bool, error) {
		for {
			best := -1
			for i, it := range its {
				if err := it.failed(); err != nil {
					return entry{}, false, err
				}
				if it.ok() && (best < 0 || it.cur().Key < its[best].cur().Key) {
					best = i
				}
			}
			if best < 0 {
				return entry{}, false, nil
			}
			e := its[best].cur()
			for _, it := range its {
				for it.ok() && it.cur().Key == e.Key {
					it.next()
				}
			}
			if e.tomb && dropTombs {
				continue
			}
			return e, true, nil
		}
	}
	tmp := runPath(x.dir, seq) + ".tmp"
	if _, err := writeRun(tmp, x.runVersion(), int(total), x.o.Fsync, next); err != nil {
		return err
	}
	if err := os.Rename(tmp, runPath(x.dir, seq)); err != nil {
		return err
	}
	r, err := openRun(runPath(x.dir, seq), seq)
	if err != nil {
		return err
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	// The group is still contiguous: flushes only append newer runs.
	pos := -1
	for i, cur := range x.runs {
		if cur == group[0] {
			pos = i
			break
		}
	}
	if pos < 0 || pos+len(group) > len(x.runs) || x.runs[pos+len(group)-1] != group[len(group)-1] {
		r.release()
		os.Remove(r.path)
		return errors.New("kindex: runs changed during compaction")
	}
	runs := append(append(append([]*run(nil), x.runs[:pos]...), r), x.runs[pos+len(group):]...)
	old := x.runs
	x.runs = runs
	// A compaction does not change the content: keep the saved counters.
	m := x.manifestLocked(x.saved)
	if err := writeManifest(x.dir, m, x.o.Fsync); err != nil {
		x.runs = old
		r.release()
		os.Remove(r.path)
		return err
	}
	x.saved = m
	for _, g := range group {
		g.retired.Store(true)
		g.release() // the index's own reference
	}
	return nil
}

// ---------------------------------------------------------------- close

func (x *Index) closeRuns() {
	for _, r := range x.runs {
		r.release()
	}
	x.runs = nil
}

// Abandon stops the index as if the process died: background work ends,
// files are released, and no checkpoint runs. It serves an index whose
// files are about to be deleted (a bucket) and crash tests; the next Open
// recovers.
func (x *Index) Abandon() {
	x.mu.Lock()
	if x.closed {
		x.mu.Unlock()
		return
	}
	x.closed = true
	x.mu.Unlock()
	close(x.stop)
	x.bg.Wait()
	x.walMu.Lock()
	x.walOpen = false
	x.walMu.Unlock()
	x.mu.Lock()
	x.closeRuns()
	x.mu.Unlock()
}

// Close waits for background work and closes the files. With the meta log,
// a last checkpoint leaves only key records (readable by older builds); its
// error is returned. When its file system sync takes longer than CloseWait,
// Close returns ErrNotCheckpointed and leaves the log for the next Open to
// replay. Then the changes kept in memory are written to a run (within
// CloseFlushWait), so the next Open need not read the metadata of every
// key the WAL names again; changes that are not written stay in the WAL and
// are recovered by the next Open.
func (x *Index) Close() error {
	x.mu.Lock()
	if x.closed {
		x.mu.Unlock()
		return nil
	}
	x.closed = true
	x.mu.Unlock()
	close(x.stop)
	x.bg.Wait()
	err := x.checkpoint(nil, CloseWait)
	if err == nil && !x.pack {
		if ferr := x.flushOnClose(); ferr != nil {
			x.o.Log.Warn("the key index was not written out on close; the next start reads the metadata of the keys its log names", "dir", x.dir, "err", ferr)
		}
	}
	x.walMu.Lock()
	x.walOpen = false
	x.walMu.Unlock()
	x.mu.Lock()
	x.closeRuns()
	x.mu.Unlock()
	return err
}

// CloseFlushWait bounds how long Close writes the changes kept in memory to
// a run. A server stopped by a service manager has some seconds before it is
// killed; a run cut short is removed and the WAL recovers the changes.
var CloseFlushWait = 15 * time.Second

// flushOnClose writes the active memtable to a run and drops the WAL
// segments it covers. It runs after Close's checkpoint, which made the
// metadata those segments carried durable (meta log).
func (x *Index) flushOnClose() error {
	x.walMu.Lock()
	x.mu.Lock()
	if x.active.len() == 0 || x.frozen != nil || x.bgErr != nil || !x.walOpen {
		x.mu.Unlock()
		x.walMu.Unlock()
		return nil
	}
	// A new segment, so the run covers every older one.
	if err := x.openWAL(); err != nil {
		x.mu.Unlock()
		x.walMu.Unlock()
		return err
	}
	x.freezeLocked()
	n := x.frozen.len()
	x.mu.Unlock()
	x.walMu.Unlock()
	start := time.Now()
	if err := x.flushFrozen(start.Add(CloseFlushWait)); err != nil {
		return err
	}
	if took := time.Since(start); took >= time.Second {
		x.o.Log.Info("key index written out on close", "dir", x.dir, "keys", n, "took", took.Round(100*time.Millisecond))
	}
	return nil
}
