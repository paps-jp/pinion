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
}

// Result is one page of matches.
type Result struct {
	Objects   []storage.ObjectInfo `json:"objects"`
	Scanned   int                  `json:"scanned"`
	Truncated bool                 `json:"truncated"`
	// Next resumes the search (bucket + "/" + key of the last scanned entry).
	Next string `json:"next,omitempty"`
}

// Run searches buckets in order.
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
	startBucket, startKey := "", ""
	if o.After != "" {
		if i := strings.IndexByte(o.After, '/'); i > 0 {
			startBucket, startKey = o.After[:i], o.After[i+1:]
		} else {
			return res, errors.New("invalid search cursor")
		}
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
