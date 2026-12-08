// SPDX-License-Identifier: MIT OR Apache-2.0

package search

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/paps-jp/pinion/internal/storage"
)

// SnippetPart is a piece of a snippet; Hit marks the text term.
type SnippetPart struct {
	Text string `json:"text"`
	Hit  bool   `json:"hit,omitempty"`
}

// Snippet is the text around a text term in one field of an object.
type Snippet struct {
	Field string        `json:"field"`
	Parts []SnippetPart `json:"parts"`
}

// TextMatch is an object whose indexed contents hold a text term.
type TextMatch struct {
	Key    string
	ETag   string   // of the indexed version; a different current ETag is not a match
	Fields []string // where the term appears (title, body, ...)
	// Relevance: the weight of the heaviest field (body 0 ... title 4),
	// whether an occurrence does not cut a word, and the modification time
	// the plugin indexed.
	Rank     int
	Boundary bool
	Modified int64
	Snippets []Snippet
	// Documents are the matching documents of a bundle (an object holding
	// many documents, such as JSON Lines), best first; DocumentsMatched
	// counts them all.
	Documents        []Document
	DocumentsMatched int
}

// Document is a matching document of a bundle.
type Document struct {
	Key      string          `json:"key"`
	Group    string          `json:"group,omitempty"`
	Time     time.Time       `json:"time,omitzero"`
	Line     int             `json:"line"`
	Fields   []string        `json:"fields,omitempty"`
	Attrs    json.RawMessage `json:"attrs,omitempty"`
	Snippets []Snippet       `json:"snippets,omitempty"`
}

// Documents are the matching documents of one bundle object.
type Documents struct {
	Matched int
	Docs    []Document
}

// BundleOptions shape the documents of bundles in results.
type BundleOptions struct {
	// PerObject bounds the documents returned per object (0: the
	// plugin's default, 10).
	PerObject int
	// PerGroup keeps at most this many documents of a group, best first
	// (0: no limit).
	PerGroup int
	// Dedupe keeps only the newest document of each document key.
	Dedupe bool
}

// TextQuery asks a TextSource about one text term in one bucket.
type TextQuery struct {
	Bucket, Term string
	// Key order: candidates after the key After. Relevance order: after
	// skipping Offset candidates.
	After     string
	Offset    int
	Limit     int
	Relevance bool
	// Keys, when set, asks which of these keys hold the term.
	Keys     []string
	Snippets bool
	// Bundle shapes the documents of bundles (the term that drives the
	// search, and the one documents are listed for).
	Bundle BundleOptions
	// Cursor (relevance order) is the cursor Candidates returned for the
	// previous page: the plugin goes on with that ranking from Offset.
	Cursor string
}

// TextSource answers text: terms (a search/v1 plugin).
type TextSource interface {
	// Enabled reports whether a bucket's contents are indexed.
	Enabled(bucket string) bool
	// Candidates returns objects holding the term, in key or relevance
	// order; more is true when more follow. In relevance order cursor may
	// name the ranking, for the next page's TextQuery.Cursor.
	Candidates(ctx context.Context, q TextQuery) (ms []TextMatch, more bool, cursor string, err error)
	// Contains returns which of q.Keys hold the term.
	Contains(ctx context.Context, q TextQuery) (map[string]TextMatch, error)
}

// ErrNoTextSearch reports a text: query without a TextSource.
var ErrNoTextSearch = errors.New("text: terms need the text search plugin (pinion-search-text)")

// ErrTextNotEnabled reports a text: query on buckets without text search.
var ErrTextNotEnabled = errors.New("text search is not enabled for the bucket")

// ErrBadSort reports an unknown sort order.
var ErrBadSort = errors.New(`sort must be "relevance" or "key"`)

// textPage is the number of keys a text search checks at once.
const textPage = 1000

// driverPage is the number of candidates to ask the driver for at once:
// what the result still lacks (at least 100, at most textPage). The plugin
// reads and checks the objects of a page, so a small result asks for a
// small page.
func (t *textRun) driverPage() int {
	return min(textPage, max(t.o.Limit-len(t.res.Objects), 100))
}

// relCursor prefixes the cursor of a search in relevance order.
const relCursor = "rel:"

