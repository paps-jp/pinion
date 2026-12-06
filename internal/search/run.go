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
	// Sort orders a query whose matches must all hold one text term:
	// "relevance" (the default for such queries) or "key". Other queries
	// are always in key order.
	Sort string
	// Snippets returns, for queries with text: terms, the text around the
	// term of each match.
	Snippets bool
	// Bundle shapes the documents of bundles listed under their objects
	// (queries with text: terms).
	Bundle BundleOptions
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
	// Snippets maps bucket + "/" + key of a match to the text around its
	// text term (Options.Snippets).
	Snippets map[string][]Snippet `json:"-"`
	// Documents maps bucket + "/" + key of a matching bundle to its
	// matching documents.
	Documents map[string]Documents `json:"-"`
	// Relevance reports matches in relevance order (else key order).
	Relevance bool `json:"-"`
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
