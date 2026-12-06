// SPDX-License-Identifier: MIT OR Apache-2.0

// Package search implements Pinion's metadata search: a small query
// language over the in-memory listing index (key, size, modification time,
// content type, ETag, user metadata and tags).
//
//	tag.project=x AND size>1GB AND modified<7d AND meta.owner~"a*" AND key^logs/
//
// Terms are FIELD OP VALUE; terms next to each other are joined with AND;
// OR, NOT (or a leading -) and parentheses combine them. A bare word
// matches keys that contain it.
//
// text:WORD (or text:"two words") matches objects whose contents hold the
// words. It needs a text search plugin (search/v1) and a bucket where text
// search is enabled; the runner asks the plugin for every text term and
// combines the answers with the other conditions.
package search

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/paps-jp/pinion/internal/storage"
)

// Query is a compiled search.
type Query struct {
	root node
	src  string
}

// String returns the source text.
func (q *Query) String() string { return q.src }

// Match reports whether an object matches at time now. Text terms do not
// match (Match is for queries without text terms; see HasText).
func (q *Query) Match(oi storage.ObjectInfo, now time.Time) bool {
	return q.root == nil || q.root.match(oi, &env{now: now})
}

// TextTerm returns the term of a query that is one text: term and nothing
// else (ok is false otherwise).
func (q *Query) TextTerm() (term string, ok bool) {
	if c, isCond := q.root.(*cond); isCond && c.field == fText {
		return c.val, true
	}
	return "", false
}

// HasText reports whether the query has text: terms.
func (q *Query) HasText() bool { return len(q.texts()) > 0 }

// texts returns the text conditions in source order.
func (q *Query) texts() []*cond {
	var out []*cond
	var walk func(n node)
	walk = func(n node) {
		switch x := n.(type) {
		case *cond:
			if x.field == fText {
				out = append(out, x)
			}
		case andNode:
			for _, m := range x {
				walk(m)
			}
		case orNode:
			for _, m := range x {
				walk(m)
			}
		case notNode:
			walk(x.n)
		}
	}
	walk(q.root)
	return out
}

// driver returns a text condition every match satisfies (the query is it,
// or an AND that has it directly), so a search can walk its candidates
// instead of the whole bucket; nil if there is none.
func (q *Query) driver() *cond {
	switch x := q.root.(type) {
	case *cond:
		if x.field == fText {
			return x
		}
	case andNode:
		for _, m := range x {
			if c, ok := m.(*cond); ok && c.field == fText {
				return c
			}
		}
	}
	return nil
}

// env is what conditions are evaluated against besides the object.
type env struct {
	now time.Time
	// text reports whether the object's contents hold a text term.
	text func(c *cond) bool
}

// Prefix returns a key prefix every match has ("" if none), so a search
// only scans that part of the index.
func (q *Query) Prefix() string { return prefixOf(q.root) }

// Buckets returns the bucket names a query is restricted to by top-level
// bucket=NAME terms (nil: any bucket).
func (q *Query) Buckets() []string { return bucketsOf(q.root) }

// Error is a syntax error with its position.
type Error struct {
	Pos int
	Msg string
}

func (e *Error) Error() string {
	return fmt.Sprintf("search query: %s (at character %d)", e.Msg, e.Pos+1)
}

type node interface {
	match(oi storage.ObjectInfo, e *env) bool
}

type andNode []node
type orNode []node
type notNode struct{ n node }

func (a andNode) match(oi storage.ObjectInfo, e *env) bool {
	for _, n := range a {
		if !n.match(oi, e) {
			return false
		}
	}
	return true
}

func (o orNode) match(oi storage.ObjectInfo, e *env) bool {
	for _, n := range o {
		if n.match(oi, e) {
			return true
		}
	}
	return false
}

func (n notNode) match(oi storage.ObjectInfo, e *env) bool { return !n.n.match(oi, e) }

// ---------------------------------------------------------------- parser

