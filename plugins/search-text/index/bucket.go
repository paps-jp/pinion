// SPDX-License-Identifier: MIT OR Apache-2.0

// Package index keeps the N-gram index of the buckets: one directory per
// bucket with immutable segment files (.ngp) and a manifest that lists
// them. Every IndexObjects call writes a small segment; the segments of a
// day are merged into one. The newest entry for a key wins, so a removal
// or a new version hides the older entries until a merge drops them.
//
// Files are written to a temporary name, synced and renamed, and the
// manifest is replaced the same way, so a crash leaves the previous state;
// files the manifest does not list are deleted when the bucket is opened.
// A damaged segment makes the bucket start over (the index is derived
// data: Pinion sends the objects again).
package index

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/paps-jp/pinion/plugins/search-text/extract"
	"github.com/paps-jp/pinion/plugins/search-text/ngram"
)

// manifestVersion is the version of manifest.json.
const manifestVersion = 1

// mergeAt is the number of segments of the current day that are merged
// before the day ends.
var mergeAt = 16

// Item is an object (or its removal) to index.
type Item struct {
	Key, VersionID, ETag, ContentType string
	Size, Modified                    int64
	Body                              []byte
	Removed                           bool
	Skipped                           string // not sent by Pinion (too-large, encrypted)
}

// Backfill is the progress of listing a bucket, stored with the items.
type Backfill struct {
	After string
	Done  bool
}

// Match is an object whose indexed contents hold a term.
type Match struct {
	Key, VersionID, ETag string
	// Field is the heaviest field the term appears in (checked against the
	// stored text when there is one, else where all its N-grams appear).
	Field    extract.Field
	Modified int64
	// Verified: the term was found in the stored text. Boundary: one of
	// its occurrences does not cut a word.
	Verified, Boundary bool
}

// SearchOptions controls a search.
type SearchOptions struct {
	// Verify drops candidates whose stored text does not hold the term
	// (documents without a stored text, or whose text was cut, are kept).
	Verify bool
	// Relevance orders by field, then boundary, then newest, then key
	// (default: key order).
	Relevance bool
}

// ApplyOptions controls indexing.
type ApplyOptions struct {
	// NoText does not keep the extracted text: no checks against the text
	// and no snippets for these documents, a smaller index.
	NoText bool
}

// ErrNoTerm reports a term without searchable tokens.
var ErrNoTerm = errors.New("the text: term has no two letters or digits in a row")

type segMeta struct {
	File  string `json:"file"`
	Level int    `json:"level"`
	Day   string `json:"day"` // UTC date the entries were written
	Docs  int    `json:"docs"`
}

type manifest struct {
	Version       int       `json:"version"`
	NextSeq       uint64    `json:"nextSeq"`
	Segments      []segMeta `json:"segments"`
	BackfillAfter string    `json:"backfillAfter,omitempty"`
	BackfillDone  bool      `json:"backfillDone,omitempty"`
	Updated       int64     `json:"updated,omitempty"`
}

type loc struct {
	seg *segment
	doc uint32
}

// Bucket is the index of one bucket.
type Bucket struct {
	name, dir string
	log       *slog.Logger
	now       func() time.Time

	write   sync.Mutex // serializes changes: Apply, merge swaps, resets
	mergeMu sync.Mutex // one merge at a time (its inputs stay open until it swaps)

	mu      sync.RWMutex
	man     manifest
	segs    []*segment // in manifest order, oldest first
	live    map[string]loc
	objects int64
	reasons map[string]int64
	gen     uint64
	seq     uint64 // the next segment number
	closed  bool
	merging bool
	// mergeNote explains why a merge waits.
	mergeNote string
	mergeWG   sync.WaitGroup

	cacheMu sync.Mutex
	cache   map[string]cached
}

type cached struct {
	gen uint64
	ms  []Match
}

