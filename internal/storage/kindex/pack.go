// SPDX-License-Identifier: MIT OR Apache-2.0

package kindex

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/paps-jp/pinion/internal/storage/objmeta"
)

// A pack index (Options.Pack, manifest version 2) keeps the meta.json of
// small keys in its log instead of a file: a write appends one record (P)
// and shares the log's group commit, with no directory or file of its own.
// The other keys keep their meta.json files and log their changes as the
// meta log does (F, R, G; or K without the meta log).
//
// Segments start with packMagic; each record is
//
//	[u32 n][body: kind, uvarint LSN, uvarint key length, key, payload][u32 crc32c(body)]
//
// The LSN grows with every record of the index; for each key the record
// with the highest LSN decides. Segments are never rewritten: the runs
// carry the location of each pack key's record (run version 2), and the
// garbage collector copies the live records of a segment that is mostly
// dead to the current segment (keeping their LSNs) before it deletes it.
//
// The manifest says where recovery starts: WALFrom, the first segment the
// runs do not cover, and ReplayFrom, the first record whose file changes
// (F, R, G) may not be durable yet. A checkpoint syncs the file system and
// moves ReplayFrom; a flush moves WALFrom.
const packMagic = "PNPACK1\n"

// Record kinds of a pack index (with those of the meta log).
const (
	recPack     = 'P' // payload: the key's meta.json, kept in the log
	recGoneCopy = 'g' // a G record the garbage collector copied (read by a rebuild only)
)

// noLSN is the lowest LSN of a segment without records.
const noLSN = math.MaxUint64

// maxRecord bounds the body of a record (a torn length reads as the end).
const maxRecord = MetaLogMax + 1<<16

// Garbage collection (variables for tests).
var (
	gcEvery = time.Minute
	gcRatio = 0.5 // a segment whose live pack records and needed deletions take less is collected
	// The deletions the log keeps make the collector move its oldest
	// segment once they take more than both of these.
	gcTombMin   int64 = 64 << 20
	gcTombRatio       = 0.1 // of the live pack records
)

var (
	errNotPack = errors.New("kindex: not a pack segment")
	errMoved   = errors.New("kindex: the record moved")
	errStopped = errors.New("kindex: index is closing")
)

// position is a place in the log: a segment and an offset in it.
type position struct {
	Seg uint64 `json:"seg"`
	Off uint32 `json:"off"`
}

// after reports whether p lies after the record at l.
func (p position) after(l loc) bool {
	return l.seg < p.Seg || (l.seg == p.Seg && l.off < p.Off)
}

// segInfo is what the manifest keeps of a segment.
type segInfo struct {
	Seq uint64 `json:"seq"`
	// Min is at most the LSN of every dead pack record in the segment:
	// a deletion with a higher LSN must stay while the segment does (a
	// rebuild would bring the key back).
	Min  uint64 `json:"min"`
	Live int64  `json:"live"` // bytes of the pack records the index points to
	// Tomb is the bytes of the deletions the segment must keep (as of its
	// last collection pass).
	Tomb int64 `json:"tomb,omitempty"`
}

type segStat struct {
	min  uint64
	live int64
	tomb int64
}

// packFrame returns the record of body (kind, key length, key, payload)
// with lsn.
func packFrame(body []byte, lsn uint64) []byte {
	b := make([]byte, 4, 4+len(body)+binary.MaxVarintLen64+4)
	b = append(b, body[0])
	b = binary.AppendUvarint(b, lsn)
	b = append(b, body[1:]...)
	binary.LittleEndian.PutUint32(b, uint32(len(b)-4))
	return binary.LittleEndian.AppendUint32(b, crc32.Checksum(b[4:], crcTable))
}

// precord is a record read from a pack segment; payload is only valid
// during the callback that receives it.
type precord struct {
	kind    byte
	lsn     uint64
	key     string
	payload []byte
	at      loc
}

func parsePack(body []byte) (kind byte, lsn uint64, key string, payload []byte, ok bool) {
	if len(body) < 1 {
		return 0, 0, "", nil, false
	}
	kind = body[0]
	lsn, w := binary.Uvarint(body[1:])
	if w <= 0 {
		return 0, 0, "", nil, false
	}
	rest := body[1+w:]
	n, w := binary.Uvarint(rest)
	if w <= 0 || n > uint64(len(rest)-w) {
		return 0, 0, "", nil, false
	}
	return kind, lsn, string(rest[w : w+int(n)]), rest[w+int(n):], true
}

