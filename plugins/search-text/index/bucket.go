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
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"slices"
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

// mergeAt is the number of segments of about the same size, of the
// current day, that are merged before the day ends. A merge leaves a
// segment about mergeAt times larger, so a byte written during the day is
// rewritten once per size tier (about log16 of the day's size over
// mergeFloor), then once more when the day is over.
var mergeAt = 16

// mergeFloor is the size below which segments count as one size tier.
var mergeFloor int64 = 1 << 20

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

// Match is a document whose indexed contents hold a term: an object, or a
// document of a bundle object (DocKey set).
type Match struct {
	Key, VersionID, ETag string
	// The document of a bundle: key, group, time, line, attributes.
	DocKey, Group, Attrs string
	Time                 int64
	Line                 uint32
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
	// Dedupe keeps, of the documents of bundles with the same key, the
	// newest (by time, then the object's modification time).
	Dedupe bool
	// From and To keep only the documents whose time (their own, else
	// their object's) is in [From, To), before any check against the text
	// (Unix nanoseconds; 0: no bound).
	From, To int64
	// Deadline, when set, stops the checks against the text at that time
	// with ErrTooSlow.
	Deadline time.Time
}

// ErrTooSlow reports checks against the text that did not end before the
// deadline.
var ErrTooSlow = errors.New("checking the text took too long")

// checkBatch is the number of candidates checked against their text
// between two takes of the bucket's lock: indexing goes on meanwhile.
const checkBatch = 256

// checkSlots bounds the searches that check against the text at once (they
// read and scan stored texts, the heavy part of a search).
var checkSlots = make(chan struct{}, 2)

// when is the time a document is ordered by: its own, else its object's.
func (m *Match) when() int64 {
	if m.Time != 0 {
		return m.Time
	}
	return m.Modified
}

// ApplyOptions controls indexing.
type ApplyOptions struct {
	// NoText does not keep the extracted text: no checks against the text
	// and no snippets for these documents, a smaller index.
	NoText bool
	// Bundles describes the objects that hold many documents.
	Bundles []extract.Bundle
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
	// Tokens is the version of the tokens (ngram.Version) the index was
	// made with; another version rebuilds it.
	Tokens int `json:"tokens,omitempty"`
	// KeyCheck is the check value of the key of an encrypted index
	// (crypt.go); an index made with another key, or plain, is rebuilt.
	KeyCheck string `json:"keyCheck,omitempty"`
}

// loc is where the entries of an object are: n entries from doc on.
type loc struct {
	seg *segment
	doc uint32
	n   uint32
}

func (l loc) holds(s *segment, d uint32) bool { return l.seg == s && d >= l.doc && d < l.doc+l.n }

// Bucket is the index of one bucket.
type Bucket struct {
	name, dir string
	log       *slog.Logger
	now       func() time.Time
	// key encrypts the index (nil: plain); kept while the bucket is open.
	key []byte

	write   sync.Mutex // serializes changes: Apply, merge swaps, resets
	mergeMu sync.Mutex // one merge at a time (its inputs stay open until it swaps)

	mu        sync.RWMutex
	man       manifest
	segs      []*segment // in manifest order, oldest first
	live      map[string]loc
	objects   int64
	documents int64 // documents of bundles
	reasons   map[string]int64
	gen       uint64
	seq       uint64 // the next segment number
	closed    bool
	merging   bool
	// mergeNote explains why a merge waits.
	mergeNote string
	mergeWG   sync.WaitGroup

	// retryKeys are the keys, in order, a listing of the objects to retry
	// goes through (listRetry); nil when none is under way.
	retryMu   sync.Mutex
	retryKeys []string

	cacheMu sync.Mutex
	cache   map[string]cached
	// pages keeps what page searches collected (SearchPage).
	pages map[string]*pageState
}

type cached struct {
	gen uint64
	ms  []Match
}