func openBucket(name, dir string, log *slog.Logger, now func() time.Time) (*Bucket, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	b := &Bucket{name: name, dir: dir, log: log, now: now}
	b.reset()
	raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if errors.Is(err, os.ErrNotExist) {
		b.cleanup()
		return b, nil
	}
	if err != nil {
		return nil, err
	}
	var m manifest
	if err := json.Unmarshal(raw, &m); err != nil || m.Version != manifestVersion {
		b.log.Warn("text index manifest unreadable; rebuilding the index", "bucket", name)
		return b, b.startOver()
	}
	b.man.NextSeq, b.seq = m.NextSeq, m.NextSeq
	for _, sm := range m.Segments {
		s, err := openSegment(filepath.Join(dir, sm.File))
		if err != nil {
			for _, o := range b.segs {
				o.close()
			}
			b.log.Warn("text index segment unreadable; rebuilding the index", "bucket", name, "err", err)
			b.reset()
			return b, b.startOver()
		}
		b.segs = append(b.segs, s)
	}
	b.man = m
	for _, s := range b.segs {
		b.addLive(s)
	}
	b.cleanup()
	return b, nil
}

// startOver writes an empty manifest (keeping the segment numbers) and
// deletes the other files; the backfill is no longer done, so Pinion sends
// the objects again.
func (b *Bucket) startOver() error {
	b.man.NextSeq = b.seq
	if err := b.writeManifest(b.man); err != nil {
		return err
	}
	b.cleanup()
	return nil
}

// reset empties the in-memory state (callers hold the locks or own b).
func (b *Bucket) reset() {
	b.man = manifest{Version: manifestVersion, NextSeq: b.man.NextSeq}
	b.segs = nil
	b.live = map[string]loc{}
	b.objects = 0
	b.reasons = map[string]int64{}
	b.gen++
}

// cleanup deletes files the manifest does not list.
func (b *Bucket) cleanup() {
	keep := map[string]bool{"manifest.json": true}
	for _, s := range b.man.Segments {
		keep[s.File] = true
	}
	ents, _ := os.ReadDir(b.dir)
	for _, e := range ents {
		if !keep[e.Name()] {
			os.Remove(filepath.Join(b.dir, e.Name()))
		}
	}
}

func (b *Bucket) count(d *Doc, sign int64) {
	switch d.Kind {
	case KindDoc:
		b.objects += sign
	case KindSkipped:
		b.reasons[d.Reason] += sign
		if b.reasons[d.Reason] == 0 {
			delete(b.reasons, d.Reason)
		}
	}
}

// addLive makes the entries of a new (newest) segment the live ones.
func (b *Bucket) addLive(s *segment) {
	for i := range s.docs {
		d := &s.docs[i]
		if old, ok := b.live[d.Key]; ok {
			b.count(&old.seg.docs[old.doc], -1)
		}
		b.live[d.Key] = loc{s, uint32(i)}
		b.count(d, +1)
	}
}

