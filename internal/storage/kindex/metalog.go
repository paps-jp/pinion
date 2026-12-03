// SPDX-License-Identifier: MIT OR Apache-2.0

package kindex

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"os"
	"runtime"
	"sort"
	"time"
)

// The meta log (Options.MetaLog) lets a writer make a metadata change
// durable with the WAL's group commit alone: the record carries the new
// meta.json (or says that it is removed), the writer then writes meta.json
// without its own fsync. A checkpoint later makes the file system durable
// (Options.Durable, syncfs) and rewrites the segments it covers as plain
// key records. Open replays the records first, so a crash loses nothing
// that was acknowledged.
//
// Meta log segments start with walMagic; each record is
//
//	[u32 n][body: kind, uvarint key length, key, payload][u32 crc32c(body)]
//
// Older builds read the magic as a torn record; the drive's format version
// keeps them from opening a drive whose log may hold changes
// (internal/storage/disk).
const walMagic = "PNMLOG1\n"

// Record kinds.
const (
	recKey   = 'K' // the key changed; its meta.json on disk is current
	recMeta  = 'F' // payload: the key's new meta.json
	recGone  = 'G' // the key's meta.json is removed
	recSum   = 'R' // payload: crc32c and length of a meta.json synced on its own
	recAbort = 'A' // the key's previous record did not happen
)

// MetaLogMax is the largest meta.json carried by a record; larger ones are
// written and synced on their own (LogSum).
const MetaLogMax = 256 << 10

// Checkpoint triggers of a meta log (variables for tests).
var (
	checkpointEvery       = 30 * time.Second
	checkpointBytes int64 = 256 << 20
)

func recBody(kind byte, key string, payload []byte) []byte {
	b := make([]byte, 0, 1+binary.MaxVarintLen64+len(key)+len(payload))
	b = append(b, kind)
	b = binary.AppendUvarint(b, uint64(len(key)))
	b = append(b, key...)
	return append(b, payload...)
}

func parseBody(b []byte) (kind byte, key string, payload []byte, ok bool) {
	if len(b) < 1 {
		return 0, "", nil, false
	}
	kind = b[0]
	n, w := binary.Uvarint(b[1:])
	if w <= 0 || n > uint64(len(b)-1-w) {
		return 0, "", nil, false
	}
	key = string(b[1+w : 1+w+int(n)])
	return kind, key, b[1+w+int(n):], true
}

func sumPayload(raw []byte) []byte {
	p := binary.LittleEndian.AppendUint32(nil, crc32.Checksum(raw, crcTable))
	return binary.LittleEndian.AppendUint64(p, uint64(len(raw)))
}

func sumMatches(payload, raw []byte) bool {
	return len(payload) == 12 && raw != nil &&
		binary.LittleEndian.Uint64(payload[4:]) == uint64(len(raw)) &&
		binary.LittleEndian.Uint32(payload) == crc32.Checksum(raw, crcTable)
}

// frame returns the on-disk record of body: the meta log framing, or the
// legacy key record (body must then be a key record).
func frame(body []byte, metaLog bool) []byte {
	if !metaLog {
		_, key, _, _ := parseBody(body)
		rec := binary.LittleEndian.AppendUint32(make([]byte, 0, len(key)+8), uint32(len(key)))
		rec = append(rec, key...)
		return binary.LittleEndian.AppendUint32(rec, crc32.Checksum([]byte(key), crcTable))
	}
	rec := binary.LittleEndian.AppendUint32(make([]byte, 0, len(body)+8), uint32(len(body)))
	rec = append(rec, body...)
	return binary.LittleEndian.AppendUint32(rec, crc32.Checksum(body, crcTable))
}

// readSegment calls fn for every record of a WAL segment (key records for
// a legacy segment) up to a torn tail. metaLog reports the segment format.
func readSegment(path string, fn func(kind byte, key string, payload []byte)) (metaLog bool, err error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if !bytes.HasPrefix(raw, []byte(walMagic)) {
		for len(raw) >= 8 {
			n := binary.LittleEndian.Uint32(raw)
			if uint64(n) > uint64(len(raw)-8) {
				break // torn tail
			}
			key := raw[4 : 4+n]
			if crc32.Checksum(key, crcTable) != binary.LittleEndian.Uint32(raw[4+n:]) {
				break
			}
			fn(recKey, string(key), nil)
			raw = raw[8+n:]
		}
		return false, nil
	}
	raw = raw[len(walMagic):]
	for len(raw) >= 8 {
		n := binary.LittleEndian.Uint32(raw)
		if uint64(n) > uint64(len(raw)-8) {
			break
		}
		body := raw[4 : 4+n]
		if crc32.Checksum(body, crcTable) != binary.LittleEndian.Uint32(raw[4+n:]) {
			break
		}
		kind, key, payload, ok := parseBody(body)
		if !ok {
			break
		}
		fn(kind, key, payload)
		raw = raw[8+n:]
	}
	return true, nil
}

