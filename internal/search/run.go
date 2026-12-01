// SPDX-License-Identifier: MIT OR Apache-2.0

package search

import (
	"context"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/paps-jp/pinion/internal/storage"
)

// Lister lists the latest versions of a bucket (storage.ClusterLayer).
type Lister interface {
	ListObjects(ctx context.Context, bucket, prefix, delimiter, after string, maxKeys int) (storage.ListResult, error)
}

// Stater returns the latest version of an object (storage.ClusterLayer).
// A Lister that is also a Stater lets a text search look its candidates up
// instead of scanning the bucket.
type Stater interface {
	StatObject(ctx context.Context, bucket, key, versionID string) (storage.ObjectInfo, error)
}

// TextMatch is an object whose indexed contents hold a text term.
type TextMatch struct {
	Key    string
	ETag   string   // of the indexed version; a different current ETag is not a match
	Fields []string // where the term appears (title, body, ...)
}

// TextSource answers text: terms (a search/v1 plugin).
type TextSource interface {
	// Enabled reports whether a bucket's contents are indexed.
	Enabled(bucket string) bool
	// Candidates returns objects holding term, in key order, after the key
	// after; more is true when more follow.
	Candidates(ctx context.Context, bucket, term, after string, limit int) (ms []TextMatch, more bool, err error)
	// Contains returns which of keys hold term.
	Contains(ctx context.Context, bucket, term string, keys []string) (map[string]TextMatch, error)
}

// ErrNoTextSearch reports a text: query without a TextSource.
var ErrNoTextSearch = errors.New("text: terms need the text search plugin (pinion-search-text)")

// ErrTextNotEnabled reports a text: query on buckets without text search.
var ErrTextNotEnabled = errors.New("text search is not enabled for the bucket")

// Options controls a search.
type Options struct {
	// Buckets to search, in order (already filtered by permission).
	Buckets []string
	// Limit is the maximum number of matches (default 100, at most 10000).
	Limit int
	// After resumes a search: the Next value of a previous Result.
	After string
	// MaxScan stops after scanning this many entries (default 10 million),
	// so one query cannot hold a node forever; the Result is then truncated.
	MaxScan int
	Now     time.Time
	// Text answers text: terms.
	Text TextSource
	// Readable, when set, reports whether the caller may read an object. A
	// query with text: terms returns only readable objects (their contents
	// were searched) and does not count the others.
	Readable func(bucket, key string) bool
}

// Result is one page of matches.
type Result struct {
	Objects   []storage.ObjectInfo `json:"objects"`
	Scanned   int                  `json:"scanned"`
	Truncated bool                 `json:"truncated"`
	// Next resumes the search (bucket + "/" + key of the last scanned entry).
	Next string `json:"next,omitempty"`
	// TextFields maps bucket + "/" + key of a match to where its text terms
	// appear (queries with text: terms).
	TextFields map[string][]string `json:"-"`
}

// Run searches buckets in order. Queries with text: terms search only the
// buckets where o.Text has text search enabled.
func Run(ctx context.Context, l Lister, q *Query, o Options) (Result, error) {
	var res Result
	if o.Limit <= 0 {
		o.Limit = 100
	}
	o.Limit = min(o.Limit, 10000)
	if o.MaxScan <= 0 {
		o.MaxScan = 10_000_000
	}
	if o.Now.IsZero() {
		o.Now = time.Now()
	}
	buckets := o.Buckets
	if only := q.Buckets(); only != nil {
		allowed := map[string]bool{}
		for _, b := range buckets {
			allowed[b] = true
		}
		buckets = nil
		for _, b := range only {
			if allowed[b] {
				buckets = append(buckets, b)
			}
		}
	}
	buckets = sortedUnique(buckets)
	if q.HasText() {
		if o.Text == nil {
			return res, ErrNoTextSearch
		}
		var on []string
		for _, b := range buckets {
			if o.Text.Enabled(b) {
				on = append(on, b)
			}
		}
		if len(on) == 0 {
			return res, ErrTextNotEnabled
		}
		return runText(ctx, l, q, o, on)
	}
	startBucket, startKey, err := cursor(o.After)
	if err != nil {
		return res, err
	}
	prefix := q.Prefix()
	for _, b := range buckets {
		if startBucket != "" && b < startBucket {
			continue
		}
		after := ""
		if b == startBucket {
			after = startKey
		}
		if after < prefix {
			after = ""
		}
		for {
			if err := ctx.Err(); err != nil {
				return res, err
			}
			page, err := l.ListObjects(ctx, b, prefix, "", after, 1000)
			if errors.Is(err, storage.ErrBucketNotFound) {
				break
			}
			if err != nil {
				return res, err
			}
			for _, oi := range page.Objects {
				res.Scanned++
				after = oi.Key
				if q.Match(oi, o.Now) {
					res.Objects = append(res.Objects, oi)
				}
				if len(res.Objects) >= o.Limit || res.Scanned >= o.MaxScan {
					res.Truncated, res.Next = true, b+"/"+oi.Key
					return res, nil
				}
			}
			if !page.IsTruncated {
				break
			}
			if page.NextMarker != "" {
				after = page.NextMarker
			}
		}
	}
	return res, nil
}