// runText runs a query with text: terms. When every match must hold one
// text term (the driver), it walks that term's candidates, in relevance
// order unless o.Sort is "key"; otherwise it scans the listing and asks
// for the text terms textPage keys at a time.
func runText(ctx context.Context, l Lister, q *Query, o Options, buckets []string) (Result, error) {
	switch o.Sort {
	case "", "key", "relevance":
	default:
		return Result{}, ErrBadSort
	}
	t := &textRun{ctx: ctx, l: l, q: q, o: o, conds: q.texts(), prefix: q.Prefix(),
		res: Result{TextFields: map[string][]string{}}}
	t.driver = q.driver()
	st, canStat := l.(Stater)
	if !canStat {
		t.driver = nil
	}
	t.st = st
	var err error
	if t.driver != nil && o.Sort != "key" {
		t.res.Relevance = true
		err = t.relevance(buckets)
	} else {
		err = t.keyOrder(buckets)
	}
	if err != nil {
		return t.res, err
	}
	if len(t.res.Objects) > 0 {
		if err := t.details(); err != nil {
			return t.res, err
		}
	}
	return t.res, nil
}

type textRun struct {
	ctx    context.Context
	l      Lister
	st     Stater
	q      *Query
	o      Options
	conds  []*cond
	driver *cond
	prefix string
	res    Result
}

// evaluated is a candidate checked against the whole query.
type evaluated struct {
	oi     storage.ObjectInfo
	m      TextMatch
	match  bool
	count  bool // readable: counted as scanned
	fields []string
}

// lookup asks for every text condition but skip on the keys of page.
func (t *textRun) lookup(b string, page []storage.ObjectInfo, skip *cond, known map[*cond]map[string]TextMatch) error {
	if len(page) == 0 {
		return nil
	}
	keys := make([]string, len(page))
	for i, oi := range page {
		keys[i] = oi.Key
	}
	for _, c := range t.conds {
		if c == skip {
			continue
		}
		m, err := t.o.Text.Contains(t.ctx, TextQuery{Bucket: b, Term: c.val, Keys: keys, Limit: len(keys)})
		if err != nil {
			return err
		}
		known[c] = m
	}
	return nil
}

// evaluate checks an object against the query.
func (t *textRun) evaluate(b string, oi storage.ObjectInfo, known map[*cond]map[string]TextMatch) evaluated {
	ev := evaluated{oi: oi}
	if t.o.Readable != nil && !t.o.Readable(b, oi.Key) {
		return ev // not counted either: its contents were searched
	}
	ev.count = true
	e := &env{now: t.o.Now, text: func(c *cond) bool {
		m, ok := known[c][oi.Key]
		if !ok || m.ETag != "" && m.ETag != oi.ETag {
			return false // not found, or indexed from another version
		}
		ev.fields = appendUnique(ev.fields, m.Fields...)
		return true
	}}
	ev.match = t.q.root.match(oi, e)
	return ev
}

// add records a match; it reports whether the search is complete.
func (t *textRun) add(b string, ev evaluated, next func() string) bool {
	if ev.count {
		t.res.Scanned++
	}
	if ev.match {
		t.res.Objects = append(t.res.Objects, ev.oi)
		if len(ev.fields) > 0 {
			t.res.TextFields[b+"/"+ev.oi.Key] = ev.fields
		}
	}
	if len(t.res.Objects) >= t.o.Limit || t.res.Scanned >= t.o.MaxScan {
		t.res.Truncated, t.res.Next = true, next()
		return true
	}
	return false
}

// stat looks a candidate up; ok is false when it was removed.
func (t *textRun) stat(b, key string) (storage.ObjectInfo, bool, error) {
	oi, err := t.st.StatObject(t.ctx, b, key, "")
	if errors.Is(err, storage.ErrObjectNotFound) || err == nil && oi.DeleteMarker {
		return oi, false, nil // removed since it was indexed
	}
	if err != nil {
		return oi, false, err // not a partial answer that looks complete
	}
	return oi, true, nil
}