// walSegments returns the sequence numbers of the WAL segments in dir.
func walSegments(dir string) ([]uint64, error) {
	ents, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var segs []uint64
	for _, e := range ents {
		if seq, ok := seqOf(e.Name(), "wal-", ".log"); ok {
			segs = append(segs, seq)
		}
	}
	sort.Slice(segs, func(i, j int) bool { return segs[i] < segs[j] })
	return segs, nil
}

// replay applies the meta log of dir (before anything else reads the
// index or the metadata). For each key, the last record that was not
// aborted decides: new metadata is written if meta.json differs, a removal
// is redone, and a separately synced meta.json is checked (when it did not
// reach the disk, the record before it decides). Then the file system is
// made durable and the segments are rewritten as key records, which the
// usual recovery reads. It returns the number of keys changed.
func replay(dir string, o Options) (int, error) {
	segs, err := walSegments(dir)
	if err != nil || len(segs) == 0 {
		return 0, err
	}
	type rec struct {
		kind    byte
		payload []byte
	}
	stacks := map[string][]rec{}
	var logs []uint64
	for _, seq := range segs {
		records := 0
		ml, err := readSegment(walPath(dir, seq), func(kind byte, key string, payload []byte) {
			records++
			st := stacks[key]
			switch kind {
			case recKey:
				st = append(st[:0], rec{kind: recKey}) // what came before is on disk
			case recAbort:
				if len(st) > 0 {
					st = st[:len(st)-1]
				}
			default:
				st = append(st, rec{kind, payload})
			}
			stacks[key] = st
		})
		if err != nil {
			return 0, err
		}
		if ml && records > 0 { // an empty segment holds nothing to replay
			logs = append(logs, seq)
		}
	}
	if len(logs) == 0 {
		return 0, nil
	}
	if o.ReadMeta == nil || o.ApplyMeta == nil {
		return 0, errors.New("kindex: the WAL holds metadata changes and replaying them needs Options.ReadMeta and ApplyMeta")
	}
	keys := make([]string, 0, len(stacks))
	for k, st := range stacks {
		if len(st) > 0 && st[len(st)-1].kind != recKey {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	changed := 0
	for _, k := range keys {
		st := stacks[k]
		cur, err := o.ReadMeta(k)
		if err != nil {
			return changed, fmt.Errorf("kindex: replay %q: %w", k, err)
		}
	walk:
		for i := len(st) - 1; i >= 0; i-- {
			r := st[i]
			switch r.kind {
			case recKey:
				break walk
			case recMeta:
				if !bytes.Equal(cur, r.payload) {
					if err := o.ApplyMeta(k, r.payload); err != nil {
						return changed, fmt.Errorf("kindex: replay %q: %w", k, err)
					}
					changed++
				}
				break walk
			case recGone:
				if cur != nil {
					if err := o.ApplyMeta(k, nil); err != nil {
						return changed, fmt.Errorf("kindex: replay %q: %w", k, err)
					}
					changed++
				}
				break walk
			case recSum:
				if sumMatches(r.payload, cur) {
					break walk
				}
				// That change did not reach the disk (it was not
				// acknowledged): the record before it decides.
			}
		}
	}
	if o.Durable != nil {
		if err := o.Durable(); err != nil {
			return changed, fmt.Errorf("kindex: replay: %w", err)
		}
	}
	for _, seq := range logs {
		if err := rewriteKeys(dir, seq, o.Fsync); err != nil {
			return changed, err
		}
	}
	return changed, nil
}

// rewriteKeys replaces a meta log segment by a legacy segment of the keys
// it names (its metadata is on disk now).
func rewriteKeys(dir string, seq uint64, fsync bool) error {
	path := walPath(dir, seq)
	var out []byte
	ml, err := readSegment(path, func(_ byte, key string, _ []byte) {
		out = append(out, frame(recBody(recKey, key, nil), false)...)
	})
	if err != nil || !ml {
		return err
	}
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(out)
	if err == nil && fsync {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	if fsync {
		// Segments are rewritten oldest first; each rename is durable
		// before the next, so a newer segment is never plain while an
		// older one still carries metadata.
		return syncDir(dir)
	}
	return nil
}

// syncDir makes the entries of a directory durable (not possible on
// Windows, where the meta log is not used).
func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = f.Sync()
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// LogMeta records the new meta.json of key (at most MetaLogMax bytes)
// before it is written. With the meta log, the writer then writes
// meta.json without its own fsync.
func (x *Index) LogMeta(key string, raw []byte) (Ticket, error) {
	if !x.o.MetaLog {
		return Ticket{}, errors.New("kindex: the meta log is off")
	}
	if len(raw) > MetaLogMax {
		return Ticket{}, fmt.Errorf("kindex: metadata of %d bytes is too large for the meta log", len(raw))
	}
	return x.log(recBody(recMeta, key, raw))
}

// LogGone records that key's meta.json is about to be removed.
func (x *Index) LogGone(key string) (Ticket, error) {
	if !x.o.MetaLog {
		return Ticket{}, errors.New("kindex: the meta log is off")
	}
	return x.log(recBody(recGone, key, nil))
}

// LogSum records the checksum of a meta.json the writer writes and syncs
// on its own (too large for the log).
func (x *Index) LogSum(key string, raw []byte) (Ticket, error) {
	if !x.o.MetaLog {
		return Ticket{}, errors.New("kindex: the meta log is off")
	}
	return x.log(recBody(recSum, key, sumPayload(raw)))
}

// Abort records that the change of a ticket did not happen (its writer
// failed after logging it), so a replay ignores it.
func (x *Index) Abort(t Ticket) error {
	x.walMu.Lock()
	defer x.walMu.Unlock()
	defer x.releaseLocked(t)
	if !x.o.MetaLog || t.body == nil {
		return nil // a key record: recovery reads the disk anyway
	}
	_, key, _, _ := parseBody(t.body)
	_, err := x.appendLocked(recBody(recAbort, key, nil), true)
	return err
}

// releaseLocked ends a ticket: its segment may then be checkpointed.
func (x *Index) releaseLocked(t Ticket) {
	if !t.open {
		return
	}
	if x.open[t.seg]--; x.open[t.seg] <= 0 {
		delete(x.open, t.seg)
		x.walCond.Broadcast()
	}
}

// makeDurable returns once the changes logged in the segments before upto
// are on disk: it waits for the writers of those segments, then makes the
// file system durable if any of them carried metadata.
func (x *Index) makeDurable(upto uint64) error {
	x.walMu.Lock()
	for {
		busy := false
		for seq := range x.open {
			if seq < upto {
				busy = true
				break
			}
		}
		if !busy {
			break
		}
		x.walCond.Wait()
	}
	need := false
	for seq := range x.payload {
		if seq < upto {
			need = true
		}
	}
	x.walMu.Unlock()
	if !need {
		return nil
	}
	if x.o.Durable == nil {
		return errors.New("kindex: the meta log needs Options.Durable")
	}
	if err := x.o.Durable(); err != nil {
		return err
	}
	x.walMu.Lock()
	for seq := range x.payload {
		if seq < upto {
			delete(x.payload, seq)
			x.rewrite = append(x.rewrite, seq)
		}
	}
	x.walMu.Unlock()
	return nil
}

// Checkpoint makes the metadata changes logged so far durable and rewrites
// their segments as key records, so the log stays short. It runs in the
// background every few seconds and when a segment grows large.
func (x *Index) Checkpoint() error {
	if !x.o.MetaLog {
		return nil
	}
	x.ckMu.Lock()
	defer x.ckMu.Unlock()
	x.walMu.Lock()
	x.mu.Lock()
	if x.payload[x.walSeq] && x.walOpen {
		if err := x.openWAL(); err != nil {
			x.mu.Unlock()
			x.walMu.Unlock()
			return err
		}
	}
	upto := x.walSeq
	x.mu.Unlock()
	x.walMu.Unlock()
	if err := x.makeDurable(upto); err != nil {
		return err
	}
	x.walMu.Lock()
	segs := x.rewrite
	x.rewrite = nil
	x.walMu.Unlock()
	sort.Slice(segs, func(i, j int) bool { return segs[i] < segs[j] })
	for i, seq := range segs {
		if err := rewriteKeys(x.dir, seq, x.o.Fsync); err != nil {
			x.walMu.Lock()
			x.rewrite = append(x.rewrite, segs[i:]...)
			x.walMu.Unlock()
			return err
		}
	}
	return nil
}

// checkpointer runs Checkpoint until stop is closed.
func (x *Index) checkpointer() {
	defer x.bg.Done()
	t := time.NewTicker(checkpointEvery)
	defer t.Stop()
	for {
		select {
		case <-x.stop:
			return
		case <-t.C:
		case <-x.kick:
		}
		if err := x.Checkpoint(); err != nil {
			x.o.Log.Error("meta log checkpoint failed", "dir", x.dir, "err", err)
		}
	}
}
