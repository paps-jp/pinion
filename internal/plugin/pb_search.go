// SPDX-License-Identifier: MIT OR Apache-2.0

package plugin

import "github.com/paps-jp/pinion/internal/proto"

// Messages of search/v1 (proto/pinion/plugin/v1/plugin.proto).

// IndexItem is one object (or its removal) sent to a search/v1 plugin.
type IndexItem struct {
	Bucket, Key, VersionID, ETag, ContentType string
	Size, ModifiedUnixNano                    int64
	Body                                      []byte
	Removed                                   bool
	Skipped                                   string
}

// IndexRequest is IndexObjects' input.
type IndexRequest struct {
	Items          []IndexItem
	Config         map[string]string
	BackfillBucket string
	BackfillAfter  string
	BackfillDone   bool
}

// IndexResponse is IndexObjects' output.
type IndexResponse struct{ Error string }

// SearchTextRequest is SearchText's input.
type SearchTextRequest struct {
	Bucket, Term string
	Limit        int
	After        string
	Keys         []string
	Config       map[string]string
	// Verify drops candidates whose stored text does not hold the term;
	// Snippets returns the text around it; Sort is "" (key order) or
	// "relevance", which pages with Offset instead of After.
	Verify, Snippets bool
	Sort             string
	Offset           int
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
	// Rank is the weight of the field (body 0 ... title 4).
	Rank     int
	Snippets []Snippet
}

// SearchTextResponse is SearchText's output.
type SearchTextResponse struct {
	Candidates  []TextCandidate
	Truncated   bool
	Error, Hint string
}

// IndexStatusRequest is IndexStatus' input.
type IndexStatusRequest struct{ Bucket string }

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
	// Retry counts skipped objects the plugin's current extractors may
	// handle (Pinion sends them again); MergeNote explains a waiting merge.
	Retry            int64
	ExtractorVersion int
	MergeNote        string
}

// ListSkippedRequest is ListSkipped's input.
type ListSkippedRequest struct {
	Bucket, Reason string
	RetryOnly      bool
	After          string
	Limit          int
}

// SkippedObject is an object that is not indexed.
type SkippedObject struct{ Key, Reason string }

// ListSkippedResponse is ListSkipped's output.
type ListSkippedResponse struct {
	Objects   []SkippedObject
	Truncated bool
}

// Marshal encodes the message.
func (r *ListSkippedRequest) Marshal() []byte {
	e := proto.NewEncoder(32)
	e.String(1, r.Bucket)
	e.String(2, r.Reason)
	e.Bool(3, r.RetryOnly)
	e.String(4, r.After)
	e.Int64(5, int64(r.Limit))
	return e.Bytes()
}

// Unmarshal decodes the message.
func (r *ListSkippedRequest) Unmarshal(b []byte) error {
	return proto.Decode(b, func(f proto.Field) error {
		switch f.Num {
		case 1:
			r.Bucket = f.String()
		case 2:
			r.Reason = f.String()
		case 3:
			r.RetryOnly = f.Bool()
		case 4:
			r.After = f.String()
		case 5:
			r.Limit = int(int32(f.U))
		}
		return nil
	})
}

// Marshal encodes the message.
func (r *ListSkippedResponse) Marshal() []byte {
	e := proto.NewEncoder(32 * (len(r.Objects) + 1))
	for _, o := range r.Objects {
		e.Message(1, func(x *proto.Encoder) {
			x.String(1, o.Key)
			x.String(2, o.Reason)
		})
	}
	e.Bool(2, r.Truncated)
	return e.Bytes()
}

// Unmarshal decodes the message.
func (r *ListSkippedResponse) Unmarshal(b []byte) error {
	return proto.Decode(b, func(f proto.Field) error {
		switch f.Num {
		case 1:
			var o SkippedObject
			err := proto.Decode(f.B, func(g proto.Field) error {
				switch g.Num {
				case 1:
					o.Key = g.String()
				case 2:
					o.Reason = g.String()
				}
				return nil
			})
			r.Objects = append(r.Objects, o)
			return err
		case 2:
			r.Truncated = f.Bool()
		}
		return nil
	})
}

// IndexStatusResponse is IndexStatus' output.
type IndexStatusResponse struct{ Buckets []BucketIndexStatus }

// DropIndexRequest is DropIndex' input.
type DropIndexRequest struct{ Bucket string }

// DropIndexResponse is DropIndex' output.
type DropIndexResponse struct{ Error string }

func (it *IndexItem) marshal(e *proto.Encoder) {
	e.String(1, it.Bucket)
	e.String(2, it.Key)
	e.String(3, it.VersionID)
	e.String(4, it.ETag)
	e.String(5, it.ContentType)
	e.Int64(6, it.Size)
	e.Int64(7, it.ModifiedUnixNano)
	e.BytesField(8, it.Body)
	e.Bool(9, it.Removed)
	e.String(10, it.Skipped)
}

