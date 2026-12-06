// SPDX-License-Identifier: MIT OR Apache-2.0

package plugin

import (
	"encoding/binary"
	"errors"
)

// errSearchPanic hides a panic's message, which might hold the term.
var errSearchPanic = errors.New("the text search plugin failed")

// search/v1 (gRPC plugins only): index the contents Pinion sends and find
// them. Pinion reads the objects of the buckets where text search is
// enabled and sends their contents with IndexObjects; the plugin never
// reads objects itself. A plugin must not log search terms.

// SearchHandler implements search/v1. Pinion may call the methods
// concurrently. SearchText returns an error when it cannot answer (the
// search fails as unavailable); a term it cannot search is reported in
// SearchTextResponse.Error instead.
type SearchHandler interface {
	IndexObjects(*IndexRequest) *IndexResponse
	SearchText(*SearchTextRequest) (*SearchTextResponse, error)
	IndexStatus(*IndexStatusRequest) *IndexStatusResponse
	DropIndex(*DropIndexRequest) *DropIndexResponse
	ListSkipped(*ListSkippedRequest) *ListSkippedResponse
}

// SearchCounter is implemented by a SearchHandler that counts documents
// (the optional Count RPC). Without it, Count answers Unimplemented and
// Pinion reports that the plugin cannot count.
type SearchCounter interface {
	Count(*CountRequest) *CountResponse
}

var searchHandler SearchHandler

// HandleSearch registers the search/v1 handler (gRPC plugins only).
func HandleSearch(h SearchHandler) { searchHandler = h; addAPI("search/v1") }

// IndexItem is one object, or its removal.
type IndexItem struct {
	Bucket, Key, VersionID, ETag, ContentType string
	Size, ModifiedUnixNano                    int64
	Body                                      []byte
	// Removed: the key has no current version any more.
	Removed bool
	// Skipped: Pinion did not send the body (too-large, encrypted).
	Skipped string
}

// IndexRequest carries objects in the order Pinion read them (a later item
// for the same key wins). Backfill* are set when the items come from
// listing a bucket; store them with the items.
type IndexRequest struct {
	Items          []IndexItem
	Config         map[string]string
	BackfillBucket string
	BackfillAfter  string
	BackfillDone   bool
	// IndexKeys holds the index key of every bucket of the request whose
	// index is to be encrypted (see SearchTextRequest.IndexKey).
	IndexKeys map[string][]byte
	// Settings is the bucket's text search settings (JSON): {"bundles":
	// [...]} names the objects that are bundles of documents.
	Settings string
}

// IndexResponse: a non-empty Error makes Pinion send the items again later.
type IndexResponse struct{ Error string }

// SearchTextRequest asks for the objects of a bucket whose contents hold
// Term, in key order after After (or among Keys when set). With Sort
// "relevance" the order is the plugin's (heavier field, word boundary,
// newer first) and Offset pages instead of After. Verify drops candidates
// whose text does not hold the term; Snippets asks for the text around it.
type SearchTextRequest struct {
	Bucket, Term     string
	Limit            int
	After            string
	Keys             []string
	Config           map[string]string
	Verify, Snippets bool
	Sort             string
	Offset           int
	PerObject        int  // documents of a bundle per object (0: 10)
	Dedupe           bool // keep the newest bundle document of a key
	PerGroup         int  // bundle documents kept per group, best first (0: no limit)
	// IndexKey is set when Pinion encrypts the bucket's index (its objects
	// are encrypted by default): 32 bytes to encrypt everything the plugin
	// writes about the bucket. It is the bucket's: an index made with
	// another key, or plain, must not be used. Keep it in memory only.
	IndexKey []byte
	// Cursor, in relevance order, is the Cursor of the previous page's
	// response: go on with the same ranking from Offset. A plugin that
	// does not know it (or keeps none) answers from Offset.
	Cursor string
}