// Parse compiles a query. An empty query matches everything.
func Parse(src string) (*Query, error) {
	p := &parser{s: src}
	q := &Query{src: src}
	p.space()
	if p.eof() {
		return q, nil
	}
	n, err := p.or()
	if err != nil {
		return nil, err
	}
	p.space()
	if !p.eof() {
		return nil, p.errorf("unexpected %q", p.s[p.i:min(len(p.s), p.i+12)])
	}
	q.root = n
	return q, nil
}

type parser struct {
	s string
	i int
}

func (p *parser) eof() bool { return p.i >= len(p.s) }

func (p *parser) errorf(format string, args ...any) error {
	return &Error{Pos: p.i, Msg: fmt.Sprintf(format, args...)}
}

// spaceAt reports whether s has a space (any Unicode space, such as the
// ideographic space U+3000) at byte i, and its length. Bytes are decoded as
// UTF-8: a byte of a multi-byte character is never a space by itself (0xA0
// in 報 is not U+00A0).
func spaceAt(s string, i int) (bool, int) {
	r, n := utf8.DecodeRuneInString(s[i:])
	return unicode.IsSpace(r), n
}

func (p *parser) space() {
	for p.i < len(p.s) {
		sp, n := spaceAt(p.s, p.i)
		if !sp {
			return
		}
		p.i += n
	}
}

// keyword consumes AND, OR or NOT (any case) followed by a separator.
func (p *parser) keyword(kw string) bool {
	p.space()
	n := len(kw)
	if p.i+n > len(p.s) || !strings.EqualFold(p.s[p.i:p.i+n], kw) {
		return false
	}
	if p.i+n < len(p.s) {
		c := p.s[p.i+n]
		if sp, _ := spaceAt(p.s, p.i+n); !sp && c != '(' && c != '"' {
			return false
		}
	}
	p.i += n
	return true
}

func (p *parser) or() (node, error) {
	n, err := p.and()
	if err != nil {
		return nil, err
	}
	ns := orNode{n}
	for p.keyword("OR") {
		m, err := p.and()
		if err != nil {
			return nil, err
		}
		ns = append(ns, m)
	}
	if len(ns) == 1 {
		return n, nil
	}
	return ns, nil
}

func (p *parser) and() (node, error) {
	n, err := p.unary()
	if err != nil {
		return nil, err
	}
	ns := andNode{n}
	for {
		save := p.i
		if p.keyword("AND") {
			m, err := p.unary()
			if err != nil {
				return nil, err
			}
			ns = append(ns, m)
			continue
		}
		p.space()
		if p.eof() || p.s[p.i] == ')' || p.keyword("OR") {
			p.i = save
			break
		}
		m, err := p.unary()
		if err != nil {
			return nil, err
		}
		ns = append(ns, m)
	}
	if len(ns) == 1 {
		return n, nil
	}
	return ns, nil
}

func (p *parser) unary() (node, error) {
	p.space()
	if p.eof() {
		return nil, p.errorf("a term is missing")
	}
	if p.keyword("NOT") {
		n, err := p.unary()
		return notNode{n}, err
	}
	switch p.s[p.i] {
	case '-':
		p.i++
		n, err := p.unary()
		return notNode{n}, err
	case '(':
		p.i++
		n, err := p.or()
		if err != nil {
			return nil, err
		}
		p.space()
		if p.eof() || p.s[p.i] != ')' {
			return nil, p.errorf("a closing parenthesis is missing")
		}
		p.i++
		return n, nil
	case ')':
		return nil, p.errorf("unexpected closing parenthesis")
	}
	return p.term()
}

const opChars = "=!<>~^:"

// wordAt reports whether s has a character of a word (a field name or a
// bare word) at byte i, and its length.
func wordAt(s string, i int) (bool, int) {
	r, n := utf8.DecodeRuneInString(s[i:])
	return !unicode.IsSpace(r) && r != '(' && r != ')' && r != '"' && !strings.ContainsRune(opChars, r), n
}