// keyOrder walks the driver's candidates, or the listing, in key order.
func (t *textRun) keyOrder(buckets []string) error {
	startBucket, startKey, err := cursor(t.o.After)
	if err != nil || strings.HasPrefix(t.o.After, relCursor) {
		return errors.New("invalid search cursor")
	}
	for _, b := range buckets {
		if startBucket != "" && b < startBucket {
			continue
		}
		after := ""
		if b == startBucket {
			after = startKey
		}
		if t.driver != nil {
			if floor := prefixFloor(t.prefix); after < floor {
				after = floor
			}
			for {
				if err := t.ctx.Err(); err != nil {
					return err
				}
				ms, more, _, err := t.o.Text.Candidates(t.ctx, TextQuery{Bucket: b, Term: t.driver.val, After: after, Limit: t.driverPage(), Bundle: t.o.Bundle})
				if err != nil {
					return err
				}
				var page []storage.ObjectInfo
				known := map[*cond]map[string]TextMatch{t.driver: {}}
				past := false
				for _, m := range ms {
					after = m.Key
					if !strings.HasPrefix(m.Key, t.prefix) {
						if m.Key > t.prefix {
							past = true // candidates are in key order
							break
						}
						continue
					}
					oi, ok, err := t.stat(b, m.Key)
					if err != nil {
						return err
					}
					if ok {
						page = append(page, oi)
						known[t.driver][m.Key] = m
					}
				}
				if err := t.lookup(b, page, t.driver, known); err != nil {
					return err
				}
				for _, oi := range page {
					if t.add(b, t.evaluate(b, oi, known), func() string { return b + "/" + oi.Key }) {
						return nil
					}
				}
				if !more || past || len(ms) == 0 {
					break
				}
			}
			continue
		}
		if after < t.prefix {
			after = ""
		}
		for {
			if err := t.ctx.Err(); err != nil {
				return err
			}
			page, err := t.l.ListObjects(t.ctx, b, t.prefix, "", after, textPage)
			if errors.Is(err, storage.ErrBucketNotFound) {
				break
			}
			if err != nil {
				return err
			}
			known := map[*cond]map[string]TextMatch{}
			if err := t.lookup(b, page.Objects, nil, known); err != nil {
				return err
			}
			for _, oi := range page.Objects {
				if t.add(b, t.evaluate(b, oi, known), func() string { return b + "/" + oi.Key }) {
					return nil
				}
			}
			if n := len(page.Objects); n > 0 {
				after = page.Objects[n-1].Key
			}
			if !page.IsTruncated {
				break
			}
			if page.NextMarker != "" {
				after = page.NextMarker
			}
		}
	}
	return nil
}

// stream is one bucket's candidates in relevance order.
type stream struct {
	bucket   string
	consumed int  // candidates of the ranking taken (the cursor)
	fetched  int  // candidates of the ranking read
	more     bool // the plugin has more after fetched
	queue    []ranked
	// cursor is the plugin's name of the ranking (TextQuery.Cursor).
	cursor string
}

type ranked struct {
	pos int // in the ranking
	ev  evaluated
	ok  bool // a live object (not removed)
}

// relevanceCursor is the state of a search in relevance order.
type relevanceCursor struct {
	Offsets map[string]int `json:"o"`
	// Cursors holds the plugin's cursor of a bucket's ranking, when it
	// returned one.
	Cursors map[string]string `json:"c,omitempty"`
}

func decodeRelCursor(s string) (relevanceCursor, error) {
	var c relevanceCursor
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(s, relCursor))
	if err == nil {
		err = json.Unmarshal(raw, &c)
	}
	if err != nil {
		return c, errors.New("invalid search cursor")
	}
	return c, nil
}

func encodeRelCursor(c relevanceCursor) string {
	raw, _ := json.Marshal(c)
	return relCursor + base64.RawURLEncoding.EncodeToString(raw)
}

// fill reads the next page of a stream's ranking and checks it.
func (t *textRun) fill(s *stream) error {
	ms, more, cursor, err := t.o.Text.Candidates(t.ctx, TextQuery{Bucket: s.bucket, Term: t.driver.val, Offset: s.fetched, Limit: t.driverPage(), Relevance: true,
		Bundle: t.o.Bundle, Cursor: s.cursor})
	if err != nil {
		return err
	}
	s.cursor = cursor
	s.more = more && len(ms) > 0
	known := map[*cond]map[string]TextMatch{t.driver: {}}
	var page []storage.ObjectInfo
	items := make([]ranked, len(ms))
	for i, m := range ms {
		items[i].pos = s.fetched + i
		if !strings.HasPrefix(m.Key, t.prefix) {
			continue
		}
		oi, ok, err := t.stat(s.bucket, m.Key)
		if err != nil {
			return err
		}
		if ok {
			items[i].ok, items[i].ev.oi, items[i].ev.m = true, oi, m
			page = append(page, oi)
			known[t.driver][m.Key] = m
		}
	}
	if err := t.lookup(s.bucket, page, t.driver, known); err != nil {
		return err
	}
	for i := range items {
		if items[i].ok {
			m := items[i].ev.m
			items[i].ev = t.evaluate(s.bucket, items[i].ev.oi, known)
			items[i].ev.m = m
		}
	}
	s.fetched += len(ms)
	s.queue = append(s.queue, items...)
	return nil
}

// head returns the stream's next match, taking the candidates before it
// that do not match; nil when the stream is exhausted.
func (t *textRun) head(s *stream) (*ranked, error) {
	for {
		for len(s.queue) > 0 {
			r := &s.queue[0]
			if r.ok && r.ev.match {
				return r, nil
			}
			if r.ok && r.ev.count {
				t.res.Scanned++
			}
			s.consumed = r.pos + 1
			s.queue = s.queue[1:]
		}
		if !s.more {
			return nil, nil
		}
		if err := t.ctx.Err(); err != nil {
			return nil, err
		}
		before := s.fetched
		if err := t.fill(s); err != nil {
			return nil, err
		}
		if s.fetched == before {
			s.more = false
			return nil, nil
		}
	}
}