// DocumentHit is a document of a bundle that holds the term.
type DocumentHit struct {
	Key, Group   string
	TimeUnixNano int64
	Line, Rank   int
	Boundary     bool
	Fields       []string
	Snippets     []Snippet
	Attrs        string // a JSON object
}

// CountRequest asks for counts of documents by day and group (every
// document without Term).
type CountRequest struct {
	Bucket, Term             string
	Verify                   bool
	FromUnixNano, ToUnixNano int64
	By                       []string // "day", "group"
	TZ                       string   // IANA time zone of the days ("": UTC)
	Limit                    int
	Dedupe                   bool   // count a document key once in each row
	IndexKey                 []byte // see SearchTextRequest.IndexKey
}

// CountRow is a count of documents.
type CountRow struct {
	Day, Group string
	Count      int64
}

// CountResponse lists counts, the largest first.
type CountResponse struct {
	Rows        []CountRow
	Truncated   bool
	Error, Hint string
}

// SnippetPart is a piece of a snippet; Hit marks the term.
type SnippetPart struct {
	Text string
	Hit  bool
}

// Snippet is the text around a term in one field.
type Snippet struct {
	Field string
	Parts []SnippetPart
}

// TextCandidate is an object whose indexed contents hold the term.
type TextCandidate struct {
	Key, VersionID, ETag string
	Fields               []string
	Boundary, Verified   bool
	ModifiedUnixNano     int64
	Rank                 int // of the field: body 0, alt 1, description 2, heading 3, title 4
	Snippets             []Snippet
	Documents            []DocumentHit // a bundle: its documents that hold the term
	DocumentsMatched     int
}

// SearchTextResponse lists candidates in key order. Error (which must not
// echo the term) and Hint are shown to the caller.
type SearchTextResponse struct {
	Candidates  []TextCandidate
	Truncated   bool
	Error, Hint string
	// Cursor, in relevance order, may name the ranking of this page (kept
	// for a while) so that the next page goes on with it; Pinion sends it
	// back in SearchTextRequest.Cursor.
	Cursor string
}

// IndexStatusRequest asks for one bucket ("" for all).
type IndexStatusRequest struct {
	Bucket    string
	IndexKeys map[string][]byte // see IndexRequest.IndexKeys
}

// SkipCount counts objects not indexed for one reason.
type SkipCount struct {
	Reason string
	Count  int64
}

// BucketIndexStatus is the state of a bucket's index.
type BucketIndexStatus struct {
	Bucket          string
	Objects         int64
	Skipped         int64
	SkipReasons     []SkipCount
	BackfillAfter   string
	BackfillDone    bool
	UpdatedUnixNano int64
	DiskBytes       int64
	// Retry counts skipped objects the current extractors may handle:
	// Pinion lists them with ListSkipped (RetryOnly) and sends them again.
	Retry            int64
	ExtractorVersion int
	MergeNote        string // why a merge waits
	Documents        int64  // documents of bundles
}

// ListSkippedRequest lists objects not indexed, in key order after After.
type ListSkippedRequest struct {
	Bucket, Reason string
	RetryOnly      bool
	After          string
	Limit          int
	IndexKey       []byte // see SearchTextRequest.IndexKey
}

// SkippedObject is an object that is not indexed.
type SkippedObject struct{ Key, Reason string }

// ListSkippedResponse is a page of skipped objects.
type ListSkippedResponse struct {
	Objects   []SkippedObject
	Truncated bool
}

// Marshal encodes the message.
func (r *ListSkippedRequest) Marshal() []byte {
	e := &encoder{}
	e.str(1, r.Bucket)
	e.str(2, r.Reason)
	e.bool(3, r.RetryOnly)
	e.str(4, r.After)
	e.int(5, int64(r.Limit))
	e.bytes(6, r.IndexKey)
	return e.b
}

