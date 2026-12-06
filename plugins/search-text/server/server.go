// SPDX-License-Identifier: MIT OR Apache-2.0

// Package server answers search/v1 calls from Pinion with the index.
// Search terms are never logged.
package server

import (
	"encoding/json"
	"errors"
	"log/slog"
	"sort"
	"time"

	"github.com/paps-jp/pinion/plugins/search-text/extract"
	"github.com/paps-jp/pinion/plugins/search-text/index"
	"github.com/paps-jp/pinion/sdk/go/plugin"
)

// DefaultLimit is the number of candidates of a SearchText without limit.
const DefaultLimit = 1000

// SnippetContext is the number of characters a snippet shows on each side
// of the term.
const SnippetContext = 40

// Handler implements plugin.SearchHandler.
type Handler struct {
	Store *index.Store
	Log   *slog.Logger
}

var (
	_ plugin.SearchHandler = (*Handler)(nil)
	_ plugin.SearchCounter = (*Handler)(nil)
)

func (h *Handler) log() *slog.Logger {
	if h.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return h.Log
}

// Settings are a bucket's text search settings, from Pinion.
type Settings struct {
	Bundles []extract.Bundle `json:"bundles,omitempty"`
}

// DefaultPerObject is the number of documents of a bundle returned per
// object.
const DefaultPerObject = 10

// CheckBudget bounds the checks of one search or count against the stored
// texts. It is below the call timeout of the manifest (60s), so a heavy
// check answers with an error the caller can act on instead of timing out
// (and Pinion counting the plugin as failing), and stops using the CPU.
const CheckBudget = 45 * time.Second

// PageBudget ends a page of a search in key order early, with the objects
// found so far and Truncated set: the caller asks for the rest from the
// last one, and no page takes much longer than this.
const PageBudget = 15 * time.Second

// tooSlow is the answer when the checks did not end within CheckBudget.
const (
	tooSlow     = "checking the text took too long"
	tooSlowHint = "Narrow the time range (from, to), or count without verify (N-grams alone, much faster)."
)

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
		b, err := h.Store.BucketKey(name, true, r.IndexKeys[name])
		if err != nil {
			return &plugin.IndexResponse{Error: err.Error()}
		}
		var bf *index.Backfill
		if name == r.BackfillBucket {
			bf = &index.Backfill{After: r.BackfillAfter, Done: r.BackfillDone}
		}
		opts := index.ApplyOptions{NoText: r.Config["store_text"] == "false"}
		if r.Settings != "" {
			var st Settings
			if err := json.Unmarshal([]byte(r.Settings), &st); err != nil {
				return &plugin.IndexResponse{Error: "bad settings: " + err.Error()}
			}
			opts.Bundles = st.Bundles
		}
		if err := b.ApplyWith(byBucket[name], bf, opts); err != nil {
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
	b, err := h.Store.BucketKey(r.Bucket, false, r.IndexKey)
	if err != nil {
		return nil, err
	}
	if b == nil {
		return &plugin.SearchTextResponse{}, nil // nothing indexed yet
	}
	per := r.PerObject
	if per <= 0 {
		per = DefaultPerObject
	}
	limit := r.Limit
	if limit <= 0 {
		limit = DefaultLimit
	}
	out := &plugin.SearchTextResponse{}
	var page []*object
	if r.PerGroup > 0 {
		page, out.Truncated, err = whole(b, r, limit)
	} else {
		page, out.Truncated, out.Cursor, err = paged(b, r, limit, per)
	}
	if errors.Is(err, index.ErrNoTerm) {
		return &plugin.SearchTextResponse{Error: "a text: term needs two letters or digits in a row",
			Hint: "One CJK character alone cannot be searched; use two or more (text:請求 rather than text:請)."}, nil
	}
	if errors.Is(err, index.ErrTooSlow) {
		return &plugin.SearchTextResponse{Error: tooSlow, Hint: "Make the term longer or more particular, or search without the check against the text."}, nil
	}
	if err != nil {
		h.log().Warn("text search failed", "bucket", r.Bucket, "err", err)
		return nil, errSearch
	}
	var snippets map[index.DocRef]index.Snippet
	if r.Snippets && len(page) > 0 {
		var refs []index.DocRef
		for _, o := range page {
			if len(o.docs) == 0 {
				refs = append(refs, index.DocRef{Key: o.best.Key})
			}
			for _, d := range o.docs[:min(per, len(o.docs))] {
				refs = append(refs, index.DocRef{Key: d.Key, Line: d.Line})
			}
		}
		if snippets, err = b.Snippets(refs, r.Term, SnippetContext); err != nil {
			h.log().Warn("text snippets failed", "bucket", r.Bucket, "err", err)
			return nil, errSearch
		}
	}
	snippetOf := func(ref index.DocRef) []plugin.Snippet {
		sn, ok := snippets[ref]
		if !ok {
			return nil
		}
		ps := make([]plugin.SnippetPart, len(sn.Parts))
		for i, p := range sn.Parts {
			ps[i] = plugin.SnippetPart{Text: p.Text, Hit: p.Hit}
		}
		return []plugin.Snippet{{Field: sn.Field.String(), Parts: ps}}
	}
	for _, o := range page {
		m := o.best
		c := plugin.TextCandidate{Key: m.Key, VersionID: m.VersionID, ETag: m.ETag, Fields: []string{m.Field.String()},
			Boundary: m.Boundary, Verified: m.Verified, ModifiedUnixNano: m.Modified, Rank: int(m.Field)}
		if len(o.docs) == 0 {
			c.Snippets = snippetOf(index.DocRef{Key: m.Key})
		} else {
			if m.Time != 0 {
				c.ModifiedUnixNano = m.Time
			}
			c.DocumentsMatched = o.matched
			for _, d := range o.docs[:min(per, len(o.docs))] {
				c.Documents = append(c.Documents, plugin.DocumentHit{Key: d.DocKey, Group: d.Group, TimeUnixNano: d.Time, Line: int(d.Line),
					Rank: int(d.Field), Boundary: d.Boundary, Fields: []string{d.Field.String()}, Attrs: d.Attrs,
					Snippets: snippetOf(index.DocRef{Key: d.Key, Line: d.Line})})
			}
		}
		out.Candidates = append(out.Candidates, c)
	}
	return out, nil
}

