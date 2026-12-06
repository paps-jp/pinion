// SPDX-License-Identifier: MIT OR Apache-2.0

package admin

import (
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/paps-jp/pinion/internal/iam"
	"github.com/paps-jp/pinion/internal/search"
	"github.com/paps-jp/pinion/internal/storage"
	"github.com/paps-jp/pinion/internal/textindex"
)

// SearchHit is one object in a search result.
type SearchHit struct {
	Bucket      string            `json:"bucket"`
	Key         string            `json:"key"`
	Size        int64             `json:"size"`
	ETag        string            `json:"etag"`
	Modified    time.Time         `json:"modified"`
	ContentType string            `json:"contentType,omitempty"`
	VersionID   string            `json:"versionId,omitempty"`
	Tags        map[string]string `json:"tags,omitempty"`
	Meta        map[string]string `json:"meta,omitempty"`
	// TextFields tells where the text: terms appear (title, heading,
	// description, alt, body).
	TextFields []string `json:"textFields,omitempty"`
	// Snippets is the text around the text: term (object contents: only
	// returned to callers who may read the object).
	Snippets []search.Snippet `json:"snippets,omitempty"`
	// Documents are the matching documents of a bundle (an object holding
	// many documents, such as JSON Lines), best first, at most perObject;
	// DocumentsMatched counts them all.
	Documents        []search.Document `json:"documents,omitempty"`
	DocumentsMatched int               `json:"documentsMatched,omitempty"`
}

// SearchResult is the answer of GET and POST /search.
type SearchResult struct {
	Query     string      `json:"query"`
	Objects   []SearchHit `json:"objects"`
	Scanned   int         `json:"scanned"`
	Truncated bool        `json:"truncated"`
	Next      string      `json:"next,omitempty"`
	// Indexing lists searched buckets whose contents are still being
	// indexed: their text: results may be incomplete.
	Indexing []string `json:"indexing,omitempty"`
	// Sort is the order of Objects: "relevance" or "key".
	Sort string `json:"sort,omitempty"`
}

// searchRequest is the body of POST /search.
type searchRequest struct {
	Q      string `json:"q"`
	Bucket string `json:"bucket,omitempty"`
	Limit  int    `json:"limit,omitempty"`
	After  string `json:"after,omitempty"`
	// Sort is "relevance" (the default when every match must hold one
	// text: term) or "key".
	Sort string `json:"sort,omitempty"`
	// PerObject bounds the documents of a bundle listed under it (default
	// 10); PerGroup keeps at most this many documents of a group, best
	// first (default: no limit); Dedupe keeps only the newest document of
	// each document key (default true).
	PerObject int   `json:"perObject,omitempty"`
	PerGroup  int   `json:"perGroup,omitempty"`
	Dedupe    *bool `json:"dedupe,omitempty"`
}

// Limits of the bundle options of a search.
const (
	maxPerObject = 1000
	maxPerGroup  = 100000
)

// canList reports whether id may list a bucket (IAM policies).
func (h *Handler) canList(id iam.Identity, bucket string) bool {
	if id.Root || h.IAM == nil {
		return true
	}
	return h.IAM.Authorize(id, iam.Request{Action: "s3:ListBucket", Resource: "arn:aws:s3:::" + bucket}) == iam.Allow
}

// canRead reports whether id may read an object (IAM policies).
func (h *Handler) canRead(id iam.Identity, bucket, key string) bool {
	if id.Root || h.IAM == nil {
		return true
	}
	return h.IAM.Authorize(id, iam.Request{Action: "s3:GetObject", Resource: "arn:aws:s3:::" + bucket + "/" + key}) == iam.Allow
}

// canCount reports whether id may count the documents of a bucket: counts
// tell about the contents of every object, so the IAM policies must allow
// listing the bucket and reading each of its objects whatever the request,
// with no Deny that may reach a part of it (iam.Store.AllowsAll).
func (h *Handler) canCount(id iam.Identity, bucket string) bool {
	if id.Root || h.IAM == nil {
		return true
	}
	return h.IAM.AllowsAll(id, "s3:ListBucket", "arn:aws:s3:::"+bucket) &&
		h.IAM.AllowsAll(id, "s3:GetObject", "arn:aws:s3:::"+bucket+"/*")
}

const queryExample = "Example: tag.project=x AND size>1GB AND modified<7d AND key^logs/ (text:WORD searches contents)"