// Unmarshal decodes the message.
func (r *ListSkippedRequest) Unmarshal(b []byte) error {
	return decode(b, func(f field) error {
		switch f.num {
		case 1:
			r.Bucket = string(f.b)
		case 2:
			r.Reason = string(f.b)
		case 3:
			r.RetryOnly = f.u != 0
		case 4:
			r.After = string(f.b)
		case 5:
			r.Limit = int(int32(f.u))
		case 6:
			r.IndexKey = clone(f.b)
		}
		return nil
	})
}

// Marshal encodes the message.
func (r *ListSkippedResponse) Marshal() []byte {
	e := &encoder{}
	for _, o := range r.Objects {
		e.msg(1, func(x *encoder) {
			x.str(1, o.Key)
			x.str(2, o.Reason)
		})
	}
	e.bool(2, r.Truncated)
	return e.b
}

// Unmarshal decodes the message.
func (r *ListSkippedResponse) Unmarshal(b []byte) error {
	return decode(b, func(f field) error {
		switch f.num {
		case 1:
			var o SkippedObject
			err := decode(f.b, func(g field) error {
				switch g.num {
				case 1:
					o.Key = string(g.b)
				case 2:
					o.Reason = string(g.b)
				}
				return nil
			})
			r.Objects = append(r.Objects, o)
			return err
		case 2:
			r.Truncated = f.u != 0
		}
		return nil
	})
}

// IndexStatusResponse lists the buckets the plugin has an index of.
type IndexStatusResponse struct{ Buckets []BucketIndexStatus }

// DropIndexRequest discards a bucket's index.
type DropIndexRequest struct{ Bucket string }

// DropIndexResponse reports a failure in Error.
type DropIndexResponse struct{ Error string }

func (e *encoder) strAlways(num int, v string) {
	e.tag(num, 2)
	e.b = binary.AppendUvarint(e.b, uint64(len(v)))
	e.b = append(e.b, v...)
}

func (it *IndexItem) marshal(e *encoder) {
	e.str(1, it.Bucket)
	e.str(2, it.Key)
	e.str(3, it.VersionID)
	e.str(4, it.ETag)
	e.str(5, it.ContentType)
	e.int(6, it.Size)
	e.int(7, it.ModifiedUnixNano)
	e.bytes(8, it.Body)
	e.bool(9, it.Removed)
	e.str(10, it.Skipped)
}

func (it *IndexItem) unmarshal(b []byte) error {
	return decode(b, func(f field) error {
		switch f.num {
		case 1:
			it.Bucket = string(f.b)
		case 2:
			it.Key = string(f.b)
		case 3:
			it.VersionID = string(f.b)
		case 4:
			it.ETag = string(f.b)
		case 5:
			it.ContentType = string(f.b)
		case 6:
			it.Size = int64(f.u)
		case 7:
			it.ModifiedUnixNano = int64(f.u)
		case 8:
			it.Body = clone(f.b)
		case 9:
			it.Removed = f.u != 0
		case 10:
			it.Skipped = string(f.b)
		}
		return nil
	})
}

// Marshal encodes the message.
func (r *IndexRequest) Marshal() []byte {
	e := &encoder{}
	for i := range r.Items {
		e.msg(1, r.Items[i].marshal)
	}
	e.strMap(2, r.Config)
	e.str(3, r.BackfillBucket)
	e.str(4, r.BackfillAfter)
	e.bool(5, r.BackfillDone)
	e.str(6, r.Settings)
	e.bytesMap(7, r.IndexKeys)
	return e.b
}

// Unmarshal decodes the message.
func (r *IndexRequest) Unmarshal(b []byte) error {
	return decode(b, func(f field) error {
		switch f.num {
		case 1:
			var it IndexItem
			if err := it.unmarshal(f.b); err != nil {
				return err
			}
			r.Items = append(r.Items, it)
		case 2:
			return mapEntry(f.b, &r.Config)
		case 3:
			r.BackfillBucket = string(f.b)
		case 4:
			r.BackfillAfter = string(f.b)
		case 5:
			r.BackfillDone = f.u != 0
		case 6:
			r.Settings = string(f.b)
		case 7:
			return bytesMapEntry(f.b, &r.IndexKeys)
		}
		return nil
	})
}