// object is a candidate: an object, with the documents of a bundle that
// hold the term gathered under it, ranked by its best document.
type object struct {
	best    index.Match
	docs    []index.Match // documents of a bundle, best first
	matched int           // documents of a bundle that hold the term
}

// paged answers a page, reading only its objects (index.SearchPage): in
// key order after After, or in relevance order from Offset (going on with
// the ranking of Cursor when it is still kept; the cursor of the ranking
// is returned). A page ends early, with Truncated, after PageBudget.
func paged(b *index.Bucket, r *plugin.SearchTextRequest, limit, per int) ([]*object, bool, string, error) {
	now := time.Now()
	pg, err := b.SearchPage(r.Term, index.SearchOptions{Verify: r.Verify, Relevance: r.Sort == "relevance", Dedupe: r.Dedupe,
		Deadline: now.Add(CheckBudget)},
		index.PageOptions{After: r.After, Offset: r.Offset, Keys: r.Keys, Limit: limit, PerObject: per, Soft: now.Add(PageBudget),
			Cursor: r.Cursor})
	if err != nil {
		return nil, false, "", err
	}
	page := make([]*object, 0, len(pg.Objects))
	for _, om := range pg.Objects {
		o := &object{best: om.Docs[0], matched: om.Matched}
		if om.Matched > 0 {
			o.docs = om.Docs
		}
		page = append(page, o)
	}
	return page, pg.More, pg.Cursor, nil
}

// whole answers from every document holding the term: PerGroup needs
// them all.
func whole(b *index.Bucket, r *plugin.SearchTextRequest, limit int) ([]*object, bool, error) {
	ms, err := b.SearchWith(r.Term, index.SearchOptions{Verify: r.Verify, Relevance: r.Sort == "relevance", Dedupe: r.Dedupe,
		Deadline: time.Now().Add(CheckBudget)})
	if err != nil {
		return nil, false, err
	}
	if r.PerGroup > 0 {
		ms = perGroup(ms, r.PerGroup)
	}
	var objs []*object
	byKey := map[string]*object{}
	for _, m := range ms {
		o, ok := byKey[m.Key]
		if !ok {
			o = &object{best: m}
			byKey[m.Key] = o
			objs = append(objs, o)
		}
		if m.DocKey != "" {
			o.docs = append(o.docs, m)
			o.matched++
		}
	}
	if r.Sort != "relevance" {
		// Key order already; within an object the documents by relevance.
		for _, o := range objs {
			sort.SliceStable(o.docs, func(i, j int) bool { return index.Better(&o.docs[i], &o.docs[j]) })
			if len(o.docs) > 0 {
				o.best = o.docs[0]
			}
		}
	}
	switch {
	case len(r.Keys) > 0:
		var page []*object
		for _, k := range r.Keys {
			if o, ok := byKey[k]; ok {
				page = append(page, o)
			}
		}
		sort.Slice(page, func(i, j int) bool { return page[i].best.Key < page[j].best.Key })
		return page, false, nil
	case r.Sort == "relevance":
		from := min(max(r.Offset, 0), len(objs))
		to := min(from+limit, len(objs))
		return objs[from:to], to < len(objs), nil
	default:
		i := 0
		if r.After != "" {
			i = sort.Search(len(objs), func(i int) bool { return objs[i].best.Key > r.After })
		}
		to := min(i+limit, len(objs))
		return objs[i:to], to < len(objs), nil
	}
}