func (b *Bucket) writeManifest(m manifest) error {
	raw, _ := json.MarshalIndent(m, "", " ")
	p := filepath.Join(b.dir, "manifest.json")
	tmp := p + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(raw); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// ReasonExtractFailed marks an object whose extraction failed (a bug in an
// extractor, or content it cannot handle): it is skipped, never retried
// until it changes, so it cannot hold up the objects behind it.
const ReasonExtractFailed = "extract-failed"

// Extractor takes the text out of an object (the plugin sets it to a
// sandbox that reads complex formats in a worker process).
var Extractor = extract.Extract

type tf struct {
	field uint8
	count uint16
}

// tokenize extracts an object's text and returns its tokens, or the reason
// it is skipped. A panic while extracting skips the object.
func tokenize(it Item) (toks map[ngram.Token]tf, texts []extract.Text, reason string) {
	defer func() {
		if recover() != nil {
			toks, texts, reason = nil, nil, ReasonExtractFailed
		}
	}()
	texts, err := Extractor(it.ContentType, it.Key, it.Body)
	var se *extract.SkipError
	if errors.As(err, &se) {
		return nil, nil, se.Reason
	}
	if err != nil {
		return nil, nil, ReasonExtractFailed
	}
	toks = map[ngram.Token]tf{}
	for _, t := range texts {
		f := uint8(t.Field)
		ngram.Tokens(t.S, func(tok ngram.Token) {
			e := toks[tok]
			e.field = max(e.field, f)
			if e.count < 65535 {
				e.count++
			}
			toks[tok] = e
		})
	}
	if len(toks) == 0 {
		return nil, nil, extract.ReasonEmpty
	}
	return toks, texts, ""
}

// keepTexts cuts texts to MaxStoredText bytes in all (at a character
// boundary); it reports whether it cut.
func keepTexts(ts []extract.Text) ([]extract.Text, bool) {
	left := MaxStoredText
	for i, t := range ts {
		if len(t.S) <= left {
			left -= len(t.S)
			continue
		}
		cut := t.S[:left]
		for len(cut) > 0 && !utf8.ValidString(cut) {
			cut = cut[:len(cut)-1]
		}
		out := append(append([]extract.Text(nil), ts[:i]...), extract.Text{Field: t.Field, S: cut})
		return out, true
	}
	return ts, false
}

// build turns items into the documents and sorted rows of a segment.
func build(items []Item, o ApplyOptions) ([]Doc, []Row) {
	last := map[string]int{}
	for i, it := range items {
		last[it.Key] = i
	}
	idx := make([]int, 0, len(last))
	for _, i := range last {
		idx = append(idx, i)
	}
	sort.Slice(idx, func(a, c int) bool { return items[idx[a]].Key < items[idx[c]].Key })
	docs := make([]Doc, 0, len(idx))
	var rows []Row
	for _, i := range idx {
		it := items[i]
		d := Doc{Key: it.Key, VersionID: it.VersionID, ETag: it.ETag, Modified: it.Modified, Size: it.Size, Extractor: extract.Version}
		switch {
		case it.Removed:
			d.Kind = KindRemoved
		case it.Skipped != "":
			d.Kind, d.Reason = KindSkipped, it.Skipped
		default:
			toks, texts, reason := tokenize(it)
			if reason != "" {
				d.Kind, d.Reason = KindSkipped, reason
				break
			}
			if !o.NoText {
				kept, cut := keepTexts(texts)
				d.rec, d.TextCut = encodeTexts(kept), cut
			}
			doc := uint32(len(docs))
			for tok, e := range toks {
				rows = append(rows, Row{Tok: tok, Doc: doc, Field: e.field, Count: e.count})
			}
		}
		docs = append(docs, d)
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Tok != rows[j].Tok {
			return rows[i].Tok < rows[j].Tok
		}
		return rows[i].Doc < rows[j].Doc
	})
	return docs, rows
}

func (b *Bucket) day() string { return b.now().UTC().Format(time.DateOnly) }

// Apply indexes items (a later item for the same key wins) and stores the
// backfill progress with them.
func (b *Bucket) Apply(items []Item, bf *Backfill) error {
	return b.ApplyWith(items, bf, ApplyOptions{})
}

// ApplyWith is Apply with options.
func (b *Bucket) ApplyWith(items []Item, bf *Backfill, o ApplyOptions) error {
	b.write.Lock()
	defer b.write.Unlock()
	if b.isClosed() {
		return errors.New("the bucket index was dropped")
	}
	var seg *segment
	var meta segMeta
	if len(items) > 0 {
		docs, rows := build(items, o)
		seq := b.allocSeq()
		meta = segMeta{File: fmt.Sprintf("seg-%016x.ngp", seq), Level: 0, Day: b.day(), Docs: len(docs)}
		path := filepath.Join(b.dir, meta.File)
		tmp := path + ".tmp"
		if err := writeSegment(tmp, docs, rows); err != nil {
			os.Remove(tmp)
			return err
		}
		if err := os.Rename(tmp, path); err != nil {
			os.Remove(tmp)
			return err
		}
		s, err := openSegment(path)
		if err != nil {
			os.Remove(path)
			return err
		}
		seg = s
	}
	b.mu.Lock()
	m := b.man
	m.Segments = append([]segMeta(nil), m.Segments...)
	if seg != nil {
		m.Segments = append(m.Segments, meta)
	}
	m.NextSeq = b.seq
	if bf != nil {
		m.BackfillAfter, m.BackfillDone = bf.After, bf.Done
	}
	m.Updated = b.now().UnixNano()
	if err := b.writeManifest(m); err != nil {
		b.mu.Unlock()
		if seg != nil {
			seg.close()
			os.Remove(seg.path)
		}
		return err
	}
	b.man = m
	if seg != nil {
		b.segs = append(b.segs, seg)
		b.addLive(seg)
	}
	b.gen++
	start := !b.merging && b.mergeRun() != nil
	if start {
		b.merging = true
		b.mergeWG.Add(1)
	}
	b.mu.Unlock()
	if start {
		go b.mergeLoop()
	}
	return nil
}