// Marshal encodes the message.
func (r *IndexResponse) Marshal() []byte {
	e := &encoder{}
	e.str(1, r.Error)
	return e.b
}

// Unmarshal decodes the message.
func (r *IndexResponse) Unmarshal(b []byte) error {
	return decode(b, func(f field) error {
		if f.num == 1 {
			r.Error = string(f.b)
		}
		return nil
	})
}

// Marshal encodes the message.
func (r *SearchTextRequest) Marshal() []byte {
	e := &encoder{}
	e.str(1, r.Bucket)
	e.str(2, r.Term)
	e.int(3, int64(r.Limit))
	e.str(4, r.After)
	for _, k := range r.Keys {
		e.strAlways(5, k)
	}
	e.strMap(6, r.Config)
	e.bool(7, r.Verify)
	e.bool(8, r.Snippets)
	e.str(9, r.Sort)
	e.int(10, int64(r.Offset))
	e.int(11, int64(r.PerObject))
	e.bool(12, r.Dedupe)
	e.int(13, int64(r.PerGroup))
	e.bytes(14, r.IndexKey)
	e.str(15, r.Cursor)
	return e.b
}

// Unmarshal decodes the message.
func (r *SearchTextRequest) Unmarshal(b []byte) error {
	return decode(b, func(f field) error {
		switch f.num {
		case 1:
			r.Bucket = string(f.b)
		case 2:
			r.Term = string(f.b)
		case 3:
			r.Limit = int(int32(f.u))
		case 4:
			r.After = string(f.b)
		case 5:
			r.Keys = append(r.Keys, string(f.b))
		case 6:
			return mapEntry(f.b, &r.Config)
		case 7:
			r.Verify = f.u != 0
		case 8:
			r.Snippets = f.u != 0
		case 9:
			r.Sort = string(f.b)
		case 10:
			r.Offset = int(int32(f.u))
		case 11:
			r.PerObject = int(int32(f.u))
		case 12:
			r.Dedupe = f.u != 0
		case 13:
			r.PerGroup = int(int32(f.u))
		case 14:
			r.IndexKey = clone(f.b)
		case 15:
			r.Cursor = string(f.b)
		}
		return nil
	})
}

func (sn *Snippet) marshal(e *encoder) {
	e.str(1, sn.Field)
	for _, p := range sn.Parts {
		e.msg(2, func(x *encoder) {
			x.str(1, p.Text)
			x.bool(2, p.Hit)
		})
	}
}

func (sn *Snippet) unmarshal(b []byte) error {
	return decode(b, func(f field) error {
		switch f.num {
		case 1:
			sn.Field = string(f.b)
		case 2:
			var p SnippetPart
			err := decode(f.b, func(g field) error {
				switch g.num {
				case 1:
					p.Text = string(g.b)
				case 2:
					p.Hit = g.u != 0
				}
				return nil
			})
			sn.Parts = append(sn.Parts, p)
			return err
		}
		return nil
	})
}

func (c *TextCandidate) marshal(e *encoder) {
	e.str(1, c.Key)
	e.str(2, c.VersionID)
	e.str(3, c.ETag)
	for _, f := range c.Fields {
		e.strAlways(4, f)
	}
	e.bool(5, c.Boundary)
	e.int(6, c.ModifiedUnixNano)
	e.bool(7, c.Verified)
	e.int(8, int64(c.Rank))
	for i := range c.Snippets {
		e.msg(9, c.Snippets[i].marshal)
	}
	for i := range c.Documents {
		e.msg(10, c.Documents[i].marshal)
	}
	e.int(11, int64(c.DocumentsMatched))
}