func (p *parser) quoted() (string, error) {
	start := p.i
	p.i++ // opening quote
	var b strings.Builder
	for p.i < len(p.s) {
		c := p.s[p.i]
		switch c {
		case '\\':
			if p.i+1 < len(p.s) {
				b.WriteByte(p.s[p.i+1])
				p.i += 2
				continue
			}
		case '"':
			p.i++
			return b.String(), nil
		}
		b.WriteByte(c)
		p.i++
	}
	p.i = start
	return "", p.errorf("a closing quote is missing")
}

func (p *parser) term() (node, error) {
	start := p.i
	var word string
	if p.s[p.i] == '"' {
		w, err := p.quoted()
		if err != nil {
			return nil, err
		}
		return &cond{field: fKey, op: ":", val: w}, nil
	}
	for p.i < len(p.s) {
		w, n := wordAt(p.s, p.i)
		if !w {
			break
		}
		p.i += n
	}
	word = p.s[start:p.i]
	// Optional spaces before an operator ("size > 1GB").
	save := p.i
	p.space()
	opStart := p.i
	for p.i < len(p.s) && strings.ContainsRune(opChars, rune(p.s[p.i])) && p.i-opStart < 2 {
		p.i++
	}
	op := p.s[opStart:p.i]
	if op == "" {
		p.i = save
		if word == "" {
			r, _ := utf8.DecodeRuneInString(p.s[start:])
			return nil, p.errorf("unexpected %q", string(r))
		}
		return &cond{field: fKey, op: ":", val: word}, nil
	}
	if word == "" {
		return nil, &Error{Pos: start, Msg: "a field name is missing before " + strconv.Quote(op)}
	}
	switch op {
	case "=", "!=", ">", ">=", "<", "<=", "~", "^", ":", "==":
	default:
		return nil, &Error{Pos: opStart, Msg: fmt.Sprintf("unknown operator %q; use = != > >= < <= ~ (glob) ^ (prefix) : (contains)", op)}
	}
	if op == "==" {
		op = "="
	}
	p.space()
	var val string
	if !p.eof() && p.s[p.i] == '"' {
		v, err := p.quoted()
		if err != nil {
			return nil, err
		}
		val = v
	} else {
		vs := p.i
		for p.i < len(p.s) && p.s[p.i] != ')' {
			sp, n := spaceAt(p.s, p.i)
			if sp {
				break
			}
			p.i += n
		}
		val = p.s[vs:p.i]
		if val == "" {
			return nil, p.errorf("a value is missing after %s%s", word, op)
		}
	}
	return newCond(word, op, val, start)
}

// ---------------------------------------------------------------- conditions

type field int

const (
	fKey field = iota
	fSize
	fModified
	fType
	fETag
	fTag
	fMeta
	fBucket
	fText
)

type cond struct {
	field field
	name  string // tag or metadata name
	op    string
	val   string
	num   float64       // size, or numeric tag/metadata values
	isNum bool          // num is set
	age   time.Duration // modified with a duration
	at    time.Time     // modified with a date
	day   bool          // at is a date without a time
}