// Maintain merges the segments of days that are over (call it now and
// then: a bucket that receives nothing merges nothing otherwise).
func (b *Bucket) Maintain() {
	b.mu.Lock()
	start := !b.closed && !b.merging && b.mergeRun() != nil
	if start {
		b.merging = true
		b.mergeWG.Add(1)
	}
	b.mu.Unlock()
	if start {
		go b.mergeLoop()
	}
}

// allocSeq returns a new segment number.
func (b *Bucket) allocSeq() uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := b.seq
	b.seq++
	return n
}

func (b *Bucket) isClosed() bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.closed
}

// Search returns the live documents holding term, in key order.
func (b *Bucket) Search(term string) ([]Match, error) {
	return b.SearchWith(term, SearchOptions{})
}

// SearchWith returns the live documents holding term.
func (b *Bucket) SearchWith(term string, o SearchOptions) ([]Match, error) {
	toks := ngram.Query(term)
	if len(toks) == 0 {
		return nil, ErrNoTerm
	}
	return b.search(toks, ngram.Squeeze(term), o)
}

func (b *Bucket) search(toks []ngram.Token, sq string, o SearchOptions) ([]Match, error) {
	ck := fmt.Sprint(toks, o.Verify, o.Relevance, sq)
	b.mu.RLock()
	defer b.mu.RUnlock()
	b.cacheMu.Lock()
	if c, ok := b.cache[ck]; ok && c.gen == b.gen {
		b.cacheMu.Unlock()
		return c.ms, nil
	}
	b.cacheMu.Unlock()
	var out []Match
	for _, s := range b.segs {
		docs, fields, err := s.match(toks)
		if err != nil {
			go b.damaged(err)
			return nil, err
		}
		for i, d := range docs {
			e := &s.docs[d]
			if e.Kind != KindDoc {
				continue
			}
			if l := b.live[e.Key]; l.seg != s || l.doc != d {
				continue // a newer entry hides it
			}
			m := Match{Key: e.Key, VersionID: e.VersionID, ETag: e.ETag, Field: extract.Field(fields[i]), Modified: e.Modified}
			if o.Verify || o.Relevance {
				keep, err := check(s, d, sq, &m)
				if err != nil {
					go b.damaged(err)
					return nil, err
				}
				if !keep && o.Verify {
					continue
				}
			}
			out = append(out, m)
		}
	}
	if o.Relevance {
		sort.Slice(out, func(i, j int) bool { return better(&out[i], &out[j]) })
	} else {
		sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	}
	if len(out) <= 100_000 {
		b.cacheMu.Lock()
		if b.cache == nil || len(b.cache) >= 16 {
			b.cache = map[string]cached{}
		}
		b.cache[ck] = cached{b.gen, out}
		b.cacheMu.Unlock()
	}
	return out, nil
}

// maxHits bounds the occurrences looked at in one field.
const maxHits = 64

// check looks for the squeezed term in the stored text of document d and
// sets m's Verified, Boundary and Field. It reports false when the text
// does not hold the term (a missing or cut text keeps the candidate).
func check(s *segment, d uint32, sq string, m *Match) (bool, error) {
	texts, cut, err := s.text(d)
	if err != nil {
		return false, err
	}
	if texts == nil {
		return true, nil
	}
	found := false
	var field extract.Field
	for _, t := range texts {
		hits := ngram.Analyze(t.S).Find(sq, maxHits)
		if len(hits) == 0 {
			continue
		}
		if !found || t.Field > field {
			field = t.Field
		}
		found = true
		for _, h := range hits {
			if h.Boundary {
				m.Boundary = true
				break
			}
		}
	}
	if !found {
		return cut, nil
	}
	m.Verified, m.Field = true, field
	return true, nil
}

// better orders by relevance: heavier field, then a word boundary, then
// newer, then key.
func better(a, c *Match) bool {
	if a.Field != c.Field {
		return a.Field > c.Field
	}
	if a.Boundary != c.Boundary {
		return a.Boundary
	}
	if a.Modified != c.Modified {
		return a.Modified > c.Modified
	}
	return a.Key < c.Key
}