func (d *DocumentHit) marshal(e *encoder) {
	e.str(1, d.Key)
	e.str(2, d.Group)
	e.int(3, d.TimeUnixNano)
	e.int(4, int64(d.Line))
	e.int(5, int64(d.Rank))
	e.bool(6, d.Boundary)
	for _, f := range d.Fields {
		e.strAlways(7, f)
	}
	for i := range d.Snippets {
		e.msg(8, d.Snippets[i].marshal)
	}
	e.str(9, d.Attrs)
}

func (d *DocumentHit) unmarshal(b []byte) error {
	return decode(b, func(f field) error {
		switch f.num {
		case 1:
			d.Key = string(f.b)
		case 2:
			d.Group = string(f.b)
		case 3:
			d.TimeUnixNano = int64(f.u)
		case 4:
			d.Line = int(int32(f.u))
		case 5:
			d.Rank = int(int32(f.u))
		case 6:
			d.Boundary = f.u != 0
		case 7:
			d.Fields = append(d.Fields, string(f.b))
		case 8:
			var sn Snippet
			if err := sn.unmarshal(f.b); err != nil {
				return err
			}
			d.Snippets = append(d.Snippets, sn)
		case 9:
			d.Attrs = string(f.b)
		}
		return nil
	})
}

// Marshal encodes the message.
func (r *CountRequest) Marshal() []byte {
	e := &encoder{}
	e.str(1, r.Bucket)
	e.str(2, r.Term)
	e.bool(3, r.Verify)
	e.int(4, r.FromUnixNano)
	e.int(5, r.ToUnixNano)
	for _, b := range r.By {
		e.strAlways(6, b)
	}
	e.str(7, r.TZ)
	e.int(8, int64(r.Limit))
	e.bool(9, r.Dedupe)
	e.bytes(10, r.IndexKey)
	return e.b
}

// Unmarshal decodes the message.
func (r *CountRequest) Unmarshal(b []byte) error {
	return decode(b, func(f field) error {
		switch f.num {
		case 1:
			r.Bucket = string(f.b)
		case 2:
			r.Term = string(f.b)
		case 3:
			r.Verify = f.u != 0
		case 4:
			r.FromUnixNano = int64(f.u)
		case 5:
			r.ToUnixNano = int64(f.u)
		case 6:
			r.By = append(r.By, string(f.b))
		case 7:
			r.TZ = string(f.b)
		case 8:
			r.Limit = int(int32(f.u))
		case 9:
			r.Dedupe = f.u != 0
		case 10:
			r.IndexKey = clone(f.b)
		}
		return nil
	})
}

// Marshal encodes the message.
func (r *CountResponse) Marshal() []byte {
	e := &encoder{}
	for _, row := range r.Rows {
		e.msg(1, func(x *encoder) {
			x.str(1, row.Day)
			x.str(2, row.Group)
			x.int(3, row.Count)
		})
	}
	e.bool(2, r.Truncated)
	e.str(3, r.Error)
	e.str(4, r.Hint)
	return e.b
}

// Unmarshal decodes the message.
func (r *CountResponse) Unmarshal(b []byte) error {
	return decode(b, func(f field) error {
		switch f.num {
		case 1:
			var row CountRow
			err := decode(f.b, func(g field) error {
				switch g.num {
				case 1:
					row.Day = string(g.b)
				case 2:
					row.Group = string(g.b)
				case 3:
					row.Count = int64(g.u)
				}
				return nil
			})
			r.Rows = append(r.Rows, row)
			return err
		case 2:
			r.Truncated = f.u != 0
		case 3:
			r.Error = string(f.b)
		case 4:
			r.Hint = string(f.b)
		}
		return nil
	})
}