func newCond(fieldName, op, val string, pos int) (node, error) {
	c := &cond{op: op, val: val}
	lf := strings.ToLower(fieldName)
	switch {
	case lf == "key" || lf == "name" || lf == "path":
		c.field = fKey
	case lf == "size":
		c.field = fSize
		n, err := ParseSize(val)
		if err != nil {
			return nil, &Error{Pos: pos, Msg: err.Error()}
		}
		c.num, c.isNum = n, true
	case lf == "modified" || lf == "mtime" || lf == "lastmodified" || lf == "age":
		c.field = fModified
		if d, err := parseAge(val); err == nil {
			c.age = d
		} else if t, day, err := parseTime(val); err == nil {
			c.at, c.day = t, day
		} else {
			return nil, &Error{Pos: pos, Msg: fmt.Sprintf("%q is neither an age (7d, 12h, 30m, 2w) nor a date (2026-01-31 or RFC 3339)", val)}
		}
	case lf == "type" || lf == "contenttype" || lf == "content-type":
		c.field = fType
	case lf == "etag":
		c.field = fETag
		c.val = strings.Trim(val, `"`)
	case lf == "bucket":
		c.field = fBucket
	case lf == "text":
		c.field = fText
		if op != ":" {
			return nil, &Error{Pos: pos, Msg: "text supports : only (text:WORD or text:\"two words\")"}
		}
		if textLength(val) < 2 {
			return nil, &Error{Pos: pos, Msg: "a text: term needs at least 2 letters or digits"}
		}
	case strings.HasPrefix(lf, "tag."):
		c.field, c.name = fTag, fieldName[4:]
	case strings.HasPrefix(lf, "meta."):
		c.field, c.name = fMeta, strings.ToLower(fieldName[5:])
	default:
		return nil, &Error{Pos: pos, Msg: fmt.Sprintf("unknown field %q; use key, size, modified, type, etag, bucket, text, tag.NAME or meta.NAME", fieldName)}
	}
	if (c.field == fTag || c.field == fMeta) && c.name == "" {
		return nil, &Error{Pos: pos, Msg: "a tag or metadata name is missing (tag.NAME, meta.NAME)"}
	}
	if (c.field == fSize || c.field == fModified) && (op == "~" || op == "^" || op == ":") {
		return nil, &Error{Pos: pos, Msg: fieldName + " supports = != > >= < <= only"}
	}
	if c.field == fTag || c.field == fMeta {
		if n, err := strconv.ParseFloat(val, 64); err == nil {
			c.num, c.isNum = n, true
		}
	}
	return c, nil
}

func (c *cond) match(oi storage.ObjectInfo, e *env) bool {
	now := e.now
	switch c.field {
	case fText:
		return e.text != nil && e.text(c)
	case fKey:
		return cmpString(oi.Key, c.op, c.val, false)
	case fBucket:
		return cmpString(oi.Bucket, c.op, c.val, false)
	case fETag:
		return cmpString(oi.ETag, c.op, c.val, true)
	case fType:
		ct := oi.ContentType
		if i := strings.IndexByte(ct, ';'); i >= 0 {
			ct = strings.TrimSpace(ct[:i])
		}
		return cmpString(ct, c.op, c.val, true)
	case fSize:
		return cmpNum(float64(oi.Size), c.op, c.num)
	case fModified:
		if !c.at.IsZero() {
			if c.day {
				d0 := c.at
				d1 := d0.AddDate(0, 0, 1)
				t := oi.ModTime
				switch c.op {
				case "=":
					return !t.Before(d0) && t.Before(d1)
				case "!=":
					return t.Before(d0) || !t.Before(d1)
				case ">":
					return !t.Before(d1)
				case ">=":
					return !t.Before(d0)
				case "<":
					return t.Before(d0)
				case "<=":
					return t.Before(d1)
				}
			}
			return cmpNum(float64(oi.ModTime.UnixNano()), c.op, float64(c.at.UnixNano()))
		}
		// An age: modified<7d is "less than 7 days old".
		return cmpNum(float64(now.Sub(oi.ModTime)), c.op, float64(c.age))
	case fTag, fMeta:
		m := oi.Tags
		if c.field == fMeta {
			m = oi.UserMeta
		}
		v, ok := lookup(m, c.name, c.field == fMeta)
		if !ok {
			return c.op == "!="
		}
		if c.isNum && (c.op == ">" || c.op == ">=" || c.op == "<" || c.op == "<=" || c.op == "=" || c.op == "!=") {
			if n, err := strconv.ParseFloat(v, 64); err == nil {
				return cmpNum(n, c.op, c.num)
			}
		}
		return cmpString(v, c.op, c.val, false)
	}
	return false
}

func lookup(m map[string]string, name string, fold bool) (string, bool) {
	if v, ok := m[name]; ok {
		return v, true
	}
	if fold {
		for k, v := range m {
			if strings.EqualFold(k, name) {
				return v, true
			}
		}
	}
	return "", false
}