// before orders two matches of different buckets by relevance.
func before(a *ranked, ab string, c *ranked, cb string) bool {
	x, y := a.ev.m, c.ev.m
	if x.Rank != y.Rank {
		return x.Rank > y.Rank
	}
	if x.Boundary != y.Boundary {
		return x.Boundary
	}
	if x.Modified != y.Modified {
		return x.Modified > y.Modified
	}
	if ab != cb {
		return ab < cb
	}
	return a.ev.oi.Key < c.ev.oi.Key
}

// relevance merges the buckets' rankings.
func (t *textRun) relevance(buckets []string) error {
	cur := relevanceCursor{Offsets: map[string]int{}}
	if t.o.After != "" {
		c, err := decodeRelCursor(t.o.After)
		if err != nil {
			return err
		}
		cur = c
	}
	var streams []*stream
	for _, b := range buckets {
		off, ok := cur.Offsets[b]
		if t.o.After != "" && !ok {
			continue // finished in an earlier page
		}
		streams = append(streams, &stream{bucket: b, consumed: off, fetched: off, more: true, cursor: cur.Cursors[b]})
	}
	next := func() string {
		c := relevanceCursor{Offsets: map[string]int{}}
		for _, s := range streams {
			if len(s.queue) > 0 || s.more {
				c.Offsets[s.bucket] = s.consumed
				if s.cursor != "" {
					if c.Cursors == nil {
						c.Cursors = map[string]string{}
					}
					c.Cursors[s.bucket] = s.cursor
				}
			}
		}
		return encodeRelCursor(c)
	}
	for {
		var best *ranked
		var bestS *stream
		for _, s := range streams {
			r, err := t.head(s)
			if err != nil {
				return err
			}
			if r != nil && (best == nil || before(r, s.bucket, best, bestS.bucket)) {
				best, bestS = r, s
			}
		}
		if best == nil {
			return nil
		}
		ev := best.ev
		bestS.consumed = best.pos + 1
		bestS.queue = bestS.queue[1:]
		if t.add(bestS.bucket, ev, next) {
			// Truncated with nothing left: no cursor.
			left := false
			for _, s := range streams {
				if len(s.queue) > 0 || s.more {
					left = true
				}
			}
			if !left {
				t.res.Truncated, t.res.Next = false, ""
			}
			return nil
		}
	}
}

// details asks, bucket by bucket, for the matching documents of bundles
// and (Options.Snippets) the text around the driver's term (or the first
// text term) of every match.
func (t *textRun) details() error {
	term := ""
	if t.driver != nil {
		term = t.driver.val
	} else {
		for _, c := range t.conds {
			term = c.val
			break
		}
	}
	if term == "" {
		return nil
	}
	byBucket := map[string][]string{}
	var order []string
	for _, oi := range t.res.Objects {
		if _, ok := byBucket[oi.Bucket]; !ok {
			order = append(order, oi.Bucket)
		}
		byBucket[oi.Bucket] = append(byBucket[oi.Bucket], oi.Key)
	}
	if t.o.Snippets {
		t.res.Snippets = map[string][]Snippet{}
	}
	t.res.Documents = map[string]Documents{}
	for _, b := range order {
		keys := byBucket[b]
		m, err := t.o.Text.Contains(t.ctx, TextQuery{Bucket: b, Term: term, Keys: keys, Limit: len(keys), Snippets: t.o.Snippets,
			Bundle: t.o.Bundle})
		if err != nil {
			return err
		}
		for k, tm := range m {
			if len(tm.Snippets) > 0 && t.o.Snippets {
				t.res.Snippets[b+"/"+k] = tm.Snippets
			}
			if tm.DocumentsMatched > 0 {
				t.res.Documents[b+"/"+k] = Documents{Matched: tm.DocumentsMatched, Docs: tm.Documents}
			}
		}
	}
	return nil
}

// prefixFloor returns a key every key with prefix p sorts after ("" for
// no prefix).
func prefixFloor(p string) string {
	if p == "" {
		return ""
	}
	return p[:len(p)-1]
}

func appendUnique(dst []string, vs ...string) []string {
	for _, v := range vs {
		found := false
		for _, d := range dst {
			if d == v {
				found = true
				break
			}
		}
		if !found {
			dst = append(dst, v)
		}
	}
	return dst
}