// Snippet is the text around a term.
type Snippet struct {
	Field extract.Field
	Parts []ngram.Part
}

// Snippets cuts, for each key, the text around the first occurrence of
// term in the heaviest field that holds it (context characters on each
// side). Keys without a stored text, or whose text does not hold the
// term, get none.
func (b *Bucket) Snippets(keys []string, term string, context int) (map[string]Snippet, error) {
	sq := ngram.Squeeze(term)
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := map[string]Snippet{}
	for _, k := range keys {
		l, ok := b.live[k]
		if !ok || l.seg.docs[l.doc].Kind != KindDoc {
			continue
		}
		texts, _, err := l.seg.text(l.doc)
		if err != nil {
			go b.damaged(err)
			return nil, err
		}
		var best *Snippet
		for _, t := range texts {
			if best != nil && t.Field <= best.Field {
				continue
			}
			a := ngram.Analyze(t.S)
			hits := a.Find(sq, maxHits)
			if len(hits) == 0 {
				continue
			}
			best = &Snippet{Field: t.Field, Parts: a.Snippet(hits, 0, context)}
		}
		if best != nil {
			out[k] = *best
		}
	}
	return out, nil
}

// damaged starts the index over after a damaged segment was read: Pinion
// sends the objects again because the backfill is no longer done.
func (b *Bucket) damaged(err error) {
	b.write.Lock()
	defer b.write.Unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	b.log.Warn("text index damaged; rebuilding it", "bucket", b.name, "err", err)
	for _, s := range b.segs {
		s.close()
		forgetCaches(s)
	}
	b.reset()
	if err := b.startOver(); err != nil {
		b.log.Warn("text index not reset", "bucket", b.name, "err", err)
	}
}

// Status is the state of a bucket's index.
type Status struct {
	Objects       int64
	Skipped       map[string]int64
	BackfillAfter string
	BackfillDone  bool
	Updated       int64
	DiskBytes     int64
	Segments      int
	// Retry counts skipped objects the current extractors may handle
	// (skipped by an older version for a retryable reason).
	Retry int64
	// MergeNote explains a merge that waits (for example for disk space).
	MergeNote string
}

// Status returns the state of the index.
func (b *Bucket) Status() Status {
	b.mu.RLock()
	defer b.mu.RUnlock()
	st := Status{Objects: b.objects, Skipped: map[string]int64{}, BackfillAfter: b.man.BackfillAfter,
		BackfillDone: b.man.BackfillDone, Updated: b.man.Updated, Segments: len(b.segs)}
	for r, n := range b.reasons {
		st.Skipped[r] = n
	}
	for _, s := range b.segs {
		st.DiskBytes += s.size
	}
	for _, l := range b.live {
		if d := &l.seg.docs[l.doc]; retry(d) {
			st.Retry++
		}
	}
	st.MergeNote = b.mergeNote
	return st
}

// retry reports a skipped entry the current extractors may handle.
func retry(d *Doc) bool {
	return d.Kind == KindSkipped && d.Extractor < extract.Version && extract.Retryable(d.Reason)
}

// SkippedItem is an object that is not indexed.
type SkippedItem struct {
	Key, Reason string
}

// ListSkipped lists, in key order after the key after, the objects not
// indexed (only for reason, when set; only those the current extractors
// may handle, with retryOnly).
func (b *Bucket) ListSkipped(reason string, retryOnly bool, after string, limit int) ([]SkippedItem, bool) {
	b.mu.RLock()
	var out []SkippedItem
	for k, l := range b.live {
		d := &l.seg.docs[l.doc]
		if d.Kind != KindSkipped || k <= after || reason != "" && d.Reason != reason || retryOnly && !retry(d) {
			continue
		}
		out = append(out, SkippedItem{k, d.Reason})
	}
	b.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	if limit <= 0 {
		limit = 1000
	}
	if len(out) > limit {
		return out[:limit], true
	}
	return out, false
}

// close closes the segments; the bucket cannot be used afterwards. A
// running merge is waited for (it gives up when it sees the bucket closed).
func (b *Bucket) close() {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	b.mu.Unlock()
	b.mergeWG.Wait()
	b.write.Lock()
	defer b.write.Unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, s := range b.segs {
		s.close()
		forgetCaches(s)
	}
	b.segs = nil
}