func (c *TextCandidate) unmarshal(b []byte) error {
	return decode(b, func(f field) error {
		switch f.num {
		case 1:
			c.Key = string(f.b)
		case 2:
			c.VersionID = string(f.b)
		case 3:
			c.ETag = string(f.b)
		case 4:
			c.Fields = append(c.Fields, string(f.b))
		case 5:
			c.Boundary = f.u != 0
		case 6:
			c.ModifiedUnixNano = int64(f.u)
		case 7:
			c.Verified = f.u != 0
		case 8:
			c.Rank = int(int32(f.u))
		case 9:
			var sn Snippet
			if err := sn.unmarshal(f.b); err != nil {
				return err
			}
			c.Snippets = append(c.Snippets, sn)
		case 10:
			var d DocumentHit
			if err := d.unmarshal(f.b); err != nil {
				return err
			}
			c.Documents = append(c.Documents, d)
		case 11:
			c.DocumentsMatched = int(int32(f.u))
		}
		return nil
	})
}

// Marshal encodes the message.
func (r *SearchTextResponse) Marshal() []byte {
	e := &encoder{}
	for i := range r.Candidates {
		e.msg(1, r.Candidates[i].marshal)
	}
	e.bool(2, r.Truncated)
	e.str(3, r.Error)
	e.str(4, r.Hint)
	e.str(5, r.Cursor)
	return e.b
}

// Unmarshal decodes the message.
func (r *SearchTextResponse) Unmarshal(b []byte) error {
	return decode(b, func(f field) error {
		switch f.num {
		case 1:
			var c TextCandidate
			if err := c.unmarshal(f.b); err != nil {
				return err
			}
			r.Candidates = append(r.Candidates, c)
		case 2:
			r.Truncated = f.u != 0
		case 3:
			r.Error = string(f.b)
		case 4:
			r.Hint = string(f.b)
		case 5:
			r.Cursor = string(f.b)
		}
		return nil
	})
}

// Marshal encodes the message.
func (r *IndexStatusRequest) Marshal() []byte {
	e := &encoder{}
	e.str(1, r.Bucket)
	e.bytesMap(2, r.IndexKeys)
	return e.b
}

// Unmarshal decodes the message.
func (r *IndexStatusRequest) Unmarshal(b []byte) error {
	return decode(b, func(f field) error {
		switch f.num {
		case 1:
			r.Bucket = string(f.b)
		case 2:
			return bytesMapEntry(f.b, &r.IndexKeys)
		}
		return nil
	})
}

func (s *BucketIndexStatus) marshal(e *encoder) {
	e.str(1, s.Bucket)
	e.int(2, s.Objects)
	e.int(3, s.Skipped)
	for _, c := range s.SkipReasons {
		e.msg(4, func(x *encoder) {
			x.str(1, c.Reason)
			x.int(2, c.Count)
		})
	}
	e.str(5, s.BackfillAfter)
	e.bool(6, s.BackfillDone)
	e.int(7, s.UpdatedUnixNano)
	e.int(8, s.DiskBytes)
	e.int(9, s.Retry)
	e.int(10, int64(s.ExtractorVersion))
	e.str(11, s.MergeNote)
	e.int(12, s.Documents)
}

func (s *BucketIndexStatus) unmarshal(b []byte) error {
	return decode(b, func(f field) error {
		switch f.num {
		case 1:
			s.Bucket = string(f.b)
		case 2:
			s.Objects = int64(f.u)
		case 3:
			s.Skipped = int64(f.u)
		case 4:
			var c SkipCount
			err := decode(f.b, func(g field) error {
				switch g.num {
				case 1:
					c.Reason = string(g.b)
				case 2:
					c.Count = int64(g.u)
				}
				return nil
			})
			s.SkipReasons = append(s.SkipReasons, c)
			return err
		case 5:
			s.BackfillAfter = string(f.b)
		case 6:
			s.BackfillDone = f.u != 0
		case 7:
			s.UpdatedUnixNano = int64(f.u)
		case 8:
			s.DiskBytes = int64(f.u)
		case 9:
			s.Retry = int64(f.u)
		case 10:
			s.ExtractorVersion = int(int32(f.u))
		case 11:
			s.MergeNote = string(f.b)
		case 12:
			s.Documents = int64(f.u)
		}
		return nil
	})
}