func (it *IndexItem) unmarshal(b []byte) error {
	return proto.Decode(b, func(f proto.Field) error {
		switch f.Num {
		case 1:
			it.Bucket = f.String()
		case 2:
			it.Key = f.String()
		case 3:
			it.VersionID = f.String()
		case 4:
			it.ETag = f.String()
		case 5:
			it.ContentType = f.String()
		case 6:
			it.Size = f.Int64()
		case 7:
			it.ModifiedUnixNano = f.Int64()
		case 8:
			it.Body = cloneBytes(f.B)
		case 9:
			it.Removed = f.Bool()
		case 10:
			it.Skipped = f.String()
		}
		return nil
	})
}

// Marshal encodes the message.
func (r *IndexRequest) Marshal() []byte {
	n := 64
	for i := range r.Items {
		n += len(r.Items[i].Body) + len(r.Items[i].Key) + 64
	}
	e := proto.NewEncoder(n)
	for i := range r.Items {
		e.Message(1, r.Items[i].marshal)
	}
	putMap(e, 2, r.Config)
	e.String(3, r.BackfillBucket)
	e.String(4, r.BackfillAfter)
	e.Bool(5, r.BackfillDone)
	return e.Bytes()
}

// Unmarshal decodes the message.
func (r *IndexRequest) Unmarshal(b []byte) error {
	return proto.Decode(b, func(f proto.Field) error {
		switch f.Num {
		case 1:
			var it IndexItem
			if err := it.unmarshal(f.B); err != nil {
				return err
			}
			r.Items = append(r.Items, it)
		case 2:
			return getMapEntry(f.B, &r.Config)
		case 3:
			r.BackfillBucket = f.String()
		case 4:
			r.BackfillAfter = f.String()
		case 5:
			r.BackfillDone = f.Bool()
		}
		return nil
	})
}

// Marshal encodes the message.
func (r *IndexResponse) Marshal() []byte {
	e := proto.NewEncoder(16)
	e.String(1, r.Error)
	return e.Bytes()
}

// Unmarshal decodes the message.
func (r *IndexResponse) Unmarshal(b []byte) error {
	return proto.Decode(b, func(f proto.Field) error {
		if f.Num == 1 {
			r.Error = f.String()
		}
		return nil
	})
}

// Marshal encodes the message.
func (r *SearchTextRequest) Marshal() []byte {
	e := proto.NewEncoder(64)
	e.String(1, r.Bucket)
	e.String(2, r.Term)
	e.Int64(3, int64(r.Limit))
	e.String(4, r.After)
	for _, k := range r.Keys {
		e.BytesAlways(5, []byte(k))
	}
	putMap(e, 6, r.Config)
	e.Bool(7, r.Verify)
	e.Bool(8, r.Snippets)
	e.String(9, r.Sort)
	e.Int64(10, int64(r.Offset))
	return e.Bytes()
}

// Unmarshal decodes the message.
func (r *SearchTextRequest) Unmarshal(b []byte) error {
	return proto.Decode(b, func(f proto.Field) error {
		switch f.Num {
		case 1:
			r.Bucket = f.String()
		case 2:
			r.Term = f.String()
		case 3:
			r.Limit = int(int32(f.U))
		case 4:
			r.After = f.String()
		case 5:
			r.Keys = append(r.Keys, f.String())
		case 6:
			return getMapEntry(f.B, &r.Config)
		case 7:
			r.Verify = f.Bool()
		case 8:
			r.Snippets = f.Bool()
		case 9:
			r.Sort = f.String()
		case 10:
			r.Offset = int(int32(f.U))
		}
		return nil
	})
}

func (sn *Snippet) marshal(e *proto.Encoder) {
	e.String(1, sn.Field)
	for _, p := range sn.Parts {
		e.Message(2, func(x *proto.Encoder) {
			x.String(1, p.Text)
			x.Bool(2, p.Hit)
		})
	}
}

func (sn *Snippet) unmarshal(b []byte) error {
	return proto.Decode(b, func(f proto.Field) error {
		switch f.Num {
		case 1:
			sn.Field = f.String()
		case 2:
			var p SnippetPart
			err := proto.Decode(f.B, func(g proto.Field) error {
				switch g.Num {
				case 1:
					p.Text = g.String()
				case 2:
					p.Hit = g.Bool()
				}
				return nil
			})
			sn.Parts = append(sn.Parts, p)
			return err
		}
		return nil
	})
}

func (c *TextCandidate) marshal(e *proto.Encoder) {
	e.String(1, c.Key)
	e.String(2, c.VersionID)
	e.String(3, c.ETag)
	for _, f := range c.Fields {
		e.BytesAlways(4, []byte(f))
	}
	e.Bool(5, c.Boundary)
	e.Int64(6, c.ModifiedUnixNano)
	e.Bool(7, c.Verified)
	e.Int64(8, int64(c.Rank))
	for i := range c.Snippets {
		e.Message(9, c.Snippets[i].marshal)
	}
}

func (c *TextCandidate) unmarshal(b []byte) error {
	return proto.Decode(b, func(f proto.Field) error {
		switch f.Num {
		case 1:
			c.Key = f.String()
		case 2:
			c.VersionID = f.String()
		case 3:
			c.ETag = f.String()
		case 4:
			c.Fields = append(c.Fields, f.String())
		case 5:
			c.Boundary = f.Bool()
		case 6:
			c.ModifiedUnixNano = f.Int64()
		case 7:
			c.Verified = f.Bool()
		case 8:
			c.Rank = int(int32(f.U))
		case 9:
			var sn Snippet
			if err := sn.unmarshal(f.B); err != nil {
				return err
			}
			c.Snippets = append(c.Snippets, sn)
		}
		return nil
	})
}