func cursor(after string) (bucket, key string, err error) {
	if after == "" {
		return "", "", nil
	}
	if i := strings.IndexByte(after, '/'); i > 0 {
		return after[:i], after[i+1:], nil
	}
	return "", "", errors.New("invalid search cursor")
}

// textPage is the number of keys a text search checks at once.
const textPage = 1000

// runText runs a query with text: terms. When every match must hold one
// text term (the driver), it walks that term's candidates; otherwise it
// scans the listing and asks for the text terms textPage keys at a time.
func runText(ctx context.Context, l Lister, q *Query, o Options, buckets []string) (Result, error) {
	res := Result{TextFields: map[string][]string{}}
	startBucket, startKey, err := cursor(o.After)
	if err != nil {
		return res, err
	}
	conds := q.texts()
	driver := q.driver()
	st, canStat := l.(Stater)
	if !canStat {
		driver = nil
	}
	prefix := q.Prefix()
	// evaluate checks a page of objects; known holds, per text condition,
	// the keys whose contents hold it. It reports whether the search is
	// complete (limit or scan budget reached).
	evaluate := func(b string, page []storage.ObjectInfo, known map[*cond]map[string]TextMatch) bool {
		for _, oi := range page {
			if o.Readable != nil && !o.Readable(b, oi.Key) {
				continue // not counted either: its contents were searched
			}
			res.Scanned++
			var fields []string
			e := &env{now: o.Now, text: func(c *cond) bool {
				m, ok := known[c][oi.Key]
				if !ok || m.ETag != "" && m.ETag != oi.ETag {
					return false // not found, or indexed from another version
				}
				fields = appendUnique(fields, m.Fields...)
				return true
			}}
			if q.root.match(oi, e) {
				res.Objects = append(res.Objects, oi)
				if len(fields) > 0 {
					res.TextFields[b+"/"+oi.Key] = fields
				}
			}
			if len(res.Objects) >= o.Limit || res.Scanned >= o.MaxScan {
				res.Truncated, res.Next = true, b+"/"+oi.Key
				return true
			}
		}
		return false
	}
	// lookup asks for every text condition but skip on the keys of page.
	lookup := func(b string, page []storage.ObjectInfo, skip *cond, known map[*cond]map[string]TextMatch) error {
		if len(page) == 0 {
			return nil
		}
		keys := make([]string, len(page))
		for i, oi := range page {
			keys[i] = oi.Key
		}
		for _, c := range conds {
			if c == skip {
				continue
			}
			if _, done := known[c]; done {
				continue // the same condition object appears once; defensive
			}
			m, err := o.Text.Contains(ctx, b, c.val, keys)
			if err != nil {
				return err
			}
			known[c] = m
		}
		return nil
	}
	for _, b := range buckets {
		if startBucket != "" && b < startBucket {
			continue
		}
		after := ""
		if b == startBucket {
			after = startKey
		}
		if driver != nil {
			if floor := prefixFloor(prefix); after < floor {
				after = floor
			}
			for {
				if err := ctx.Err(); err != nil {
					return res, err
				}
				ms, more, err := o.Text.Candidates(ctx, b, driver.val, after, textPage)
				if err != nil {
					return res, err
				}
				var page []storage.ObjectInfo
				known := map[*cond]map[string]TextMatch{driver: {}}
				past := false
				for _, m := range ms {
					after = m.Key
					if !strings.HasPrefix(m.Key, prefix) {
						if m.Key > prefix {
							past = true // candidates are in key order
							break
						}
						continue
					}
					oi, err := st.StatObject(ctx, b, m.Key, "")
					if errors.Is(err, storage.ErrObjectNotFound) || err == nil && oi.DeleteMarker {
						continue // removed since it was indexed
					}
					if err != nil {
						return res, err // not a partial answer that looks complete
					}
					page = append(page, oi)
					known[driver][m.Key] = m
				}
				if err := lookup(b, page, driver, known); err != nil {
					return res, err
				}
				if evaluate(b, page, known) {
					return res, nil
				}
				if !more || past || len(ms) == 0 {
					break
				}
			}
			continue
		}
		if after < prefix {
			after = ""
		}
		for {
			if err := ctx.Err(); err != nil {
				return res, err
			}
			page, err := l.ListObjects(ctx, b, prefix, "", after, textPage)
			if errors.Is(err, storage.ErrBucketNotFound) {
				break
			}
			if err != nil {
				return res, err
			}
			known := map[*cond]map[string]TextMatch{}
			if err := lookup(b, page.Objects, nil, known); err != nil {
				return res, err
			}
			if evaluate(b, page.Objects, known) {
				return res, nil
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
	return res, nil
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

func sortedUnique(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	j := 0
	for i, s := range out {
		if i == 0 || s != out[j-1] {
			out[j] = s
			j++
		}
	}
	return out[:j]
}
