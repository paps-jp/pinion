// SPDX-License-Identifier: MIT OR Apache-2.0

package admin

import (
	"net/http"
	"strconv"
	"time"

	"github.com/paps-jp/pinion/internal/iam"
	"github.com/paps-jp/pinion/internal/search"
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
}

// SearchResult is the answer of GET /search.
type SearchResult struct {
	Query     string      `json:"query"`
	Objects   []SearchHit `json:"objects"`
	Scanned   int         `json:"scanned"`
	Truncated bool        `json:"truncated"`
	Next      string      `json:"next,omitempty"`
}

// canList reports whether id may list a bucket (IAM policies).
func (h *Handler) canList(id iam.Identity, bucket string) bool {
	if id.Root || h.IAM == nil {
		return true
	}
	return h.IAM.Authorize(id, iam.Request{Action: "s3:ListBucket", Resource: "arn:aws:s3:::" + bucket}) == iam.Allow
}

// search serves GET /search?q=&bucket=&limit=&after=. Results are limited
// to buckets the caller may list (s3:ListBucket), like a listing would be.
func (h *Handler) search(w http.ResponseWriter, r *http.Request, id iam.Identity) error {
	qv := r.URL.Query()
	q, err := search.Parse(qv.Get("q"))
	if err != nil {
		return errf(http.StatusBadRequest, "InvalidQuery", "Example: tag.project=x AND size>1GB AND modified<7d AND key^logs/", "%v", err)
	}
	limit := 100
	if v := qv.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 10000 {
			return errf(http.StatusBadRequest, "InvalidRequest", "", "limit must be 1-10000")
		}
		limit = n
	}
	var buckets []string
	if b := qv.Get("bucket"); b != "" {
		if _, err := h.Layer.BucketInfo(r.Context(), b); err != nil {
			return err
		}
		if !h.canList(id, b) {
			return errf(http.StatusForbidden, "AccessDenied", "Searching needs s3:ListBucket on the bucket.", "%s may not list %s", id.Username, b)
		}
		buckets = []string{b}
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
	res, err := search.Run(r.Context(), h.Layer, q, search.Options{Buckets: buckets, Limit: limit, After: qv.Get("after")})
	if err != nil {
		if r.Context().Err() != nil {
			return r.Context().Err()
		}
		return errf(http.StatusBadRequest, "InvalidRequest", "", "%v", err)
	}
	out := SearchResult{Query: q.String(), Objects: []SearchHit{}, Scanned: res.Scanned, Truncated: res.Truncated, Next: res.Next}
	for _, o := range res.Objects {
		out.Objects = append(out.Objects, SearchHit{Bucket: o.Bucket, Key: o.Key, Size: o.Size, ETag: o.ETag, Modified: o.ModTime.UTC(),
			ContentType: o.ContentType, VersionID: o.VersionID, Tags: o.Tags, Meta: o.UserMeta})
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}
