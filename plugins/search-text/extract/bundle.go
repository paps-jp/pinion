// SPDX-License-Identifier: MIT OR Apache-2.0

package extract

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// A bundle is an object that holds many documents: JSON Lines, one JSON
// object per line (pages a crawler collected, for example). Bundles are
// configured per bucket: which keys are bundles, and which JSON members
// are the document's key, group, time, fields and attributes.

// Bundle describes the bundles of a bucket.
type Bundle struct {
	// Match selects bundle objects by key: * matches any run of
	// characters (slashes too), ? one character.
	Match string `json:"match"`
	// Key, Group and Time name the members (a.b for nested objects) that
	// hold the document's key, its group (a site, say) and its time
	// (RFC 3339, or Unix seconds or milliseconds).
	Key   string `json:"key"`
	Group string `json:"group,omitempty"`
	Time  string `json:"time,omitempty"`
	// Fields maps a field (title, heading, description, alt, body) to the
	// members that hold its text (each a string or an array of strings),
	// in order: "body" or ["h1", "ld"].
	Fields map[string]Members `json:"fields"`
	// Attrs are members returned with the document, not indexed.
	Attrs []string `json:"attrs,omitempty"`
}

// Members names the JSON members of a field: one name, or a list of names
// whose texts follow each other.
type Members []string

// UnmarshalJSON reads "name" or ["name", ...].
func (m *Members) UnmarshalJSON(b []byte) error {
	var one string
	if err := json.Unmarshal(b, &one); err == nil {
		*m = Members{one}
		return nil
	}
	var list []string
	if err := json.Unmarshal(b, &list); err != nil {
		return errors.New(`a field names a member ("text") or a list of members (["h1", "ld"])`)
	}
	*m = list
	return nil
}

// MarshalJSON writes one name as a string, several as a list.
func (m Members) MarshalJSON() ([]byte, error) {
	if len(m) == 1 {
		return json.Marshal(m[0])
	}
	return json.Marshal([]string(m))
}

// MaxDocuments bounds the documents read from one bundle.
const MaxDocuments = 1_000_000

// Document is one document of a bundle.
type Document struct {
	Line       int // 1-based
	Key, Group string
	Time       int64 // Unix nanoseconds, 0 when unknown
	Texts      []Text
	Attrs      string // a JSON object of the attributes, "" when none
}

// FieldByName returns the field called name.
func FieldByName(name string) (Field, bool) {
	for i, n := range fieldNames {
		if n == name {
			return Field(i), true
		}
	}
	return 0, false
}

// Validate checks a bundle description.
func (b *Bundle) Validate() error {
	if b.Match == "" {
		return errors.New("a bundle needs match (a key pattern such as crawl/*.jsonl)")
	}
	if b.Key == "" {
		return errors.New("a bundle needs key (the member holding the document's key)")
	}
	if len(b.Fields) == 0 {
		return errors.New("a bundle needs fields (for example {\"body\": \"text\"})")
	}
	for f, ms := range b.Fields {
		if _, ok := FieldByName(f); !ok {
			return fmt.Errorf("unknown field %q (use title, heading, description, alt, body)", f)
		}
		if len(ms) == 0 {
			return fmt.Errorf("field %q names no member", f)
		}
		for _, m := range ms {
			if m == "" {
				return fmt.Errorf("field %q names an empty member", f)
			}
		}
	}
	return nil
}

// MatchBundle returns the bundle description a key matches, or nil.
func MatchBundle(bundles []Bundle, key string) *Bundle {
	for i := range bundles {
		if Glob(bundles[i].Match, key) {
			return &bundles[i]
		}
	}
	return nil
}

// Glob matches s against a pattern where * matches any run of characters
// (including /) and ? one character.
func Glob(pattern, s string) bool {
	px, sx := 0, 0
	nextPx, nextSx := -1, -1
	for px < len(pattern) || sx < len(s) {
		if px < len(pattern) {
			switch c := pattern[px]; c {
			case '*':
				nextPx, nextSx = px, sx+1
				px++
				continue
			case '?':
				if sx < len(s) {
					_, w := utf8.DecodeRuneInString(s[sx:])
					px++
					sx += w
					continue
				}
			default:
				if sx < len(s) && s[sx] == c {
					px++
					sx++
					continue
				}
			}
		}
		if nextSx > 0 && nextSx <= len(s) {
			px, sx = nextPx, nextSx
			continue
		}
		return false
	}
	return true
}

// member returns the value at a dotted path.
func member(doc map[string]any, path string) (any, bool) {
	var cur any = doc
	for _, part := range strings.Split(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		if cur, ok = m[part]; !ok {
			return nil, false
		}
	}
	return cur, true
}

// text turns a member into text: a string, or the strings of an array.
func text(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case []any:
		var b strings.Builder
		for _, e := range x {
			if s := text(e); s != "" {
				b.WriteString(s)
				b.WriteByte('\n')
			}
		}
		return b.String()
	case json.Number:
		return x.String()
	}
	return ""
}

// parseTime reads RFC 3339 (with or without fractions or a zone), a date,
// or Unix seconds or milliseconds.
func parseTime(v any) int64 {
	switch x := v.(type) {
	case json.Number:
		if n, err := x.Int64(); err == nil {
			switch {
			case n <= 0 || n > 1e15:
				return 0
			case n > 1e12: // milliseconds
				return n * 1e6
			case n > 1e11:
				return 0
			}
			return n * 1e9
		}
		f, err := x.Float64()
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f <= 0 {
			return 0
		}
		if f > 1e12 { // milliseconds
			f /= 1000
		}
		if f > 1e11 {
			return 0
		}
		return int64(f * 1e9)
	case string:
		for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05", "2006-01-02 15:04:05", time.DateOnly} {
			if t, err := time.Parse(layout, x); err == nil {
				return t.UnixNano()
			}
		}
		if n, err := strconv.ParseFloat(x, 64); err == nil {
			return parseTime(json.Number(strconv.FormatFloat(n, 'f', -1, 64)))
		}
	}
	return 0
}