// search serves GET /search?q=&bucket=&limit=&after=. Results are limited
// to buckets the caller may list (s3:ListBucket), like a listing would be.
// Queries with text: terms must use POST, so the words stay out of URLs.
func (h *Handler) search(w http.ResponseWriter, r *http.Request, id iam.Identity) error {
	qv := r.URL.Query()
	q, err := search.Parse(qv.Get("q"))
	if err != nil {
		return errf(http.StatusBadRequest, "InvalidQuery", queryExample, "%v", err)
	}
	if q.HasText() {
		return errf(http.StatusBadRequest, "TextSearchNeedsPost",
			`Send queries with text: as POST /pinion/admin/v1/search with a JSON body {"q": "..."}, so the words stay out of URLs and logs.`,
			"text: terms are not accepted in a URL")
	}
	limit := 100
	if v := qv.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 10000 {
			return errf(http.StatusBadRequest, "InvalidRequest", "", "limit must be 1-10000")
		}
		limit = n
	}
	return h.runSearch(w, r, id, q, qv.Get("bucket"), limit, qv.Get("after"), "", search.BundleOptions{Dedupe: true})
}

// searchPost serves POST /search with a JSON body (any query, including
// text: terms).
func (h *Handler) searchPost(w http.ResponseWriter, r *http.Request, id iam.Identity, body io.Reader) error {
	var req searchRequest
	if err := decode(body, &req); err != nil {
		return err
	}
	q, err := search.Parse(req.Q)
	if err != nil {
		return errf(http.StatusBadRequest, "InvalidQuery", queryExample, "%v", err)
	}
	if req.Limit == 0 {
		req.Limit = 100
	}
	if req.Limit < 1 || req.Limit > 10000 {
		return errf(http.StatusBadRequest, "InvalidRequest", "", "limit must be 1-10000")
	}
	switch req.Sort {
	case "", "relevance", "key":
	default:
		return errf(http.StatusBadRequest, "InvalidRequest", `Use "relevance" or "key".`, "unknown sort %q", req.Sort)
	}
	if req.PerObject < 0 || req.PerObject > maxPerObject {
		return errf(http.StatusBadRequest, "InvalidRequest", "", "perObject must be 1-%d", maxPerObject)
	}
	if req.PerGroup < 0 || req.PerGroup > maxPerGroup {
		return errf(http.StatusBadRequest, "InvalidRequest", "", "perGroup must be 1-%d", maxPerGroup)
	}
	bo := search.BundleOptions{PerObject: req.PerObject, PerGroup: req.PerGroup, Dedupe: req.Dedupe == nil || *req.Dedupe}
	return h.runSearch(w, r, id, q, req.Bucket, req.Limit, req.After, req.Sort, bo)
}