// perGroup keeps the best n bundle documents of each group (documents
// without a group, and objects that are not bundles, are all kept). The
// order of ms is kept.
func perGroup(ms []index.Match, n int) []index.Match {
	order := make([]int, len(ms))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(i, j int) bool { return index.Better(&ms[order[i]], &ms[order[j]]) })
	drop := make([]bool, len(ms))
	seen := map[string]int{}
	for _, i := range order {
		if g := ms[i].Group; ms[i].DocKey != "" && g != "" {
			seen[g]++
			drop[i] = seen[g] > n
		}
	}
	out := ms[:0:0]
	for i, m := range ms {
		if !drop[i] {
			out = append(out, m)
		}
	}
	return out
}

// Count counts documents by day and group.
func (h *Handler) Count(r *plugin.CountRequest) *plugin.CountResponse {
	loc := time.UTC
	if r.TZ != "" {
		l, err := time.LoadLocation(r.TZ)
		if err != nil {
			return &plugin.CountResponse{Error: "unknown time zone", Hint: "Use an IANA time zone such as Asia/Tokyo or UTC."}
		}
		loc = l
	}
	o := index.CountOptions{Term: r.Term, Verify: r.Verify, From: r.FromUnixNano, To: r.ToUnixNano, Loc: loc, Limit: r.Limit,
		Dedupe: r.Dedupe, Deadline: time.Now().Add(CheckBudget)}
	for _, by := range r.By {
		switch by {
		case "day":
			o.ByDay = true
		case "group":
			o.ByGroup = true
		default:
			return &plugin.CountResponse{Error: "unknown split", Hint: `Split by "day" and/or "group".`}
		}
	}
	out := &plugin.CountResponse{}
	b, err := h.Store.BucketKey(r.Bucket, false, r.IndexKey)
	if err != nil || b == nil {
		return out
	}
	rows, more, err := b.Count(o)
	if errors.Is(err, index.ErrNoTerm) {
		return &plugin.CountResponse{Error: "a text: term needs two letters or digits in a row",
			Hint: "One CJK character alone cannot be searched; use two or more."}
	}
	if errors.Is(err, index.ErrTooSlow) {
		return &plugin.CountResponse{Error: tooSlow, Hint: tooSlowHint}
	}
	if err != nil {
		h.log().Warn("text count failed", "bucket", r.Bucket, "err", err)
		return &plugin.CountResponse{Error: "the text index could not be read; it is being rebuilt"}
	}
	for _, row := range rows {
		out.Rows = append(out.Rows, plugin.CountRow{Day: row.Day, Group: row.Group, Count: row.Count})
	}
	out.Truncated = more
	return out
}

// IndexStatus describes the indexes.
func (h *Handler) IndexStatus(r *plugin.IndexStatusRequest) *plugin.IndexStatusResponse {
	names := h.Store.Names()
	if r.Bucket != "" {
		names = []string{r.Bucket}
	}
	out := &plugin.IndexStatusResponse{}
	for _, n := range names {
		// A bucket without a key in the request is reported as it is: an
		// encrypted index opens only with its key.
		var b *index.Bucket
		var err error
		if key, ok := r.IndexKeys[n]; ok {
			b, err = h.Store.BucketKey(n, false, key)
		} else {
			b, err = h.Store.BucketAsIs(n)
		}
		if err != nil || b == nil {
			continue
		}
		st := b.Status()
		s := plugin.BucketIndexStatus{Bucket: n, Objects: st.Objects, BackfillAfter: st.BackfillAfter, BackfillDone: st.BackfillDone,
			UpdatedUnixNano: st.Updated, DiskBytes: st.DiskBytes, Retry: st.Retry, ExtractorVersion: int(extract.Version), MergeNote: st.MergeNote,
			Documents: st.Documents}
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

// ListSkipped lists the objects of a bucket that are not indexed.
func (h *Handler) ListSkipped(r *plugin.ListSkippedRequest) *plugin.ListSkippedResponse {
	out := &plugin.ListSkippedResponse{}
	b, err := h.Store.BucketKey(r.Bucket, false, r.IndexKey)
	if err != nil || b == nil {
		return out
	}
	items, more := b.ListSkipped(r.Reason, r.RetryOnly, r.After, r.Limit)
	for _, it := range items {
		out.Objects = append(out.Objects, plugin.SkippedObject{Key: it.Key, Reason: it.Reason})
	}
	out.Truncated = more
	return out
}

// DropIndex deletes a bucket's index.
func (h *Handler) DropIndex(r *plugin.DropIndexRequest) *plugin.DropIndexResponse {
	if err := h.Store.Drop(r.Bucket); err != nil {
		return &plugin.DropIndexResponse{Error: err.Error()}
	}
	return &plugin.DropIndexResponse{}
}