// Marshal encodes the message.
func (r *SearchTextResponse) Marshal() []byte {
	e := proto.NewEncoder(64 * (len(r.Candidates) + 1))
	for i := range r.Candidates {
		e.Message(1, r.Candidates[i].marshal)
	}
	e.Bool(2, r.Truncated)
	e.String(3, r.Error)
	e.String(4, r.Hint)
	return e.Bytes()
}

// Unmarshal decodes the message.
func (r *SearchTextResponse) Unmarshal(b []byte) error {
	return proto.Decode(b, func(f proto.Field) error {
		switch f.Num {
		case 1:
			var c TextCandidate
			if err := c.unmarshal(f.B); err != nil {
				return err
			}
			r.Candidates = append(r.Candidates, c)
		case 2:
			r.Truncated = f.Bool()
		case 3:
			r.Error = f.String()
		case 4:
			r.Hint = f.String()
		}
		return nil
	})
}

// Marshal encodes the message.
func (r *IndexStatusRequest) Marshal() []byte {
	e := proto.NewEncoder(16)
	e.String(1, r.Bucket)
	return e.Bytes()
}

// Unmarshal decodes the message.
func (r *IndexStatusRequest) Unmarshal(b []byte) error {
	return proto.Decode(b, func(f proto.Field) error {
		if f.Num == 1 {
			r.Bucket = f.String()
		}
		return nil
	})
}

func (s *BucketIndexStatus) marshal(e *proto.Encoder) {
	e.String(1, s.Bucket)
	e.Int64(2, s.Objects)
	e.Int64(3, s.Skipped)
	for _, c := range s.SkipReasons {
		e.Message(4, func(x *proto.Encoder) {
			x.String(1, c.Reason)
			x.Int64(2, c.Count)
		})
	}
	e.String(5, s.BackfillAfter)
	e.Bool(6, s.BackfillDone)
	e.Int64(7, s.UpdatedUnixNano)
	e.Int64(8, s.DiskBytes)
	e.Int64(9, s.Retry)
	e.Int64(10, int64(s.ExtractorVersion))
	e.String(11, s.MergeNote)
}

func (s *BucketIndexStatus) unmarshal(b []byte) error {
	return proto.Decode(b, func(f proto.Field) error {
		switch f.Num {
		case 1:
			s.Bucket = f.String()
		case 2:
			s.Objects = f.Int64()
		case 3:
			s.Skipped = f.Int64()
		case 4:
			var c SkipCount
			err := proto.Decode(f.B, func(g proto.Field) error {
				switch g.Num {
				case 1:
					c.Reason = g.String()
				case 2:
					c.Count = g.Int64()
				}
				return nil
			})
			s.SkipReasons = append(s.SkipReasons, c)
			return err
		case 5:
			s.BackfillAfter = f.String()
		case 6:
			s.BackfillDone = f.Bool()
		case 7:
			s.UpdatedUnixNano = f.Int64()
		case 8:
			s.DiskBytes = f.Int64()
		case 9:
			s.Retry = f.Int64()
		case 10:
			s.ExtractorVersion = int(int32(f.U))
		case 11:
			s.MergeNote = f.String()
		}
		return nil
	})
}

// Marshal encodes the message.
func (r *IndexStatusResponse) Marshal() []byte {
	e := proto.NewEncoder(64 * (len(r.Buckets) + 1))
	for i := range r.Buckets {
		e.Message(1, r.Buckets[i].marshal)
	}
	return e.Bytes()
}

// Unmarshal decodes the message.
func (r *IndexStatusResponse) Unmarshal(b []byte) error {
	return proto.Decode(b, func(f proto.Field) error {
		if f.Num == 1 {
			var s BucketIndexStatus
			if err := s.unmarshal(f.B); err != nil {
				return err
			}
			r.Buckets = append(r.Buckets, s)
		}
		return nil
	})
}

// Marshal encodes the message.
func (r *DropIndexRequest) Marshal() []byte {
	e := proto.NewEncoder(16)
	e.String(1, r.Bucket)
	return e.Bytes()
}

// Unmarshal decodes the message.
func (r *DropIndexRequest) Unmarshal(b []byte) error {
	return proto.Decode(b, func(f proto.Field) error {
		if f.Num == 1 {
			r.Bucket = f.String()
		}
		return nil
	})
}

// Marshal encodes the message.
func (r *DropIndexResponse) Marshal() []byte {
	e := proto.NewEncoder(16)
	e.String(1, r.Error)
	return e.Bytes()
}

// Unmarshal decodes the message.
func (r *DropIndexResponse) Unmarshal(b []byte) error {
	return proto.Decode(b, func(f proto.Field) error {
		if f.Num == 1 {
			r.Error = f.String()
		}
		return nil
	})
}