// readPackSegment calls fn for every record of a pack segment up to a torn
// tail. It returns errNotPack for a segment of another format.
func readPackSegment(path string, seq uint64, fn func(precord) error) error {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	br := bufio.NewReaderSize(f, 1<<20)
	head := make([]byte, len(packMagic))
	if n, err := io.ReadFull(br, head); err != nil {
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			if bytes.HasPrefix([]byte(packMagic), head[:n]) {
				return nil // created, not written yet
			}
			return errNotPack
		}
		return err
	}
	if string(head) != packMagic {
		return errNotPack
	}
	off := int64(len(packMagic))
	var hdr [4]byte
	var buf []byte
	for {
		if _, err := io.ReadFull(br, hdr[:]); err != nil {
			if err == io.EOF || err == io.ErrUnexpectedEOF {
				return nil
			}
			return err
		}
		n := binary.LittleEndian.Uint32(hdr[:])
		if n > maxRecord {
			return nil // torn tail
		}
		if cap(buf) < int(n)+4 {
			buf = make([]byte, int(n)+4)
		}
		buf = buf[:int(n)+4]
		if _, err := io.ReadFull(br, buf); err != nil {
			if err == io.EOF || err == io.ErrUnexpectedEOF {
				return nil
			}
			return err
		}
		body := buf[:n]
		if crc32.Checksum(body, crcTable) != binary.LittleEndian.Uint32(buf[n:]) {
			return nil
		}
		kind, lsn, key, payload, ok := parsePack(body)
		if !ok {
			return nil
		}
		if err := fn(precord{kind: kind, lsn: lsn, key: key, payload: payload,
			at: loc{seg: seq, off: uint32(off), n: n + 8}}); err != nil {
			return err
		}
		off += int64(n) + 8
	}
}

// readRecordAt reads the record at l. It returns errMoved when the segment
// is gone (the garbage collector moved the record).
func readRecordAt(dir string, l loc) (precord, error) {
	f, err := os.Open(walPath(dir, l.seg))
	if errors.Is(err, os.ErrNotExist) {
		return precord{}, errMoved
	}
	if err != nil {
		return precord{}, err
	}
	buf := make([]byte, l.n)
	_, err = f.ReadAt(buf, int64(l.off))
	f.Close()
	if err != nil {
		if err == io.EOF {
			return precord{}, fmt.Errorf("%w: record of %d bytes at %d of segment %d is cut short", ErrCorrupt, l.n, l.off, l.seg)
		}
		return precord{}, err
	}
	n := binary.LittleEndian.Uint32(buf)
	if l.n < 8 || n != l.n-8 || crc32.Checksum(buf[4:4+n], crcTable) != binary.LittleEndian.Uint32(buf[4+n:]) {
		return precord{}, fmt.Errorf("%w: record at %d of segment %d", ErrCorrupt, l.off, l.seg)
	}
	kind, lsn, key, payload, ok := parsePack(buf[4 : 4+n])
	if !ok {
		return precord{}, fmt.Errorf("%w: record at %d of segment %d", ErrCorrupt, l.off, l.seg)
	}
	return precord{kind: kind, lsn: lsn, key: key, payload: payload, at: l}, nil
}

// ---------------------------------------------------------------- reads and writes

// IsPack reports whether this is a pack index.
func (x *Index) IsPack() bool { return x.pack }

// LogPack records the new meta.json of key (at most MetaLogMax bytes) and
// keeps it in the log: the key has no meta.json file. Then Put with the
// ticket. A pack record is never aborted: once logged, the change happens
// (a Put that fails leaves its outcome to recovery).
func (x *Index) LogPack(key string, raw []byte) (Ticket, error) {
	if !x.pack {
		return Ticket{}, errors.New("kindex: not a pack index")
	}
	if len(raw) > MetaLogMax {
		return Ticket{}, fmt.Errorf("kindex: metadata of %d bytes is too large for the log", len(raw))
	}
	return x.log(recBody(recPack, key, raw))
}