func (h *Handler) runSearch(w http.ResponseWriter, r *http.Request, id iam.Identity, q *search.Query, bucket string, limit int, after, sortBy string,
	bo search.BundleOptions) error {
	var buckets []string
	if bucket != "" {
		if _, err := h.Layer.BucketInfo(r.Context(), bucket); err != nil {
			return err
		}
		if !h.canList(id, bucket) {
			return errf(http.StatusForbidden, "AccessDenied", "Searching needs s3:ListBucket on the bucket.", "%s may not list %s", id.Username, bucket)
		}
		buckets = []string{bucket}
	} else {
		bs, err := h.Layer.ListBuckets(r.Context())
		if err != nil {
			return err
		}
		for _, b := range bs {
			if h.canList(id, b.Name) {
				buckets = append(buckets, b.Name)
			}
		}
	}
	o := search.Options{Buckets: buckets, Limit: limit, After: after, Sort: sortBy, Snippets: true, Bundle: bo}
	if q.HasText() {
		if h.Text != nil {
			o.Text = h.Text
		}
		o.Readable = func(b, k string) bool { return h.canRead(id, b, k) }
	}
	res, err := search.Run(r.Context(), h.Layer, q, o)
	if err != nil {
		if r.Context().Err() != nil {
			return r.Context().Err()
		}
		return searchErr(err, bucket != "")
	}
	out := SearchResult{Query: q.String(), Objects: []SearchHit{}, Scanned: res.Scanned, Truncated: res.Truncated, Next: res.Next, Sort: "key"}
	if res.Relevance {
		out.Sort = "relevance"
	}
	for _, o := range res.Objects {
		k := o.Bucket + "/" + o.Key
		docs := res.Documents[k]
		out.Objects = append(out.Objects, SearchHit{Bucket: o.Bucket, Key: o.Key, Size: o.Size, ETag: o.ETag, Modified: o.ModTime.UTC(),
			ContentType: o.ContentType, VersionID: o.VersionID, Tags: o.Tags, Meta: o.UserMeta, TextFields: res.TextFields[k], Snippets: res.Snippets[k],
			Documents: docs.Docs, DocumentsMatched: docs.Matched})
	}
	if q.HasText() && h.Text != nil {
		out.Indexing = h.Text.Indexing(r.Context(), buckets)
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// searchErr maps search errors. The messages never contain the query.
func searchErr(err error, oneBucket bool) error {
	var te *textindex.TermError
	switch {
	case errors.As(err, &te):
		return errf(http.StatusBadRequest, "InvalidQuery", te.Hint, "%s", te.Msg)
	case errors.Is(err, search.ErrNoTextSearch), errors.Is(err, textindex.ErrNoPlugin):
		return errf(http.StatusServiceUnavailable, "SearchUnavailable",
			"Text search needs the bundled plugin pinion-search-text: check `pinion plugin status` and that PINION_BUNDLED_PLUGINS is not off. Searches without text: work as before.",
			"text search is not available on this server")
	case errors.Is(err, textindex.ErrUnavailable):
		return errf(http.StatusServiceUnavailable, "SearchUnavailable",
			"The text search plugin is not answering; check `pinion plugin status` and the server log. Searches without text: work as before.",
			"the text search plugin failed")
	case errors.Is(err, search.ErrTextNotEnabled):
		what := "any bucket you may list"
		if oneBucket {
			what = "the bucket"
		}
		return errf(http.StatusBadRequest, "TextSearchNotEnabled",
			"Enable it with `pinion search-text enable ALIAS/BUCKET` (an administrator).", "text search is not enabled for %s", what)
	}
	return errf(http.StatusBadRequest, "InvalidRequest", "", "%v", err)
}

// countRequest is the body of POST /search/count.
type countRequest struct {
	Bucket string `json:"bucket"`
	// Q is empty (count every document) or one text: term.
	Q      string    `json:"q,omitempty"`
	Verify bool      `json:"verify,omitempty"`
	From   time.Time `json:"from,omitzero"`
	To     time.Time `json:"to,omitzero"`
	By     []string  `json:"by,omitempty"`
	TZ     string    `json:"tz,omitempty"`
	Limit  int       `json:"limit,omitempty"`
	// Dedupe counts a document key once in each row.
	Dedupe bool `json:"dedupe,omitempty"`
}

// countRows is the most rows a count returns.
const countRows = 1000

// searchCount serves POST /search/count: the number of documents of a
// bucket (bundle documents, one per other object), optionally holding a
// text: term, split by day and group. It needs s3:ListBucket on the
// bucket and s3:GetObject on every object of it (canCount: counts tell
// about contents). The term is never logged or returned.
func (h *Handler) searchCount(w http.ResponseWriter, r *http.Request, id iam.Identity, body io.Reader) error {
	var req countRequest
	if err := decode(body, &req); err != nil {
		return err
	}
	if req.Bucket == "" {
		return errf(http.StatusBadRequest, "InvalidRequest", `Send {"bucket": "NAME", "q": "text:WORD", "by": ["day"]}.`, "bucket is missing")
	}
	term, err := countTerm(req.Q)
	if err != nil {
		return err
	}
	for _, by := range req.By {
		if by != "day" && by != "group" {
			return errf(http.StatusBadRequest, "InvalidRequest", `Split by "day" and/or "group".`, "unknown split %q", by)
		}
	}
	if req.Limit == 0 {
		req.Limit = countRows
	}
	if req.Limit < 1 || req.Limit > countRows {
		return errf(http.StatusBadRequest, "InvalidRequest", "", "limit must be 1-%d", countRows)
	}
	if !req.From.IsZero() && !req.To.IsZero() && !req.From.Before(req.To) {
		return errf(http.StatusBadRequest, "InvalidRequest", "", "from must be before to")
	}
	if _, err := h.Layer.BucketInfo(r.Context(), req.Bucket); err != nil {
		return err
	}
	if !h.canCount(id, req.Bucket) {
		return errf(http.StatusForbidden, "AccessDenied",
			"Counting needs s3:ListBucket on the bucket and s3:GetObject on every object of it (BUCKET/*), with no Deny or condition on a part of it. Searching still shows the objects you may read.",
			"%s may not count %s", id.Username, req.Bucket)
	}
	if h.Text == nil {
		return searchErr(search.ErrNoTextSearch, true)
	}
	rows, more, err := h.Text.Count(r.Context(), textindex.CountQuery{Bucket: req.Bucket, Term: term, Verify: req.Verify,
		From: req.From, To: req.To, By: req.By, TZ: req.TZ, Limit: req.Limit, Dedupe: req.Dedupe})
	if err != nil {
		if r.Context().Err() != nil {
			return r.Context().Err()
		}
		if errors.Is(err, textindex.ErrNotEnabled) {
			return searchErr(search.ErrTextNotEnabled, true)
		}
		if errors.Is(err, textindex.ErrNoCount) {
			return errf(http.StatusNotImplemented, "NotImplemented", "Update the text search plugin (pinion-search-text).", "%v", err)
		}
		return searchErr(err, true)
	}
	if rows == nil {
		rows = []textindex.CountRow{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"bucket": req.Bucket, "rows": rows, "truncated": more})
	return nil
}

// countTerm returns the term of a count's query: "" or one text: term. A
// count takes nothing else, so everything after text: is the term, spaces
// too (text:new york is the term "new york", as text:"new york").
func countTerm(q string) (string, error) {
	if strings.TrimSpace(q) == "" {
		return "", nil
	}
	parsed, err := search.Parse(q)
	if err == nil {
		if t, ok := parsed.TextTerm(); ok {
			return t, nil
		}
	}
	s := strings.TrimSpace(q)
	if len(s) > 5 && strings.EqualFold(s[:5], "text:") {
		if rest := strings.TrimSpace(s[5:]); plainWords(rest) {
			return rest, nil
		}
	}
	if err != nil {
		return "", errf(http.StatusBadRequest, "InvalidQuery", "Use one text: term, such as text:invoice.", "%v", err)
	}
	return "", errf(http.StatusBadRequest, "InvalidQuery", "Use one text: term, such as text:invoice, or none to count every document.",
		"a count takes one text: term only")
}

// plainWords reports words without anything of the query language
// (conditions, quotes, AND/OR/NOT), so they can only be one term.
func plainWords(s string) bool {
	if s == "" || strings.ContainsAny(s, `"=<>~:()`) {
		return false
	}
	for _, w := range strings.Fields(s) {
		if w == "AND" || w == "OR" || w == "NOT" {
			return false
		}
	}
	return true
}

// textIndex serves /text-index (GET: status), /text-index/BUCKET (GET:
// status, PUT: enable, ?dryRun=true for an estimate only, with an optional
// body {"bundles": [...]}; DELETE: disable).
func (h *Handler) textIndex(w http.ResponseWriter, r *http.Request, id iam.Identity, bucket string, body io.Reader) error {
	if err := h.allow(id, "admin:TextIndex"); err != nil {
		return err
	}
	if h.Text == nil {
		return errf(http.StatusServiceUnavailable, "SearchUnavailable",
			"Text search needs the bundled plugin pinion-search-text: check `pinion plugin status` and that PINION_BUNDLED_PLUGINS is not off.",
			"text search is not available on this server")
	}
	ctx := r.Context()
	bucket, sub, _ := strings.Cut(bucket, "/")
	if bucket != "" {
		if _, err := h.Layer.BucketInfo(ctx, bucket); err != nil {
			return err
		}
	}
	switch {
	case sub == "skipped" && r.Method == http.MethodGet:
		qv := r.URL.Query()
		limit := 100
		if v := qv.Get("limit"); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 || n > 1000 {
				return errf(http.StatusBadRequest, "InvalidRequest", "", "limit must be 1-1000")
			}
			limit = n
		}
		res, err := h.Text.Skipped(ctx, bucket, qv.Get("reason"), qv.Get("after"), limit)
		if err != nil {
			return textIndexErr(err)
		}
		type item struct {
			Key    string `json:"key"`
			Reason string `json:"reason"`
		}
		out := struct {
			Objects   []item `json:"objects"`
			Truncated bool   `json:"truncated"`
			Next      string `json:"next,omitempty"`
		}{Objects: []item{}, Truncated: res.Truncated}
		for _, o := range res.Objects {
			out.Objects = append(out.Objects, item{o.Key, o.Reason})
		}
		if res.Truncated && len(res.Objects) > 0 {
			out.Next = res.Objects[len(res.Objects)-1].Key
		}
		writeJSON(w, http.StatusOK, out)
		return nil
	case sub == "reindex" && r.Method == http.MethodPost:
		prefix := r.URL.Query().Get("prefix")
		if err := h.Text.Reindex(ctx, bucket, prefix); err != nil {
			if errors.Is(err, textindex.ErrNotEnabled) {
				return errf(http.StatusBadRequest, "TextSearchNotEnabled", "Enable it with `pinion search-text enable ALIAS/BUCKET`.", "%v", err)
			}
			return textIndexErr(err)
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"bucket": bucket, "prefix": prefix, "reindexing": true})
		return nil
	case sub != "":
		return errf(http.StatusNotFound, "NotFound", "Use /text-index/BUCKET, /text-index/BUCKET/skipped or /text-index/BUCKET/reindex.", "no such text-index endpoint")
	case r.Method == http.MethodGet:
		st, err := h.Text.Status(ctx, bucket)
		if err != nil {
			return textIndexErr(err)
		}
		resp := map[string]any{"buckets": st}
		if h.Text.DutyNode != nil {
			resp["duty"] = h.Text.DutyNode() // the node holding the index (a cluster)
		}
		writeJSON(w, http.StatusOK, resp)
		return nil
	case r.Method == http.MethodPut && bucket != "":
		var req struct {
			Bundles *[]storage.TextBundle `json:"bundles"`
		}
		if err := decode(body, &req); err != nil {
			return err
		}
		var eo textindex.EnableOptions
		if req.Bundles != nil {
			eo.SetBundles, eo.Bundles = true, *req.Bundles
			if err := textindex.ValidateBundles(eo.Bundles); err != nil {
				return textIndexErr(err)
			}
		}
		if err := h.Text.Check(ctx, bucket); err != nil {
			return textIndexErr(err)
		}
		bundles := eo.Bundles // the bundles to be set
		if !eo.SetBundles {
			bundles = h.Text.Bundles(ctx, bucket)
		}
		est, err := h.Text.EstimateWith(ctx, bucket, bundles)
		if err != nil {
			return err
		}
		dry := r.URL.Query().Get("dryRun") == "true"
		if !dry {
			if err := h.Text.Enable(ctx, bucket, eo); err != nil {
				return textIndexErr(err)
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"bucket": bucket, "enabled": !dry || h.Text.Enabled(bucket), "dryRun": dry, "estimate": est})
		return nil
	case r.Method == http.MethodDelete && bucket != "":
		if err := h.Text.Disable(ctx, bucket); err != nil {
			return textIndexErr(err)
		}
		writeJSON(w, http.StatusOK, map[string]any{"bucket": bucket, "enabled": false})
		return nil
	}
	return errf(http.StatusNotFound, "NotFound", "Use GET /text-index[/BUCKET], PUT or DELETE /text-index/BUCKET.", "no such text-index endpoint")
}