// ---------------------------------------------------------------- merging

// mergeRun returns the bounds [i, j) of the next segments to merge: two or
// more segments of the same day, when the day is over or there are
// mergeAt of them (b.mu held), or nil.
func (b *Bucket) mergeRun() []int {
	r, _ := b.nextRun()
	return r
}

// nextRun returns the next run to merge and the Day of its result: the
// segments of a day (level 1), or the day segments of a month that is
// over (level 2, Day "YYYY-MM").
func (b *Bucket) nextRun() ([]int, string) {
	today := b.day()
	ss := b.man.Segments
	for i := 0; i < len(ss); {
		j := i + 1
		for j < len(ss) && ss[j].Day == ss[i].Day {
			j++
		}
		if n := j - i; n >= 2 && (ss[i].Day < today || n >= mergeAt) {
			return []int{i, j}, ss[i].Day
		}
		i = j
	}
	month := today[:7]
	for i := 0; i < len(ss); {
		m := ss[i].Day[:min(7, len(ss[i].Day))]
		j := i + 1
		for j < len(ss) && ss[j].Day[:min(7, len(ss[j].Day))] == m && ss[j].Level >= 1 {
			j++
		}
		if j-i >= 2 && ss[i].Level >= 1 && m < month {
			return []int{i, j}, m
		}
		i = j
	}
	return nil, ""
}

func (b *Bucket) mergeLoop() {
	defer b.mergeWG.Done()
	defer func() {
		b.mu.Lock()
		b.merging = false
		b.mu.Unlock()
	}()
	for {
		ok, err := b.mergeOnce()
		if err != nil {
			b.log.Warn("text index merge failed", "bucket", b.name, "err", err)
			if errors.Is(err, ErrCorrupt) && !b.isClosed() {
				b.damaged(err)
			}
			return
		}
		if !ok {
			return
		}
	}
}

// MergeNow merges what can be merged (tests).
func (b *Bucket) MergeNow() error {
	for {
		ok, err := b.mergeOnce()
		if err != nil || !ok {
			return err
		}
	}
}

// mergeOnce merges one run of segments; it reports whether it did.
func (b *Bucket) mergeOnce() (bool, error) {
	b.mergeMu.Lock()
	defer b.mergeMu.Unlock()
	b.mu.Lock()
	run, day := b.nextRun()
	if run == nil || b.closed {
		b.mu.Unlock()
		return false, nil
	}
	i, j := run[0], run[1]
	ins := append([]*segment(nil), b.segs[i:j]...)
	first := i == 0 // nothing older: removals need not be kept
	level := 1
	if len(day) == 7 {
		level = 2 // a month
	}
	var need int64
	for _, s := range ins {
		need += s.size
	}
	if free, ok := freeSpace(b.dir); ok && free < need+need/4 {
		b.mergeNote = fmt.Sprintf("a merge waits for disk space: %d bytes free, about %d needed", free, need+need/4)
		b.mu.Unlock()
		return false, nil
	}
	b.mergeNote = ""
	seq := b.seq
	b.seq++
	// Keep, of the run's entries, the live ones.
	keep := make([][]int32, len(ins))
	var docs []Doc
	var gone []string // removals dropped from the first run
	for k, s := range ins {
		keep[k] = make([]int32, len(s.docs))
		for d := range s.docs {
			keep[k][d] = -1
			e := &s.docs[d]
			if l := b.live[e.Key]; l.seg != s || l.doc != uint32(d) {
				continue
			}
			if first && e.Kind == KindRemoved {
				gone = append(gone, e.Key)
				continue
			}
			keep[k][d] = int32(len(docs))
			docs = append(docs, *e)
		}
	}
	b.mu.Unlock()

	name := fmt.Sprintf("seg-%016x.ngp", seq)
	path := filepath.Join(b.dir, name)
	tmp := path + ".tmp"
	if err := mergeSegments(tmp, ins, keep, docs); err != nil {
		os.Remove(tmp)
		return false, err
	}

	b.write.Lock()
	defer b.write.Unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		os.Remove(tmp)
		return false, nil
	}
	at := indexOf(b.segs, ins[0])
	if at < 0 || !sameRun(b.segs[at:], ins) {
		os.Remove(tmp)
		return false, nil
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return false, err
	}
	out, err := openSegment(path)
	if err != nil {
		os.Remove(path)
		return false, err
	}
	m := b.man
	m.Segments = append(append(append([]segMeta(nil), m.Segments[:at]...), segMeta{File: name, Level: level, Day: day, Docs: len(docs)}), m.Segments[at+len(ins):]...)
	m.NextSeq = b.seq
	if err := b.writeManifest(m); err != nil {
		out.close()
		os.Remove(path)
		return false, err
	}
	b.man = m
	in := map[*segment]bool{}
	for _, s := range ins {
		in[s] = true
	}
	for d := range out.docs {
		k := out.docs[d].Key
		if l, ok := b.live[k]; ok && in[l.seg] {
			b.live[k] = loc{out, uint32(d)}
		}
	}
	for _, k := range gone {
		if l, ok := b.live[k]; ok && in[l.seg] {
			delete(b.live, k) // a removal: nothing older to hide
		}
	}
	b.segs = append(append(append([]*segment(nil), b.segs[:at]...), out), b.segs[at+len(ins):]...)
	b.gen++
	for _, s := range ins {
		s.close()
		forgetCaches(s)
		os.Remove(s.path)
	}
	return true, nil
}