// GetMeta returns the entry of key (whiteouts included) and, for a key
// whose meta.json is kept in the log, that meta.json (raw is nil for a key
// with a meta.json file).
func (x *Index) GetMeta(key string) (e objmeta.Entry, raw []byte, ok bool, err error) {
	for try := 0; ; try++ {
		en, found, err := x.lookup(key)
		if err != nil || !found || en.tomb {
			return objmeta.Entry{}, nil, false, err
		}
		if en.loc.n == 0 {
			return en.Entry, nil, true, nil
		}
		r, err := readRecordAt(x.dir, en.loc)
		if errors.Is(err, errMoved) && try < 3 {
			continue // collected meanwhile: the index points to the copy now
		}
		if err != nil {
			return objmeta.Entry{}, nil, false, err
		}
		if r.kind != recPack || r.key != key {
			return objmeta.Entry{}, nil, false, fmt.Errorf("%w: record at %d of segment %d holds %q, not %q",
				ErrCorrupt, en.loc.off, en.loc.seg, r.key, key)
		}
		return en.Entry, r.payload, true, nil
	}
}

// moveLive moves the live bytes of a key's pack record from old's (when the
// key had an entry) to now. The old record dies: its segment's min goes
// down to its LSN (a copy the garbage collector made keeps an LSN lower
// than its segment's).
func (x *Index) moveLive(old entry, now loc, had bool) {
	if (!had || old.loc.n == 0) && now.n == 0 {
		return
	}
	x.segMu.Lock()
	defer x.segMu.Unlock()
	if had && old.loc.n > 0 {
		if st := x.segs[old.loc.seg]; st != nil {
			st.live -= int64(old.loc.n)
			st.min = min(st.min, old.lsn)
		}
	}
	if now.n > 0 {
		if st := x.segs[now.seg]; st != nil {
			st.live += int64(now.n)
		}
	}
}

// segInfos returns the segment statistics for the manifest.
func (x *Index) segInfos() []segInfo {
	x.segMu.Lock()
	defer x.segMu.Unlock()
	out := make([]segInfo, 0, len(x.segs))
	for seq, st := range x.segs {
		out = append(out, segInfo{Seq: seq, Min: st.min, Live: st.live, Tomb: st.tomb})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Seq < out[j].Seq })
	return out
}

// ---------------------------------------------------------------- open

// convertToPack turns the index in dir into a pack index: its WAL is
// recovered and emptied (a meta log replayed and synced), then the
// manifest becomes version 2. The runs stay (version 1 runs are read as
// they are).
func convertToPack(dir string, o Options) error {
	o1 := o
	o1.Pack, o1.MetaLog = false, false
	x, err := openV1(dir, o1)
	if err != nil {
		return err
	}
	if err := x.Close(); err != nil {
		return err
	}
	segs, err := walSegments(dir)
	if err != nil {
		return err
	}
	for _, seq := range segs {
		// The recovery flushed what they named; the last one was started
		// by the open and is empty.
		if err := os.Remove(walPath(dir, seq)); err != nil {
			return err
		}
	}
	m, err := readManifest(dir)
	if err != nil {
		return err
	}
	m.Version, m.WALFrom, m.ReplayFrom, m.LSN = 2, m.Next, &position{Seg: m.Next}, 0
	if err := writeManifest(dir, m, o.Fsync); err != nil {
		return err
	}
	if o.Fsync {
		return syncDir(dir)
	}
	return nil
}

// rrec is a record of the log as recovery sees it.
type rrec struct {
	kind   byte
	lsn    uint64
	target uint64 // A: the LSN it cancels
	at     loc
	sum    []byte // R
}

// effective returns the records of a key that count, in LSN order: those
// in the range, without the cancelled ones and without what came before a
// K record (meta.json was on disk then).
func effective(rs []rrec, in func(loc) bool) []rrec {
	var sel []rrec
	for _, r := range rs {
		if in(r.at) {
			sel = append(sel, r)
		}
	}
	sort.SliceStable(sel, func(i, j int) bool { return sel[i].lsn < sel[j].lsn })
	var st []rrec
	for _, r := range sel {
		switch r.kind {
		case recKey:
			st = append(st[:0], r)
		case recAbort:
			for i := len(st) - 1; i >= 0; i-- {
				if st[i].lsn == r.target {
					st = append(st[:i], st[i+1:]...)
					break
				}
			}
		default:
			st = append(st, r)
		}
	}
	return st
}