// Marshal encodes the message.
func (r *IndexStatusResponse) Marshal() []byte {
	e := &encoder{}
	for i := range r.Buckets {
		e.msg(1, r.Buckets[i].marshal)
	}
	return e.b
}

// Unmarshal decodes the message.
func (r *IndexStatusResponse) Unmarshal(b []byte) error {
	return decode(b, func(f field) error {
		if f.num == 1 {
			var s BucketIndexStatus
			if err := s.unmarshal(f.b); err != nil {
				return err
			}
			r.Buckets = append(r.Buckets, s)
		}
		return nil
	})
}

// Marshal encodes the message.
func (r *DropIndexRequest) Marshal() []byte {
	e := &encoder{}
	e.str(1, r.Bucket)
	return e.b
}

// Unmarshal decodes the message.
func (r *DropIndexRequest) Unmarshal(b []byte) error {
	return decode(b, func(f field) error {
		if f.num == 1 {
			r.Bucket = string(f.b)
		}
		return nil
	})
}

// Marshal encodes the message.
func (r *DropIndexResponse) Marshal() []byte {
	e := &encoder{}
	e.str(1, r.Error)
	return e.b
}

// Unmarshal decodes the message.
func (r *DropIndexResponse) Unmarshal(b []byte) error {
	return decode(b, func(f field) error {
		if f.num == 1 {
			r.Error = string(f.b)
		}
		return nil
	})
}

// callSearch runs one search/v1 method; ok is false for an unknown one.
func callSearch(method string, req []byte) (res []byte, ok bool, err error) {
	switch method {
	case "IndexObjects":
		var in IndexRequest
		if err := in.Unmarshal(req); err != nil {
			return nil, true, err
		}
		out := safely(func() *IndexResponse { return searchHandler.IndexObjects(&in) },
			func(msg string) *IndexResponse { return &IndexResponse{Error: msg} })
		return out.Marshal(), true, nil
	case "SearchText":
		var in SearchTextRequest
		if err := in.Unmarshal(req); err != nil {
			return nil, true, err
		}
		var herr error
		out := safely(func() *SearchTextResponse {
			r, err := searchHandler.SearchText(&in)
			herr = err
			return r
		}, func(string) *SearchTextResponse {
			herr = errSearchPanic
			return nil
		})
		if herr != nil {
			return nil, true, herr
		}
		return out.Marshal(), true, nil
	case "IndexStatus":
		var in IndexStatusRequest
		if err := in.Unmarshal(req); err != nil {
			return nil, true, err
		}
		out := safely(func() *IndexStatusResponse { return searchHandler.IndexStatus(&in) },
			func(string) *IndexStatusResponse { return &IndexStatusResponse{} })
		return out.Marshal(), true, nil
	case "ListSkipped":
		var in ListSkippedRequest
		if err := in.Unmarshal(req); err != nil {
			return nil, true, err
		}
		out := safely(func() *ListSkippedResponse { return searchHandler.ListSkipped(&in) },
			func(string) *ListSkippedResponse { return &ListSkippedResponse{} })
		return out.Marshal(), true, nil
	case "Count":
		counter, ok := searchHandler.(SearchCounter)
		if !ok {
			return nil, false, nil
		}
		var in CountRequest
		if err := in.Unmarshal(req); err != nil {
			return nil, true, err
		}
		var herr error
		out := safely(func() *CountResponse { return counter.Count(&in) }, func(string) *CountResponse {
			herr = errSearchPanic
			return nil
		})
		if herr != nil {
			return nil, true, herr
		}
		return out.Marshal(), true, nil
	case "DropIndex":
		var in DropIndexRequest
		if err := in.Unmarshal(req); err != nil {
			return nil, true, err
		}
		out := safely(func() *DropIndexResponse { return searchHandler.DropIndex(&in) },
			func(msg string) *DropIndexResponse { return &DropIndexResponse{Error: msg} })
		return out.Marshal(), true, nil
	}
	return nil, false, nil
}