func textIndexErr(err error) error {
	var bb *textindex.ErrBadBundle
	switch {
	case errors.As(err, &bb):
		return errf(http.StatusBadRequest, "InvalidRequest",
			`A bundle is {"match": "crawl/*.jsonl", "key": "url", "fields": {"title": "title", "body": "text"}}, with optional group, time and attrs.`, "%v", err)
	case errors.Is(err, textindex.ErrNoPlugin):
		return errf(http.StatusServiceUnavailable, "SearchUnavailable",
			"Text search needs the bundled plugin pinion-search-text: check `pinion plugin status` and that PINION_BUNDLED_PLUGINS is not off.", "%v", err)
	case errors.Is(err, textindex.ErrUnavailable):
		return errf(http.StatusServiceUnavailable, "SearchUnavailable",
			"In a cluster the metadata leader holds the text index; check `pinion cluster status` and try again once one is elected.", "%v", err)
	case errors.Is(err, textindex.ErrEncrypted):
		return errf(http.StatusConflict, "BucketEncrypted",
			"The index of a bucket with default encryption is encrypted with a key from the built-in KMS (PINION_KMS_SECRET_KEY); keys issued by a KMS plugin are not supported yet.", "%v", err)
	}
	var ae *apiError
	if errors.As(err, &ae) || errors.Is(err, storage.ErrBucketNotFound) {
		return err
	}
	return errf(http.StatusServiceUnavailable, "SearchUnavailable", "Check `pinion plugin status` and the server log.", "the text search plugin failed: %v", err)
}

// searchCapabilities serves GET /search/capabilities, for any signed
// caller: whether text: searches are available, and the buckets with text
// search the caller may list, with the progress of their indexes (the
// Console shows its "search contents" option from it).
func (h *Handler) searchCapabilities(w http.ResponseWriter, r *http.Request, id iam.Identity) error {
	type bucket struct {
		Bucket       string  `json:"bucket"`
		BackfillDone bool    `json:"backfillDone"`
		Progress     float64 `json:"progress"`
	}
	out := struct {
		Text    bool     `json:"text"`
		Buckets []bucket `json:"buckets"`
	}{Buckets: []bucket{}}
	if h.Text != nil && h.Text.Available() {
		out.Text = true
		if sts, err := h.Text.Status(r.Context(), ""); err == nil {
			for _, s := range sts {
				if s.Enabled && h.canList(id, s.Bucket) {
					out.Buckets = append(out.Buckets, bucket{s.Bucket, s.BackfillDone, s.Progress})
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}