func indexOf(ss []*segment, s *segment) int {
	for i, x := range ss {
		if x == s {
			return i
		}
	}
	return -1
}

func sameRun(ss, run []*segment) bool {
	if len(ss) < len(run) {
		return false
	}
	for i := range run {
		if ss[i] != run[i] {
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------- store

// Store holds the indexes of the buckets in a directory.
type Store struct {
	dir string
	log *slog.Logger
	// Now is the clock (tests).
	Now func() time.Time

	mu      sync.Mutex
	buckets map[string]*Bucket
}

// Open opens (or creates) a store.
func Open(dir string, log *slog.Logger) (*Store, error) {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return &Store{dir: dir, log: log, Now: time.Now, buckets: map[string]*Bucket{}}, nil
}

// dirName keeps bucket names from clashing with names an operating system
// reserves (con, nul, ...).
func dirName(bucket string) string { return "b-" + bucket }

func validBucket(name string) bool {
	if name == "" || len(name) > 255 || name == "." || name == ".." {
		return false
	}
	return !strings.ContainsAny(name, `/\:*?"<>|`+"\x00")
}

// Bucket returns the index of a bucket; with create false it returns nil
// when there is none.
func (s *Store) Bucket(name string, create bool) (*Bucket, error) {
	if !validBucket(name) {
		return nil, fmt.Errorf("invalid bucket name %q", name)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if b, ok := s.buckets[name]; ok {
		return b, nil
	}
	dir := filepath.Join(s.dir, dirName(name))
	if !create {
		if _, err := os.Stat(dir); err != nil {
			return nil, nil
		}
	}
	b, err := openBucket(name, dir, s.log, func() time.Time { return s.Now() })
	if err != nil {
		return nil, err
	}
	s.buckets[name] = b
	return b, nil
}

// Names lists the buckets with an index.
func (s *Store) Names() []string {
	ents, _ := os.ReadDir(s.dir)
	var out []string
	for _, e := range ents {
		if n, ok := strings.CutPrefix(e.Name(), "b-"); ok && e.IsDir() {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

// Drop deletes a bucket's index.
func (s *Store) Drop(name string) error {
	if !validBucket(name) {
		return fmt.Errorf("invalid bucket name %q", name)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if b, ok := s.buckets[name]; ok {
		b.close()
		delete(s.buckets, name)
	}
	return os.RemoveAll(filepath.Join(s.dir, dirName(name)))
}

// Maintain merges, in every open bucket, the segments of days that are over.
func (s *Store) Maintain() {
	s.mu.Lock()
	bs := make([]*Bucket, 0, len(s.buckets))
	for _, b := range s.buckets {
		bs = append(bs, b)
	}
	s.mu.Unlock()
	for _, b := range bs {
		b.Maintain()
	}
}

// Close closes every bucket.
func (s *Store) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for n, b := range s.buckets {
		b.close()
		delete(s.buckets, n)
	}
}
