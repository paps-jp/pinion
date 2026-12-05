// SPDX-License-Identifier: MIT OR Apache-2.0

// Package server answers search/v1 calls from Pinion with the index.
// Search terms are never logged.
package server

import (
	"errors"
	"log/slog"
	"sort"

	"github.com/paps-jp/pinion/plugins/search-text/index"
	"github.com/paps-jp/pinion/sdk/go/plugin"
)

// DefaultLimit is the number of candidates of a SearchText without limit.
const DefaultLimit = 1000

// Handler implements plugin.SearchHandler.
type Handler struct {
	Store *index.Store
	Log   *slog.Logger
}

var _ plugin.SearchHandler = (*Handler)(nil)

func (h *Handler) log() *slog.Logger {
	if h.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return h.Log
}

// IndexObjects indexes the items, bucket by bucket.
func (h *Handler) IndexObjects(r *plugin.IndexRequest) *plugin.IndexResponse {
	var order []string
	byBucket := map[string][]index.Item{}
	for _, it := range r.Items {
		if _, ok := byBucket[it.Bucket]; !ok {
			order = append(order, it.Bucket)
		}
		byBucket[it.Bucket] = append(byBucket[it.Bucket], index.Item{Key: it.Key, VersionID: it.VersionID, ETag: it.ETag,
			ContentType: it.ContentType, Size: it.Size, Modified: it.ModifiedUnixNano, Body: it.Body, Removed: it.Removed, Skipped: it.Skipped})
	}
	if r.BackfillBucket != "" {
		if _, ok := byBucket[r.BackfillBucket]; !ok {
			order = append(order, r.BackfillBucket)
		}
	}
	for _, name := range order {
		b, err := h.Store.Bucket(name, true)
		if err != nil {
			return &plugin.IndexResponse{Error: err.Error()}
		}
		var bf *index.Backfill
		if name == r.BackfillBucket {
			bf = &index.Backfill{After: r.BackfillAfter, Done: r.BackfillDone}
		}
		if err := b.Apply(byBucket[name], bf); err != nil {
			h.log().Warn("indexing failed", "bucket", name, "err", err)
			return &plugin.IndexResponse{Error: "indexing " + name + " failed: " + err.Error()}
		}
	}
	return &plugin.IndexResponse{}
}

// errSearch hides the details of a failed search (they never hold the
// term, but keep the message plain).
var errSearch = errors.New("the text index could not be read; it is being rebuilt")

// SearchText returns candidates in key order.
func (h *Handler) SearchText(r *plugin.SearchTextRequest) (*plugin.SearchTextResponse, error) {
	b, err := h.Store.Bucket(r.Bucket, false)
	if err != nil {
		return nil, err
	}
	if b == nil {
		return &plugin.SearchTextResponse{}, nil // nothing indexed yet
	}
	ms, err := b.Search(r.Term)
	if errors.Is(err, index.ErrNoTerm) {
		return &plugin.SearchTextResponse{Error: "a text: term needs two letters or digits in a row",
			Hint: "One CJK character alone cannot be searched; use two or more (text:請求 rather than text:請)."}, nil
	}
	if err != nil {
		h.log().Warn("text search failed", "bucket", r.Bucket, "err", err)
		return nil, errSearch
	}
	out := &plugin.SearchTextResponse{}
	add := func(m index.Match) {
		out.Candidates = append(out.Candidates, plugin.TextCandidate{Key: m.Key, VersionID: m.VersionID, ETag: m.ETag, Fields: []string{m.Field.String()}})
	}
	if len(r.Keys) > 0 {
		for _, k := range r.Keys {
			i := sort.Search(len(ms), func(i int) bool { return ms[i].Key >= k })
			if i < len(ms) && ms[i].Key == k {
				add(ms[i])
			}
		}
		sort.Slice(out.Candidates, func(i, j int) bool { return out.Candidates[i].Key < out.Candidates[j].Key })
		return out, nil
	}
	limit := r.Limit
	if limit <= 0 {
		limit = DefaultLimit
	}
	i := 0
	if r.After != "" {
		i = sort.Search(len(ms), func(i int) bool { return ms[i].Key > r.After })
	}
	for ; i < len(ms) && len(out.Candidates) < limit; i++ {
		add(ms[i])
	}
	out.Truncated = i < len(ms)
	return out, nil
}

// IndexStatus describes the indexes.
func (h *Handler) IndexStatus(r *plugin.IndexStatusRequest) *plugin.IndexStatusResponse {
	names := h.Store.Names()
	if r.Bucket != "" {
		names = []string{r.Bucket}
	}
	out := &plugin.IndexStatusResponse{}
	for _, n := range names {
		b, err := h.Store.Bucket(n, false)
		if err != nil || b == nil {
			continue
		}
		st := b.Status()
		s := plugin.BucketIndexStatus{Bucket: n, Objects: st.Objects, BackfillAfter: st.BackfillAfter, BackfillDone: st.BackfillDone,
			UpdatedUnixNano: st.Updated, DiskBytes: st.DiskBytes}
		reasons := make([]string, 0, len(st.Skipped))
		for reason, c := range st.Skipped {
			s.Skipped += c
			reasons = append(reasons, reason)
		}
		sort.Strings(reasons)
		for _, reason := range reasons {
			s.SkipReasons = append(s.SkipReasons, plugin.SkipCount{Reason: reason, Count: st.Skipped[reason]})
		}
		out.Buckets = append(out.Buckets, s)
	}
	return out
}

// DropIndex deletes a bucket's index.
func (h *Handler) DropIndex(r *plugin.DropIndexRequest) *plugin.DropIndexResponse {
	if err := h.Store.Drop(r.Bucket); err != nil {
		return &plugin.DropIndexResponse{Error: err.Error()}
	}
	return &plugin.DropIndexResponse{}
}