// openPack opens a pack index: it replays the file changes logged since
// ReplayFrom (without waiting for a sync: the next checkpoint does), then
// recovers the index from WALFrom.
func openPack(dir string, o Options, m manifest) (*Index, error) {
	rf := *m.ReplayFrom
	x := &Index{dir: dir, o: o, pack: true, active: &memtable{}, nextSeq: m.Next,
		keys: m.Keys, objects: m.Objects, bytes: m.Bytes, saved: m,
		open: map[uint64]int{}, payload: map[uint64]bool{}, segs: map[uint64]*segStat{},
		walFrom: m.WALFrom, replayFrom: rf,
		stop: make(chan struct{}), kick: make(chan struct{}, 1), gcKick: make(chan struct{}, 1)}
	x.walCond = sync.NewCond(&x.walMu)
	known := map[uint64]segInfo{}
	for _, s := range m.Segs {
		known[s.Seq] = s
	}
	liveRuns := map[uint64]bool{}
	for _, seq := range m.Runs {
		liveRuns[seq] = true
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var segs []uint64
	for _, e := range ents {
		name := e.Name()
		if strings.HasSuffix(name, ".tmp") {
			os.Remove(filepath.Join(dir, name))
		} else if seq, ok := seqOf(name, "run-", ".idx"); ok && !liveRuns[seq] {
			os.Remove(filepath.Join(dir, name)) // left by an interrupted flush or compaction
		} else if seq, ok := seqOf(name, "wal-", ".log"); ok {
			segs = append(segs, seq)
			if seq >= x.nextSeq {
				x.nextSeq = seq + 1
			}
		}
	}
	sort.Slice(segs, func(i, j int) bool { return segs[i] < segs[j] })

	// Read the log from where recovery starts.
	from := min(m.WALFrom, rf.Seg)
	recs := map[string][]rrec{}
	maxLSN := m.LSN
	for _, seq := range segs {
		st := &segStat{}
		if k, ok := known[seq]; ok {
			st.min, st.live, st.tomb = k.Min, k.Live, k.Tomb
		} // unknown: min 0 keeps tombstones while it stays, live 0 lets the collector check it
		x.segs[seq] = st
		if seq < from {
			continue
		}
		st.min = noLSN
		if seq >= m.WALFrom {
			st.live = 0 // counted by the recovery below
		}
		err := readPackSegment(walPath(dir, seq), seq, func(r precord) error {
			st.min = min(st.min, r.lsn)
			maxLSN = max(maxLSN, r.lsn)
			rr := rrec{kind: r.kind, lsn: r.lsn, at: r.at}
			switch r.kind {
			case recGoneCopy:
				return nil
			case recAbort:
				rr.target, _ = binary.Uvarint(r.payload)
			case recSum:
				rr.sum = append([]byte(nil), r.payload...)
			}
			recs[r.key] = append(recs[r.key], rr)
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("kindex: %s: %w", walPath(dir, seq), err)
		}
	}
	x.lsn.Store(maxLSN)
	keys := make([]string, 0, len(recs))
	for k := range recs {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	// Replay the file changes since ReplayFrom (the meta log's replay).
	replayed := 0
	for _, k := range keys {
		st := effective(recs[k], func(l loc) bool { return !rf.after(l) })
		if len(st) == 0 {
			continue
		}
		for _, r := range st {
			if r.kind == recMeta || r.kind == recSum || r.kind == recGone {
				x.syncNeeded = true
			}
		}
		last := st[len(st)-1]
		if last.kind == recKey || (last.kind == recPack && o.ReadMeta == nil) {
			continue
		}
		if o.ReadMeta == nil || o.ApplyMeta == nil {
			return nil, errors.New("kindex: the log holds metadata changes and replaying them needs Options.ReadMeta and ApplyMeta")
		}
		cur, err := o.ReadMeta(k)
		if err != nil {
			return nil, fmt.Errorf("kindex: replay %q: %w", k, err)
		}
		apply := func(raw []byte) error {
			if err := o.ApplyMeta(k, raw); err != nil {
				return fmt.Errorf("kindex: replay %q: %w", k, err)
			}
			replayed++
			return nil
		}
	walk:
		for i := len(st) - 1; i >= 0; i-- {
			r := st[i]
			switch r.kind {
			case recKey:
				break walk
			case recMeta:
				rec, err := readRecordAt(dir, r.at)
				if err != nil {
					return nil, fmt.Errorf("kindex: replay %q: %w", k, err)
				}
				if !bytes.Equal(cur, rec.payload) {
					if err := apply(rec.payload); err != nil {
						return nil, err
					}
				}
				break walk
			case recGone:
				if cur != nil {
					if err := apply(nil); err != nil {
						return nil, err
					}
				}
				break walk
			case recSum:
				if sumMatches(r.sum, cur) {
					break walk
				}
				// That change did not reach the disk (it was not
				// acknowledged): the record before it decides.
			case recPack:
				if cur != nil {
					// The key's file was removed (G) before it became a
					// pack key, and the removal did not reach the disk.
					gone := false
					for _, p := range st[:i] {
						gone = gone || p.kind == recGone
					}
					if gone {
						if err := apply(nil); err != nil {
							return nil, err
						}
					} else {
						o.Log.Warn("a key kept in the log has a meta.json file too; the log decides", "dir", dir, "key", k)
					}
				}
				break walk
			}
		}
	}
	if replayed > 0 {
		o.Log.Info("metadata replayed from the log", "dir", dir, "keys", replayed)
	}

	for _, seq := range m.Runs {
		r, err := openRun(runPath(dir, seq), seq)
		if err != nil {
			x.closeRuns()
			return nil, err
		}
		x.runs = append(x.runs, r)
	}

	// Recover the index from WALFrom.
	recovered := 0
	for _, k := range keys {
		st := effective(recs[k], func(l loc) bool { return l.seg >= m.WALFrom })
		e, ok, err := recoverKey(dir, o, k, st)
		if err != nil {
			x.closeRuns()
			return nil, fmt.Errorf("kindex: recover %q: %w", k, err)
		}
		if !ok {
			continue // the runs stand
		}
		// A record the garbage collector copied keeps its LSN: a run may
		// know a newer change of the key.
		cur, had, err := x.lookup(k)
		if err == nil && had && cur.lsn > e.lsn {
			continue
		}
		if err == nil {
			err = x.apply(e)
		}
		if err != nil {
			x.closeRuns()
			return nil, err
		}
		recovered++
	}
	if recovered > 0 {
		o.Log.Info("index recovered", "dir", dir, "keys", recovered)
	}
	if err := x.openWAL(); err != nil {
		x.closeRuns()
		return nil, err
	}
	x.bg.Add(2)
	go x.checkpointer()
	go x.gcLoop()
	return x, nil
}

// recoverKey returns the entry of key that its records since WALFrom (st,
// in LSN order) decide, after the replay: the last one decides, except an
// R record whose meta.json did not reach the disk (that change was not
// acknowledged), where the record before it does. ok is false when no
// record decides (the runs stand).
func recoverKey(dir string, o Options, k string, st []rrec) (entry, bool, error) {
	for i := len(st) - 1; i >= 0; i-- {
		r := st[i]
		switch r.kind {
		case recPack:
			if o.Entry == nil {
				return entry{}, false, errors.New("recovering a pack index needs Options.Entry")
			}
			rec, err := readRecordAt(dir, r.at)
			if err != nil {
				return entry{}, false, err
			}
			en, ok, err := o.Entry(k, rec.payload)
			if err != nil {
				return entry{}, false, err
			}
			if !ok {
				return entry{Entry: objmeta.Entry{Key: k}, tomb: true, lsn: r.lsn}, true, nil
			}
			en.Key = k
			return entry{Entry: en, lsn: r.lsn, loc: r.at}, true, nil
		case recGone:
			return entry{Entry: objmeta.Entry{Key: k}, tomb: true, lsn: r.lsn}, true, nil
		case recSum:
			if o.ReadMeta != nil {
				cur, err := o.ReadMeta(k)
				if err != nil {
					return entry{}, false, err
				}
				if !sumMatches(r.sum, cur) {
					continue
				}
			}
		}
		// F, R, K: meta.json is current (replayed above).
		if o.Load == nil {
			return entry{}, false, errors.New("recovery needs Options.Load")
		}
		en, ok, err := o.Load(k)
		if err != nil {
			return entry{}, false, err
		}
		if !ok {
			return entry{Entry: objmeta.Entry{Key: k}, tomb: true, lsn: r.lsn}, true, nil
		}
		en.Key = k
		return entry{Entry: en, lsn: r.lsn}, true, nil
	}
	return entry{}, false, nil
}

// buildPack writes a new pack index to dir: the keys of es (their meta.json
// is a file) and the pack keys of the log, whose segments stay. For a key
// in both, the file wins. Run files, the manifest and segments of another
// format go.
func buildPack(dir string, es []objmeta.Entry, o Options) (*Index, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	next := uint64(2)
	var segs []uint64
	for _, e := range ents {
		name := e.Name()
		_, isRun := seqOf(name, "run-", ".idx")
		if name == "manifest.json" || isRun || strings.HasSuffix(name, ".tmp") {
			if err := os.Remove(filepath.Join(dir, name)); err != nil {
				return nil, err
			}
		} else if seq, ok := seqOf(name, "wal-", ".log"); ok {
			segs = append(segs, seq)
			next = max(next, seq+1)
		}
	}
	sort.Slice(segs, func(i, j int) bool { return segs[i] < segs[j] })
	type latest struct {
		kind byte
		lsn  uint64
		at   loc
	}
	last := map[string]latest{}
	stats := map[uint64]*segStat{}
	var maxLSN uint64
	for _, seq := range segs {
		st := &segStat{min: noLSN}
		err := readPackSegment(walPath(dir, seq), seq, func(r precord) error {
			st.min = min(st.min, r.lsn)
			maxLSN = max(maxLSN, r.lsn)
			if r.kind != recPack && r.kind != recGone && r.kind != recGoneCopy {
				return nil // the files say the rest
			}
			// A record the garbage collector copied has the LSN of the
			// original: the later one is the copy.
			if l, ok := last[r.key]; !ok || r.lsn >= l.lsn {
				last[r.key] = latest{kind: r.kind, lsn: r.lsn, at: r.at}
			}
			return nil
		})
		if errors.Is(err, errNotPack) {
			// A WAL of the index before it was a pack index: it names
			// keys whose meta.json files the scan reads.
			if err := os.Remove(walPath(dir, seq)); err != nil {
				return nil, err
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		stats[seq] = st
	}
	files := make(map[string]bool, len(es))
	all := make([]entry, 0, len(es))
	for _, e := range es {
		files[e.Key] = true
		all = append(all, entry{Entry: e})
	}
	for k, l := range last {
		if l.kind != recPack || files[k] {
			continue
		}
		if o.Entry == nil {
			return nil, errors.New("kindex: building a pack index needs Options.Entry")
		}
		rec, err := readRecordAt(dir, l.at)
		if err != nil {
			return nil, fmt.Errorf("kindex: rebuild %q: %w", k, err)
		}
		en, ok, err := o.Entry(k, rec.payload)
		if err != nil {
			return nil, fmt.Errorf("kindex: rebuild %q: %w", k, err)
		}
		if ok {
			en.Key = k
			all = append(all, entry{Entry: en, lsn: l.lsn, loc: l.at})
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].Key < all[j].Key })
	m := manifest{Version: 2, LSN: maxLSN}
	for _, e := range all {
		m.Keys++
		if !e.Deleted {
			m.Objects++
			m.Bytes += e.Size
		}
		if e.loc.n > 0 {
			if st := stats[e.loc.seg]; st != nil {
				st.live += int64(e.loc.n)
			}
		}
	}
	for seq, st := range stats {
		m.Segs = append(m.Segs, segInfo{Seq: seq, Min: st.min, Live: st.live})
	}
	sort.Slice(m.Segs, func(i, j int) bool { return m.Segs[i].Seq < m.Segs[j].Seq })
	if len(all) > 0 {
		i := 0
		if _, err := writeRun(runPath(dir, next), runVersion2, len(all), o.Fsync, func() (entry, bool, error) {
			if i == len(all) {
				return entry{}, false, nil
			}
			i++
			return all[i-1], true, nil
		}); err != nil {
			return nil, err
		}
		m.Runs = []uint64{next}
		next++
	}
	m.Next, m.WALFrom, m.ReplayFrom = next, next, &position{Seg: next}
	if o.Fsync && o.Durable != nil && len(segs) > 0 {
		// The manifest passes every record: what a replay wrote to the
		// files must be durable first.
		if err := o.Durable(); err != nil {
			return nil, err
		}
	}
	if err := writeManifest(dir, m, o.Fsync); err != nil {
		return nil, err
	}
	if o.Fsync {
		if err := syncDir(dir); err != nil {
			return nil, err
		}
	}
	return Open(dir, o)
}

// ---------------------------------------------------------------- checkpoint

// checkpointPack makes the file changes logged so far durable (a file
// system sync, when there were any) and moves ReplayFrom past them. It also
// starts a new segment once the current one is large.
func (x *Index) checkpointPack(cancel <-chan struct{}, wait time.Duration) error {
	x.ckMu.Lock()
	defer x.ckMu.Unlock()
	x.walMu.Lock()
	if x.walOpen && x.walBytes >= checkpointBytes {
		x.mu.Lock()
		err := x.openWAL()
		x.mu.Unlock()
		if err != nil {
			x.walMu.Unlock()
			return err
		}
	}
	upto := x.lsn.Load() + 1
	pos := position{Seg: x.walSeq, Off: uint32(x.walBytes)}
	need := x.syncNeeded
	x.syncNeeded = false
	// The writers of the records before pos change their files after
	// logging them: wait for them.
	for {
		busy := false
		for lsn := range x.open {
			if lsn < upto {
				busy = true
				break
			}
		}
		if !busy {
			break
		}
		x.walCond.Wait()
	}
	x.walMu.Unlock()
	if need && x.o.Durable != nil {
		if err := x.syncFS(cancel, wait); err != nil {
			x.walMu.Lock()
			x.syncNeeded = true
			x.walMu.Unlock()
			return err
		}
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if !x.replayFrom.after(loc{seg: pos.Seg, off: pos.Off}) && x.replayFrom != pos {
		old := x.replayFrom
		x.replayFrom = pos
		m := x.manifestLocked(x.saved)
		if err := writeManifest(x.dir, m, x.o.Fsync); err != nil {
			x.replayFrom = old
			return err
		}
		x.saved = m
	}
	return nil
}

// ---------------------------------------------------------------- garbage collection

func (x *Index) kickGC() {
	select {
	case x.gcKick <- struct{}{}:
	default:
	}
}

// gcLoop collects segments until stop is closed.
func (x *Index) gcLoop() {
	defer x.bg.Done()
	t := time.NewTicker(gcEvery)
	defer t.Stop()
	for {
		select {
		case <-x.stop:
			return
		case <-t.C:
		case <-x.gcKick:
		}
		if err := x.gc(); err != nil && !errors.Is(err, errStopped) {
			x.o.Log.Error("index garbage collection failed", "dir", x.dir, "err", err)
		}
	}
}

// gc collects the segments whose live pack records and needed deletions
// take less than gcRatio of them, mostly dead ones first. When the
// deletions the log keeps grow large (gcTombMin, gcTombRatio of the live
// records), it also collects the oldest segment however live it is: the
// deletions stay only while a segment older than them does.
func (x *Index) gc() error {
	x.gcMu.Lock()
	defer x.gcMu.Unlock()
	x.mu.RLock()
	limit := min(x.walFrom, x.replayFrom.Seg)
	x.mu.RUnlock()
	segs, err := walSegments(x.dir)
	if err != nil {
		return err
	}
	type cand struct {
		seq   uint64
		ratio float64
	}
	var cands []cand
	for _, seq := range segs {
		if seq >= limit { // recovery reads it (and the current segment is there)
			break
		}
		fi, err := os.Stat(walPath(x.dir, seq))
		if err != nil {
			continue
		}
		x.segMu.Lock()
		var kept int64
		if st := x.segs[seq]; st != nil {
			kept = st.live + st.tomb
		}
		x.segMu.Unlock()
		ratio := 0.0
		if size := fi.Size() - int64(len(packMagic)); size > 0 {
			ratio = float64(kept) / float64(size)
		}
		if ratio < gcRatio {
			cands = append(cands, cand{seq, ratio})
		}
	}
	sort.SliceStable(cands, func(i, j int) bool { return cands[i].ratio < cands[j].ratio })
	for _, c := range cands {
		if err := x.gcSegment(c.seq, false); err != nil {
			return err
		}
	}
	if len(segs) > 0 && segs[0] < limit && x.tombHeavy() {
		return x.gcSegment(segs[0], true)
	}
	return nil
}

// tombHeavy reports whether the deletions the log keeps take more than
// gcTombMin bytes and gcTombRatio of the live pack records.
func (x *Index) tombHeavy() bool {
	x.segMu.Lock()
	defer x.segMu.Unlock()
	var live, tomb int64
	for _, st := range x.segs {
		live += st.live
		tomb += st.tomb
	}
	return tomb > gcTombMin && float64(tomb) > gcTombRatio*float64(live)
}

// gcSegment collects one segment (before WALFrom and ReplayFrom, so
// recovery does not read it): it checks which of its pack records the index
// points to and which deletions an older segment still needs, and if they
// take less than gcRatio (or force is set), copies them (with their LSNs)
// to the current segment, points the index to the copies, and deletes the
// segment.
func (x *Index) gcSegment(seq uint64, force bool) error {
	path := walPath(x.dir, seq)
	fi, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	size := fi.Size() - int64(len(packMagic))
	isLive := func(r precord) (entry, bool, error) {
		e, ok, err := x.lookup(r.key)
		return e, err == nil && ok && !e.tomb && e.loc == r.at, err
	}
	// A rebuild needs a deletion while an older record of the key may
	// remain.
	needed := func(r precord) bool {
		return (r.kind == recGone || r.kind == recGoneCopy) && x.olderThan(seq, r.lsn)
	}
	var th throttle
	if !force {
		var live, tomb int64
		err = readPackSegment(path, seq, func(r precord) error {
			if err := x.throttle(&th, r.at.n); err != nil {
				return err
			}
			if needed(r) {
				tomb += int64(r.at.n)
				return nil
			}
			if r.kind != recPack {
				return nil
			}
			_, ok, err := isLive(r)
			if ok {
				live += int64(r.at.n)
			}
			return err
		})
		if err != nil {
			return err
		}
		if size > 0 && float64(live+tomb)/float64(size) >= gcRatio {
			x.segMu.Lock()
			if st := x.segs[seq]; st != nil {
				st.live, st.tomb = live, tomb
			}
			x.segMu.Unlock()
			return nil
		}
	}
	copied := false
	err = readPackSegment(path, seq, func(r precord) error {
		if err := x.throttle(&th, r.at.n); err != nil {
			return err
		}
		switch {
		case r.kind == recPack:
			if _, ok, err := isLive(r); !ok {
				return err
			}
			// The copy and the index change happen together under walMu,
			// like a change: the segment cannot rotate in between.
			x.walMu.Lock()
			defer x.walMu.Unlock()
			e, ok, err := isLive(r)
			if !ok {
				return err
			}
			at, _, err := x.writeLocked(recBody(recPack, r.key, r.payload), r.lsn, false)
			if err != nil {
				return err
			}
			x.moveLive(e, at, true)
			e.loc = at
			x.mu.Lock()
			x.active.put(e)
			x.mu.Unlock()
			copied = true
		case needed(r):
			x.walMu.Lock()
			defer x.walMu.Unlock()
			at, _, err := x.writeLocked(recBody(recGoneCopy, r.key, nil), r.lsn, false)
			if err != nil {
				return err
			}
			x.segMu.Lock()
			if st := x.segs[at.seg]; st != nil {
				st.tomb += int64(at.n)
			}
			x.segMu.Unlock()
			copied = true
		}
		return nil
	})
	if err != nil {
		return err
	}
	if copied && x.o.Fsync {
		x.walMu.Lock()
		n := x.walN
		x.walMu.Unlock()
		if err := x.syncWAL(n); err != nil {
			return err
		}
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err // a reader holds it open (Windows): the next round retries
	}
	x.segMu.Lock()
	delete(x.segs, seq)
	x.segMu.Unlock()
	return nil
}

// olderThan reports whether a segment other than seq may hold a dead pack
// record with an LSN below lsn (segInfo.Min).
func (x *Index) olderThan(seq, lsn uint64) bool {
	x.segMu.Lock()
	defer x.segMu.Unlock()
	for s, st := range x.segs {
		if s != seq && st.min < lsn {
			return true
		}
	}
	return false
}

// throttle paces the garbage collector to Options.GCRate.
type throttle struct {
	start time.Time
	bytes int64
}

func (x *Index) throttle(t *throttle, n uint32) error {
	select {
	case <-x.stop:
		return errStopped
	default:
	}
	if x.o.GCRate <= 0 {
		return nil
	}
	if t.start.IsZero() {
		t.start = time.Now()
	}
	t.bytes += int64(n)
	ahead := time.Duration(float64(t.bytes)/float64(x.o.GCRate)*float64(time.Second)) - time.Since(t.start)
	if ahead < 10*time.Millisecond {
		return nil
	}
	timer := time.NewTimer(ahead)
	defer timer.Stop()
	select {
	case <-x.stop:
		return errStopped
	case <-timer.C:
		return nil
	}
}