func cmpString(s, op, val string, fold bool) bool {
	if fold {
		s, val = strings.ToLower(s), strings.ToLower(val)
	}
	switch op {
	case "=":
		return s == val
	case "!=":
		return s != val
	case ">":
		return s > val
	case ">=":
		return s >= val
	case "<":
		return s < val
	case "<=":
		return s <= val
	case "^":
		return strings.HasPrefix(s, val)
	case ":":
		return strings.Contains(s, val)
	case "~":
		return Glob(val, s)
	}
	return false
}

func cmpNum(a float64, op string, b float64) bool {
	switch op {
	case "=":
		return a == b
	case "!=":
		return a != b
	case ">":
		return a > b
	case ">=":
		return a >= b
	case "<":
		return a < b
	case "<=":
		return a <= b
	}
	return false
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
					px++
					sx++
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

var sizeUnits = map[string]float64{
	"": 1, "b": 1,
	"k": 1e3, "kb": 1e3, "m": 1e6, "mb": 1e6, "g": 1e9, "gb": 1e9, "t": 1e12, "tb": 1e12, "p": 1e15, "pb": 1e15,
	"kib": 1 << 10, "mib": 1 << 20, "gib": 1 << 30, "tib": 1 << 40, "pib": 1 << 50,
}

// ParseSize parses 1500, 10KB, 1.5GiB (KB, MB, GB are powers of 1000;
// KiB, MiB, GiB powers of 1024).
func ParseSize(s string) (float64, error) {
	i := 0
	for i < len(s) && (s[i] >= '0' && s[i] <= '9' || s[i] == '.') {
		i++
	}
	n, err := strconv.ParseFloat(s[:i], 64)
	u, ok := sizeUnits[strings.ToLower(strings.TrimSpace(s[i:]))]
	if err != nil || !ok || math.IsInf(n, 0) {
		return 0, fmt.Errorf("%q is not a size (for example 512, 10KB, 1.5GiB)", s)
	}
	return n * u, nil
}

// FormatSize formats n bytes with binary units (512B, 1.5GiB).
func FormatSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%dB", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f%ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

func parseAge(s string) (time.Duration, error) {
	if len(s) < 2 {
		return 0, fmt.Errorf("bad age")
	}
	unit := map[byte]time.Duration{'s': time.Second, 'm': time.Minute, 'h': time.Hour, 'd': 24 * time.Hour, 'w': 7 * 24 * time.Hour, 'y': 365 * 24 * time.Hour}
	u, ok := unit[s[len(s)-1]]
	n, err := strconv.ParseFloat(s[:len(s)-1], 64)
	if !ok || err != nil || n < 0 {
		return 0, fmt.Errorf("bad age")
	}
	return time.Duration(n * float64(u)), nil
}

func parseTime(s string) (time.Time, bool, error) {
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return t, true, nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, false, nil
	}
	return time.Time{}, false, fmt.Errorf("bad time")
}

// textLength counts the letters, digits and marks of a text term (what a
// text search plugin indexes; spaces and punctuation are not).
func textLength(s string) int {
	n := 0
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r) {
			n++
		}
	}
	return n
}

// ---------------------------------------------------------------- planning

func prefixOf(n node) string {
	switch x := n.(type) {
	case *cond:
		if x.field != fKey {
			return ""
		}
		switch x.op {
		case "^", "=":
			return x.val
		case "~":
			if i := strings.IndexAny(x.val, "*?"); i >= 0 {
				return x.val[:i]
			}
			return x.val
		}
	case andNode:
		best := ""
		for _, m := range x {
			if p := prefixOf(m); len(p) > len(best) {
				best = p
			}
		}
		return best
	}
	return ""
}

func bucketsOf(n node) []string {
	switch x := n.(type) {
	case *cond:
		if x.field == fBucket && x.op == "=" {
			return []string{x.val}
		}
	case andNode:
		for _, m := range x {
			if b := bucketsOf(m); b != nil {
				return b
			}
		}
	case orNode:
		var out []string
		for _, m := range x {
			b := bucketsOf(m)
			if b == nil {
				return nil
			}
			out = append(out, b...)
		}
		return out
	}
	return nil
}