// MaxInflated bounds the JSON Lines of a gzip bundle once inflated; a
// larger bundle is skipped (too-large-inflated).
const MaxInflated = 256 << 20

// MaxLine bounds one line of a gzip bundle; a longer line is skipped and
// counted like a line that is not JSON.
const MaxLine = 16 << 20

// The limits in use (smaller in tests).
var maxInflated, maxLine int64 = MaxInflated, MaxLine

// ReadBundle splits a JSON Lines object into documents. Lines that are not
// JSON objects, or have no key, are skipped and counted. A body that starts
// as gzip does (1f 8b) is inflated as it is read: one gzip member or many
// (a member a line, say); a damaged one is an error.
func ReadBundle(b *Bundle, body []byte) ([]Document, int, error) {
	if len(body) >= 2 && body[0] == 0x1f && body[1] == 0x8b {
		return readGzipBundle(b, body)
	}
	if !utf8.Valid(body) {
		body = bytes.ToValidUTF8(body, []byte(" "))
	}
	r := bundleReader{b: b}
	for len(body) > 0 {
		var raw []byte
		if i := bytes.IndexByte(body, '\n'); i >= 0 {
			raw, body = body[:i], body[i+1:]
		} else {
			raw, body = body, nil
		}
		if err := r.add(raw); err != nil {
			return nil, 0, err
		}
	}
	return r.done()
}

// readGzipBundle reads a gzip bundle a line at a time, never holding it
// whole once inflated.
func readGzipBundle(b *Bundle, body []byte) ([]Document, int, error) {
	zr, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		return nil, 0, fmt.Errorf("gzip bundle: %w", err)
	}
	lr := &io.LimitedReader{R: zr, N: maxInflated + 1}
	br := bufio.NewReaderSize(lr, 64<<10)
	r := bundleReader{b: b}
	var long []byte // a line longer than the buffer, so far
	tooLong := false
	for {
		chunk, err := br.ReadSlice('\n')
		if err == bufio.ErrBufferFull {
			if !tooLong && int64(len(long)+len(chunk)) <= maxLine {
				long = append(long, chunk...)
			} else {
				tooLong, long = true, long[:0]
			}
			continue
		}
		if err != nil && err != io.EOF {
			return nil, 0, fmt.Errorf("gzip bundle: %w", err)
		}
		if err == io.EOF && lr.N <= 0 {
			return nil, 0, errTooBig
		}
		if len(chunk) > 0 || len(long) > 0 || tooLong {
			line := bytes.TrimSuffix(chunk, []byte("\n"))
			switch {
			case tooLong || int64(len(long)+len(line)) > maxLine:
				r.line++
				r.bad++
			case len(long) > 0:
				long = append(long, line...)
				line = long
				fallthrough
			default:
				if !utf8.Valid(line) {
					line = bytes.ToValidUTF8(line, []byte(" "))
				}
				if err := r.add(line); err != nil {
					return nil, 0, err
				}
			}
			long, tooLong = long[:0], false
		}
		if err == io.EOF {
			return r.done()
		}
	}
}

// bundleReader makes the documents of a bundle a line at a time.
type bundleReader struct {
	b     *Bundle
	names []string // the fields, sorted
	docs  []Document
	bad   int
	line  int
}

func (r *bundleReader) add(raw []byte) error {
	b := r.b
	r.line++
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return nil
	}
	if len(r.docs) >= MaxDocuments {
		return &SkipError{"too-many-documents"}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil || obj == nil {
		r.bad++
		return nil
	}
	kv, ok := member(obj, b.Key)
	key := text(kv)
	if !ok || key == "" {
		r.bad++
		return nil
	}
	d := Document{Line: r.line, Key: key}
	if b.Group != "" {
		if v, ok := member(obj, b.Group); ok {
			d.Group = text(v)
		}
	}
	if b.Time != "" {
		if v, ok := member(obj, b.Time); ok {
			d.Time = parseTime(v)
		}
	}
	if r.names == nil {
		r.names = make([]string, 0, len(b.Fields))
		for f := range b.Fields {
			r.names = append(r.names, f)
		}
		sortStrings(r.names)
	}
	for _, f := range r.names {
		field, _ := FieldByName(f)
		var parts []string
		for _, m := range b.Fields[f] {
			if v, ok := member(obj, m); ok {
				if s := text(v); strings.TrimSpace(s) != "" {
					parts = append(parts, s)
				}
			}
		}
		if len(parts) > 0 {
			d.Texts = append(d.Texts, Text{field, strings.Join(parts, "\n")})
		}
	}
	if len(b.Attrs) > 0 {
		attrs := map[string]any{}
		for _, a := range b.Attrs {
			if v, ok := member(obj, a); ok {
				attrs[a] = v
			}
		}
		if len(attrs) > 0 {
			if raw, err := json.Marshal(attrs); err == nil {
				d.Attrs = string(raw)
			}
		}
	}
	r.docs = append(r.docs, d)
	return nil
}

func (r *bundleReader) done() ([]Document, int, error) {
	if len(r.docs) == 0 {
		return nil, r.bad, &SkipError{ReasonEmpty}
	}
	return r.docs, r.bad, nil
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}