func openBucket(name, dir string, log *slog.Logger, now func() time.Time, key []byte) (*Bucket, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	b := &Bucket{name: name, dir: dir, log: log, now: now, key: key}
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
	if m.Tokens != ngram.Version {
		b.log.Warn("text index made with other tokens; rebuilding the index", "bucket", name, "tokens", m.Tokens, "now", ngram.Version)
		b.man.NextSeq, b.seq = m.NextSeq, m.NextSeq // new segment names stay new
		return b, b.startOver()
	}
	if m.KeyCheck != keyCheck(key) {
		switch {
		case m.KeyCheck == "":
			b.log.Warn("text index not encrypted; rebuilding it encrypted", "bucket", name)
		case len(key) == 0:
			b.log.Warn("text index encrypted, and the bucket's is not to be; rebuilding the index", "bucket", name)
		default:
			b.log.Warn("text index encrypted with another key; rebuilding the index", "bucket", name)
		}
		b.man.NextSeq, b.seq = m.NextSeq, m.NextSeq
		return b, b.startOver()
	}
	b.man.NextSeq, b.seq = m.NextSeq, m.NextSeq
	for _, sm := range m.Segments {
		s, err := openSegment(filepath.Join(dir, sm.File), key)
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
	b.man = manifest{Version: manifestVersion, NextSeq: b.man.NextSeq, Tokens: ngram.Version, KeyCheck: keyCheck(b.key)}
	b.segs = nil
	b.live = map[string]loc{}
	b.objects, b.documents = 0, 0
	b.reasons = map[string]int64{}
	b.changed()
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

// count adds an object's entries to the counters (sign -1 removes them).
func (b *Bucket) count(l loc, sign int64) {
	o := l.seg.object(l.doc)
	switch o.kind {
	case KindDoc:
		b.objects += sign
		if o.bundle {
			b.documents += sign * int64(l.n)
		}
	case KindSkipped:
		b.reasons[o.reason] += sign
		if b.reasons[o.reason] == 0 {
			delete(b.reasons, o.reason)
		}
	}
}

// objects calls fn for every object of a segment: its key and the range
// of its entries.
func objects(s *segment, fn func(key string, first, n uint32)) {
	for i := range s.objs {
		o := &s.objs[i]
		fn(o.key, o.first, o.n)
	}
}

// addLive makes the entries of a new (newest) segment the live ones.
func (b *Bucket) addLive(s *segment) {
	objects(s, func(key string, first, n uint32) {
		if old, ok := b.live[key]; ok {
			b.count(old, -1)
			old.seg.liveDocs -= int64(old.n)
		}
		l := loc{s, first, n}
		b.live[key] = l
		b.count(l, +1)
		s.liveDocs += int64(n)
	})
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
	toks = tokensOf(texts)
	if len(toks) == 0 {
		return nil, nil, extract.ReasonEmpty
	}
	return toks, texts, ""
}

// tokensOf returns the tokens of texts with their heaviest field and count.
func tokensOf(texts []extract.Text) map[ngram.Token]tf {
	toks := map[ngram.Token]tf{}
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
	return toks
}

// bundleDocs reads a bundle object into its documents, or the reason it
// is skipped.
func bundleDocs(bd *extract.Bundle, it Item) (docs []extract.Document, reason string) {
	defer func() {
		if recover() != nil {
			docs, reason = nil, ReasonExtractFailed
		}
	}()
	docs, _, err := extract.ReadBundle(bd, it.Body)
	var se *extract.SkipError
	if errors.As(err, &se) {
		return nil, se.Reason
	}
	if err != nil {
		return nil, ReasonExtractFailed
	}
	return docs, ""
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
		if !it.Removed && it.Skipped == "" && isNGT(it) {
			ndocs, err := readNGT(it.Body)
			if err != nil {
				d.Kind, d.Reason = KindSkipped, ReasonExtractFailed
				docs = append(docs, d)
				continue
			}
			for i, nd := range ndocs {
				e := d
				e.DocKey, e.Group, e.Time, e.Line, e.Attrs, e.Imported = nd.key, nd.group, nd.time, uint32(i+1), nd.attrs, true
				doc := uint32(len(docs))
				for k, tok := range nd.toks {
					rows = append(rows, Row{Tok: tok, Doc: doc, Field: nd.tfs[k].field, Count: nd.tfs[k].count})
				}
				docs = append(docs, e)
			}
			continue
		}
		if bd := extract.MatchBundle(o.Bundles, it.Key); bd != nil && !it.Removed && it.Skipped == "" {
			bdocs, reason := bundleDocs(bd, it)
			if reason != "" {
				d.Kind, d.Reason = KindSkipped, reason
				docs = append(docs, d)
				continue
			}
			for _, bdoc := range bdocs {
				e := d
				e.DocKey, e.Group, e.Time, e.Line, e.Attrs = bdoc.Key, bdoc.Group, bdoc.Time, uint32(bdoc.Line), bdoc.Attrs
				toks := tokensOf(bdoc.Texts)
				if !o.NoText && len(bdoc.Texts) > 0 {
					kept, cut := keepTexts(bdoc.Texts)
					e.rec, e.TextCut = encodeTexts(kept), cut
				}
				doc := uint32(len(docs))
				for tok, x := range toks {
					rows = append(rows, Row{Tok: tok, Doc: doc, Field: x.field, Count: x.count})
				}
				docs = append(docs, e)
			}
			continue
		}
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
		if err := writeSegment(tmp, docs, rows, b.key); err != nil {
			os.Remove(tmp)
			return err
		}
		if err := os.Rename(tmp, path); err != nil {
			os.Remove(tmp)
			return err
		}
		s, err := openSegment(path, b.key)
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
	b.changed()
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
	q, ok := queryOf(term)
	if !ok {
		return nil, ErrNoTerm
	}
	return b.search(q, ngram.Squeeze(term), o)
}

func (b *Bucket) search(q query, sq string, o SearchOptions) ([]Match, error) {
	for try := 0; ; try++ {
		out, err := b.searchOnce(q, sq, o)
		if errors.Is(err, errClosed) && try < 3 {
			continue // a merge replaced a segment while texts were checked
		}
		return out, err
	}
}

// candidate is a document to check against its text.
type candidate struct {
	s *segment
	d uint32
	m Match
}

func (b *Bucket) searchOnce(q query, sq string, o SearchOptions) ([]Match, error) {
	ck := fmt.Sprint(q.own, q.imp, q.same, o.Verify, o.Relevance, o.Dedupe, o.From, o.To, sq)
	b.mu.RLock()
	b.cacheMu.Lock()
	if c, ok := b.cache[ck]; ok && c.gen == b.gen {
		b.cacheMu.Unlock()
		b.mu.RUnlock()
		return c.ms, nil
	}
	b.cacheMu.Unlock()
	gen := b.gen
	cands, err := b.collectLocked(q, o.From, o.To)
	if err != nil {
		b.mu.RUnlock()
		return nil, err
	}
	// The documents and texts are read outside the lock: a merge must not
	// drop these segments meanwhile.
	held := append([]*segment(nil), b.segs...)
	for _, s := range held {
		s.hold()
	}
	defer func() {
		for _, s := range held {
			s.release()
		}
	}()
	b.mu.RUnlock()
	for i := range cands {
		// The entries of many documents are read from many chunks: that
		// counts against the deadline too.
		if i%checkBatch == 0 && !o.Deadline.IsZero() && time.Now().After(o.Deadline) {
			return nil, ErrTooSlow
		}
		c := &cands[i]
		e, err := c.s.entry(c.d)
		if err != nil {
			if !errors.Is(err, errClosed) {
				go b.damaged(err)
			}
			return nil, err
		}
		c.m = Match{Key: e.Key, VersionID: e.VersionID, ETag: e.ETag, Field: c.m.Field, Modified: e.Modified,
			DocKey: e.DocKey, Group: e.Group, Attrs: e.Attrs, Time: e.Time, Line: e.Line}
	}
	check := o.Verify || o.Relevance
	out := make([]Match, 0, len(cands))
	if check {
		ms, err := b.checkAll(cands, sq, o)
		if err != nil {
			return nil, err
		}
		out = ms
	} else {
		for i := range cands {
			out = append(out, cands[i].m)
		}
	}
	if o.Dedupe {
		out = dedupe(out)
	}
	if o.Relevance {
		sort.Slice(out, func(i, j int) bool { return better(&out[i], &out[j]) })
	} else {
		sort.Slice(out, func(i, j int) bool {
			if out[i].Key != out[j].Key {
				return out[i].Key < out[j].Key
			}
			return out[i].Line < out[j].Line
		})
	}
	if len(out) <= 100_000 {
		b.mu.RLock()
		if b.gen == gen { // nothing changed while texts were checked
			b.cacheMu.Lock()
			if b.cache == nil || len(b.cache) >= 16 {
				b.cache = map[string]cached{}
			}
			b.cache[ck] = cached{gen, out}
			b.cacheMu.Unlock()
		}
		b.mu.RUnlock()
	}
	return out, nil
}

// collectLocked returns the live documents that hold every token, within
// [from, to) when set, with only their field in m (b.mu held).
func (b *Bucket) collectLocked(q query, from, to int64) ([]candidate, error) {
	var cands []candidate
	err := b.eachLocked(q, from, to, func(s *segment, d uint32, f extract.Field) {
		cands = append(cands, candidate{s: s, d: d, m: Match{Field: f}})
	})
	return cands, err
}

// eachLocked calls fn with each live document that holds every token,
// within [from, to) when set, and the heaviest field they appear in
// (b.mu held). The documents of an object come one after another.
func (b *Bucket) eachLocked(q query, from, to int64, fn func(s *segment, d uint32, f extract.Field)) error {
	add := func(s *segment, toks []ngram.Token, imported int) error {
		docs, fields, err := s.match(toks)
		if err != nil {
			go b.damaged(err)
			return err
		}
		for i, d := range docs {
			ob := s.object(d)
			if ob.kind != KindDoc || !b.live[ob.key].holds(s, d) {
				continue // a newer entry hides it
			}
			if imported >= 0 && ob.imported != (imported == 1) {
				continue // found with the other kind of tokens
			}
			if t := s.when[d]; from != 0 && t < from || to != 0 && t >= to {
				continue
			}
			fn(s, d, extract.Field(fields[i]))
		}
		return nil
	}
	for _, s := range b.segs {
		if !s.imported || q.same {
			if err := add(s, q.own, -1); err != nil {
				return err
			}
			continue
		}
		if err := add(s, q.own, 0); err != nil {
			return err
		}
		if len(q.imp) > 0 {
			if err := add(s, q.imp, 1); err != nil {
				return err
			}
		}
	}
	return nil
}

// query is the tokens of a term: Pinion's (own), and those that find it in
// documents with imported tokens (imp), unless they are the same (same).
type query struct {
	own, imp []ngram.Token
	same     bool
}

// queryOf cuts a term both ways; it reports false when the term has no
// tokens of Pinion's.
func queryOf(term string) (query, bool) {
	q := query{own: ngram.Query(term)}
	if len(q.own) == 0 {
		return q, false
	}
	// A 3-character window implies its 2-character windows in imported
	// documents too.
	all := ngram.QueryImported(term)
	implied := map[ngram.Token]bool{}
	for _, t := range all {
		if !t.IsWord() && t >= 1<<42 {
			implied[t>>21] = true
			implied[t&(1<<42-1)] = true
		}
	}
	for _, t := range all {
		if !implied[t] {
			q.imp = append(q.imp, t)
		}
	}
	q.same = slices.Equal(q.own, q.imp)
	return q, true
}

// checkAll checks candidates against their stored text, a batch at a time
// under the bucket's lock (so indexing is not held up), and returns the
// ones kept. Segments stay readable until a merge closes them; a read of a
// closed one is errClosed, and the search starts again.
func (b *Bucket) checkAll(cands []candidate, sq string, o SearchOptions) ([]Match, error) {
	var wait <-chan time.Time
	if !o.Deadline.IsZero() {
		t := time.NewTimer(time.Until(o.Deadline))
		defer t.Stop()
		wait = t.C
	}
	select {
	case checkSlots <- struct{}{}:
	case <-wait:
		return nil, ErrTooSlow
	}
	defer func() { <-checkSlots }()
	out := make([]Match, 0, len(cands))
	for i := 0; i < len(cands); i += checkBatch {
		if !o.Deadline.IsZero() && time.Now().After(o.Deadline) {
			return nil, ErrTooSlow
		}
		b.mu.RLock()
		for k := i; k < min(i+checkBatch, len(cands)); k++ {
			c := &cands[k]
			keep, err := check(c.s, c.d, sq, &c.m)
			if err != nil {
				b.mu.RUnlock()
				if !errors.Is(err, errClosed) {
					go b.damaged(err)
				}
				return nil, err
			}
			if keep || !o.Verify {
				out = append(out, c.m)
			}
		}
		b.mu.RUnlock()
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

// Better reports whether a comes before c in relevance order.
func Better(a, c *Match) bool { return better(a, c) }

// better orders by relevance: heavier field, then a word boundary, then
// newer, then key and line.
func better(a, c *Match) bool {
	if a.Field != c.Field {
		return a.Field > c.Field
	}
	if a.Boundary != c.Boundary {
		return a.Boundary
	}
	if wa, wc := a.when(), c.when(); wa != wc {
		return wa > wc
	}
	if a.Key != c.Key {
		return a.Key < c.Key
	}
	return a.Line < c.Line
}

// dedupe keeps, of the bundle documents with the same key, the newest (by
// their time, else their object's modification time, then the later object
// and line: what a page search decides from the columns in memory).
func dedupe(ms []Match) []Match {
	best := map[string]int{}
	for i := range ms {
		if ms[i].DocKey == "" {
			continue
		}
		j, ok := best[ms[i].DocKey]
		if !ok || newer(&ms[i], &ms[j]) {
			best[ms[i].DocKey] = i
		}
	}
	out := ms[:0:0]
	for i := range ms {
		if ms[i].DocKey == "" || best[ms[i].DocKey] == i {
			out = append(out, ms[i])
		}
	}
	return out
}

func newer(a, c *Match) bool {
	if wa, wc := a.when(), c.when(); wa != wc {
		return wa > wc
	}
	if a.Key != c.Key {
		return a.Key > c.Key
	}
	return a.Line > c.Line
}

// Snippet is the text around a term.
type Snippet struct {
	Field extract.Field
	Parts []ngram.Part
}

// DocRef names a document: an object's key and, for a document of a
// bundle, its line.
type DocRef struct {
	Key  string
	Line uint32
}

// Snippets cuts, for each document, the text around the first occurrence
// of term in the heaviest field that holds it (context characters on each
// side). Documents without a stored text, or whose text does not hold the
// term, get none.
func (b *Bucket) Snippets(refs []DocRef, term string, context int) (map[DocRef]Snippet, error) {
	sq := ngram.Squeeze(term)
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := map[DocRef]Snippet{}
	for _, ref := range refs {
		l, ok := b.live[ref.Key]
		if !ok {
			continue
		}
		if ob := l.seg.object(l.doc); ob.kind != KindDoc || ob.imported {
			continue // imported documents have no text
		}
		d, found := l.doc, false
		for k := l.doc; k < l.doc+l.n && !found; k++ {
			e, err := l.seg.entry(k)
			if err != nil {
				go b.damaged(err)
				return nil, err
			}
			if e.Line == ref.Line {
				d, found = k, true
			}
		}
		if !found {
			continue
		}
		texts, _, err := l.seg.text(d)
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
			out[ref] = *best
		}
	}
	return out, nil
}

// CountOptions controls Count.
type CountOptions struct {
	// Term counts the documents holding it ("": every document).
	Term string
	// Verify counts only documents whose stored text holds the term.
	Verify bool
	// From and To bound the documents' times (Unix nanoseconds, To
	// excluded; 0: no bound).
	From, To int64
	// ByDay and ByGroup split the counts by day (in Loc) and by group.
	ByDay, ByGroup bool
	Loc            *time.Location
	// Limit bounds the rows (default 1000), the largest counts first.
	Limit int
	// Dedupe counts a document key once in each row (the key of a
	// bundle's document, else the object's key).
	Dedupe bool
	// Deadline, when set, stops the checks against the text (Verify) at
	// that time with ErrTooSlow.
	Deadline time.Time
}

// CountRow is a count of documents.
type CountRow struct {
	Day, Group string
	Count      int64
}

// Count counts documents (of bundles, or objects that are one document),
// by day and group. A document's time is its own, else its object's
// modification time.
func (b *Bucket) Count(o CountOptions) ([]CountRow, bool, error) {
	if o.Loc == nil {
		o.Loc = time.UTC
	}
	type key struct{ day, group string }
	counts := map[key]int64{}
	var seen map[key]map[uint64]struct{}
	if o.Dedupe {
		seen = map[key]map[uint64]struct{}{}
	}
	add := func(t int64, group string, id uint64) {
		if o.From != 0 && t < o.From || o.To != 0 && t >= o.To {
			return
		}
		var k key
		if o.ByDay {
			k.day = time.Unix(0, t).In(o.Loc).Format(time.DateOnly)
		}
		if o.ByGroup {
			k.group = group
		}
		if seen != nil {
			s := seen[k]
			if s == nil {
				s = map[uint64]struct{}{}
				seen[k] = s
			}
			if _, dup := s[id]; dup {
				return
			}
			s[id] = struct{}{}
		}
		counts[k]++
	}
	switch {
	case o.Term != "" && o.Verify:
		ms, err := b.SearchWith(o.Term, SearchOptions{Verify: true, From: o.From, To: o.To, Deadline: o.Deadline})
		if err != nil {
			return nil, false, err
		}
		for i := range ms {
			add(ms[i].when(), ms[i].Group, docID(ms[i].DocKey, ms[i].Key))
		}
	case o.Term != "":
		// N-grams alone: the columns in memory answer.
		q, ok := queryOf(o.Term)
		if !ok {
			return nil, false, ErrNoTerm
		}
		b.mu.RLock()
		cands, err := b.collectLocked(q, o.From, o.To)
		for _, c := range cands {
			add(c.s.when[c.d], c.s.groupNames[c.s.docGroup[c.d]], c.s.idHash[c.d])
		}
		b.mu.RUnlock()
		if err != nil {
			return nil, false, err
		}
	default:
		b.mu.RLock()
		for _, l := range b.live {
			if l.seg.object(l.doc).kind != KindDoc {
				continue
			}
			s := l.seg
			for d := l.doc; d < l.doc+l.n; d++ {
				add(s.when[d], s.groupNames[s.docGroup[d]], s.idHash[d])
			}
		}
		b.mu.RUnlock()
	}
	rows := make([]CountRow, 0, len(counts))
	for k, n := range counts {
		rows = append(rows, CountRow{k.day, k.group, n})
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Count != rows[j].Count {
			return rows[i].Count > rows[j].Count
		}
		if rows[i].Day != rows[j].Day {
			return rows[i].Day < rows[j].Day
		}
		return rows[i].Group < rows[j].Group
	})
	limit := o.Limit
	if limit <= 0 {
		limit = 1000
	}
	if len(rows) > limit {
		return rows[:limit], true, nil
	}
	return rows, false, nil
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
	Documents     int64 // documents of bundles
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
	st := Status{Objects: b.objects, Documents: b.documents, Skipped: map[string]int64{}, BackfillAfter: b.man.BackfillAfter,
		BackfillDone: b.man.BackfillDone, Updated: b.man.Updated, Segments: len(b.segs)}
	for r, n := range b.reasons {
		st.Skipped[r] = n
	}
	for _, s := range b.segs {
		st.DiskBytes += s.size
	}
	for _, l := range b.live {
		if retry(l.seg.object(l.doc)) {
			st.Retry++
		}
	}
	st.MergeNote = b.mergeNote
	return st
}

// retry reports a skipped object the current extractors may handle.
func retry(o *docObject) bool {
	return o.kind == KindSkipped && o.extractor < extract.Version && extract.Retryable(o.reason)
}

// SkippedItem is an object that is not indexed.
type SkippedItem struct {
	Key, Reason string
}

// ListSkipped lists, in key order after the key after, the objects not
// indexed (only for reason, when set; only those the current extractors
// may handle, with retryOnly).
func (b *Bucket) ListSkipped(reason string, retryOnly bool, after string, limit int) ([]SkippedItem, bool) {
	if limit <= 0 {
		limit = 1000
	}
	if retryOnly {
		return b.listRetry(reason, after, limit)
	}
	b.mu.RLock()
	var out []SkippedItem
	for k, l := range b.live {
		o := l.seg.object(l.doc)
		if o.kind != KindSkipped || k <= after || reason != "" && o.reason != reason {
			continue
		}
		out = append(out, SkippedItem{k, o.reason})
	}
	b.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	if len(out) > limit {
		return out[:limit], true
	}
	return out, false
}

// listRetry lists the objects to retry. Its caller goes through all of
// them in small pages, so the keys are collected and sorted once, by the
// first page, and kept until the last one. Nothing is missed: an object
// indexed since then was handled by the current extractors, so objects
// only stop being ones to retry, and that is checked for every page.
func (b *Bucket) listRetry(reason, after string, limit int) ([]SkippedItem, bool) {
	b.retryMu.Lock()
	defer b.retryMu.Unlock()
	if after == "" || b.retryKeys == nil {
		var keys []string
		b.mu.RLock()
		for k, l := range b.live {
			if retry(l.seg.object(l.doc)) {
				keys = append(keys, k)
			}
		}
		b.mu.RUnlock()
		sort.Strings(keys)
		b.retryKeys = keys
	}
	var out []SkippedItem
	i := sort.Search(len(b.retryKeys), func(i int) bool { return b.retryKeys[i] > after })
	b.mu.RLock()
	defer b.mu.RUnlock()
	for _, k := range b.retryKeys[i:] {
		l, ok := b.live[k]
		if !ok {
			continue
		}
		if o := l.seg.object(l.doc); retry(o) && (reason == "" || o.reason == reason) {
			if len(out) == limit {
				return out, true
			}
			out = append(out, SkippedItem{k, o.reason})
		}
	}
	b.retryKeys = nil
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

// mergeRun returns the bounds [i, j) of the next segments to merge (b.mu
// held), or nil.
func (b *Bucket) mergeRun() []int {
	r, _ := b.nextRun()
	return r
}

// nextRun returns the next run to merge and the Day of its result: the
// segments of a day that is over, or mergeAt segments of about the same
// size of the current day (level 1); or the day segments of a month that
// is over (level 2, Day "YYYY-MM"); or a merged segment mostly gone.
func (b *Bucket) nextRun() ([]int, string) {
	today := b.day()
	ss := b.man.Segments
	for i := 0; i < len(ss); {
		j := i + 1
		for j < len(ss) && ss[j].Day == ss[i].Day {
			j++
		}
		if j-i >= 2 && ss[i].Day < today {
			return []int{i, j}, ss[i].Day
		}
		if j-i >= mergeAt && len(b.segs) == len(ss) {
			if r := tieredRun(b.segs[i:j]); r != nil {
				return []int{i + r[0], i + r[1]}, ss[i].Day
			}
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
	// A merged segment more than half of whose entries are gone (expired,
	// say) is rewritten alone: it would otherwise keep them until its month
	// is merged, or for good once that is done.
	if len(b.segs) == len(ss) {
		for i, s := range b.segs {
			if ss[i].Level >= 1 && ss[i].Day < today && 2*s.liveDocs < int64(s.ndocs) {
				return []int{i, i + 1}, ss[i].Day
			}
		}
	}
	return nil, ""
}

// tier is the size tier of a segment: log base mergeAt of its size over
// mergeFloor (0 for a segment of mergeFloor or less).
func tier(s *segment) float64 {
	return math.Log(float64(max(s.size, mergeFloor))/float64(mergeFloor)) / math.Log(float64(max(mergeAt, 2)))
}

// tieredRun returns the bounds [i, j) of mergeAt segments of about the
// same size among the segments of a day (oldest first), or nil. From the
// oldest segment on, the segments up to the last one within 3/4 of a tier
// of the largest are a group (smaller ones written between them go with
// them); the first group of mergeAt or more segments gives its oldest
// mergeAt. A large segment is so merged again only with segments as large,
// and is not rewritten each time small ones are merged.
func tieredRun(segs []*segment) []int {
	for start := 0; len(segs)-start >= mergeAt; {
		top := 0.0
		for _, s := range segs[start:] {
			top = max(top, tier(s))
		}
		last := start
		for k := start; k < len(segs); k++ {
			if tier(segs[k]) >= top-0.75 {
				last = k
			}
		}
		if last+1-start >= mergeAt {
			return []int{start, start + mergeAt}
		}
		start = last + 1
	}
	return nil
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
	ndocs := 0
	var gone []string // removals dropped from the first run
	for k, s := range ins {
		keep[k] = make([]int32, s.ndocs)
		for i := range s.objs {
			o := &s.objs[i]
			live := b.live[o.key].holds(s, o.first)
			if live && first && o.kind == KindRemoved {
				gone = append(gone, o.key)
				live = false
			}
			for d := o.first; d < o.first+o.n; d++ {
				keep[k][d] = -1
				if live {
					keep[k][d] = int32(ndocs)
					ndocs++
				}
			}
		}
	}
	b.mu.Unlock()
	if ndocs == 0 {
		return b.dropRun(ins, gone) // nothing to keep: no new segment
	}
	// The kept entries are read outside the lock (the run stays open until
	// the merge swaps it in or gives up).

	name := fmt.Sprintf("seg-%016x.ngp", seq)
	path := filepath.Join(b.dir, name)
	tmp := path + ".tmp"
	if err := mergeSegments(tmp, ins, keep, b.key); err != nil {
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
	out, err := openSegment(path, b.key)
	if err != nil {
		os.Remove(path)
		return false, err
	}
	m := b.man
	m.Segments = append(append(append([]segMeta(nil), m.Segments[:at]...), segMeta{File: name, Level: level, Day: day, Docs: ndocs}), m.Segments[at+len(ins):]...)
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
	objects(out, func(k string, first, n uint32) {
		if l, ok := b.live[k]; ok && in[l.seg] {
			b.live[k] = loc{out, first, n}
			out.liveDocs += int64(n)
		}
	})
	for _, k := range gone {
		if l, ok := b.live[k]; ok && in[l.seg] {
			delete(b.live, k) // a removal: nothing older to hide
		}
	}
	b.segs = append(append(append([]*segment(nil), b.segs[:at]...), out), b.segs[at+len(ins):]...)
	b.changed()
	for _, s := range ins {
		s.retire() // now, or when the searches reading it are done
	}
	return true, nil
}

// dropRun removes a run of segments none of whose entries are kept.
func (b *Bucket) dropRun(ins []*segment, gone []string) (bool, error) {
	b.write.Lock()
	defer b.write.Unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
	at := indexOf(b.segs, ins[0])
	if b.closed || at < 0 || !sameRun(b.segs[at:], ins) {
		return false, nil
	}
	m := b.man
	m.Segments = append(append([]segMeta(nil), m.Segments[:at]...), m.Segments[at+len(ins):]...)
	m.NextSeq = b.seq
	if err := b.writeManifest(m); err != nil {
		return false, err
	}
	b.man = m
	for _, k := range gone {
		if l, ok := b.live[k]; ok && l.seg != nil && indexOf(ins, l.seg) >= 0 {
			delete(b.live, k)
		}
	}
	b.segs = append(append([]*segment(nil), b.segs[:at]...), b.segs[at+len(ins):]...)
	b.changed()
	for _, s := range ins {
		s.retire()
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

// Bucket returns the plain index of a bucket (BucketKey).
func (s *Store) Bucket(name string, create bool) (*Bucket, error) {
	return s.BucketKey(name, create, nil)
}

// BucketKey returns the index of a bucket, encrypted with key (nil: plain);
// with create false it returns nil when there is none. The key of a call
// is the bucket's: an index open with another key is closed and opened
// again, and one made with another key (or plain) is rebuilt.
func (s *Store) BucketKey(name string, create bool, key []byte) (*Bucket, error) {
	if !validBucket(name) {
		return nil, fmt.Errorf("invalid bucket name %q", name)
	}
	if err := checkKey(key); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.bucketLocked(name, create, key)
}

func (s *Store) bucketLocked(name string, create bool, key []byte) (*Bucket, error) {
	if b, ok := s.buckets[name]; ok {
		if bytes.Equal(b.key, key) {
			return b, nil
		}
		b.close()
		delete(s.buckets, name)
	}
	dir := filepath.Join(s.dir, dirName(name))
	if !create {
		if _, err := os.Stat(dir); err != nil {
			return nil, nil
		}
	}
	b, err := openBucket(name, dir, s.log, func() time.Time { return s.Now() }, bytes.Clone(key))
	if err != nil {
		return nil, err
	}
	s.buckets[name] = b
	return b, nil
}

// BucketAsIs returns the index of a bucket as it is open, or opens a plain
// one; it returns nil for an encrypted index that is not open (it opens
// only with its key) and when there is none.
func (s *Store) BucketAsIs(name string) (*Bucket, error) {
	if !validBucket(name) {
		return nil, fmt.Errorf("invalid bucket name %q", name)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if b, ok := s.buckets[name]; ok {
		return b, nil
	}
	raw, err := os.ReadFile(filepath.Join(s.dir, dirName(name), "manifest.json"))
	if err == nil {
		var m manifest
		if json.Unmarshal(raw, &m) == nil && m.KeyCheck != "" {
			return nil, nil
		}
	}
	return s.bucketLocked(name, false, nil)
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
