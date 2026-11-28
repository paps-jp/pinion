// SPDX-License-Identifier: MIT OR Apache-2.0

// Package yamlite parses the subset of YAML used by pinion.yaml: block
// mappings and sequences, quoted and plain scalars, comments, literal (|)
// and folded (>) block scalars, and single-line flow collections ([a, b] and
// {k: v}). Anchors, tags and multi-document streams are not supported.
//
// Values decode to map[string]any, []any, string, int64, float64, bool and
// nil, ready to be converted with encoding/json.
package yamlite

import (
	"fmt"
	"strconv"
	"strings"
)

type line struct {
	n      int // 1-based line number
	indent int
	text   string // without indentation, comments stripped
	raw    string // original line (for block scalars)
}

// Unmarshal parses a YAML document.
func Unmarshal(data []byte) (any, error) {
	var lines []line
	for i, raw := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		if strings.HasPrefix(strings.TrimSpace(raw), "---") && i == 0 {
			continue
		}
		trimmed := strings.TrimLeft(raw, " ")
		if strings.HasPrefix(trimmed, "\t") {
			return nil, fmt.Errorf("line %d: tabs are not allowed for indentation", i+1)
		}
		text := strings.TrimRight(stripComment(trimmed), " \t")
		lines = append(lines, line{n: i + 1, indent: len(raw) - len(trimmed), text: text, raw: raw})
	}
	p := &parser{lines: lines}
	p.skipBlank()
	if p.i >= len(p.lines) {
		return nil, nil
	}
	v, err := p.block(p.lines[p.i].indent)
	if err != nil {
		return nil, err
	}
	p.skipBlank()
	if p.i < len(p.lines) {
		return nil, fmt.Errorf("line %d: unexpected content (check the indentation)", p.lines[p.i].n)
	}
	return v, nil
}

// stripComment removes a trailing comment outside quotes.
func stripComment(s string) string {
	inS, inD := false, false
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\'' && !inD:
			inS = !inS
		case c == '"' && !inS:
			if i == 0 || s[i-1] != '\\' {
				inD = !inD
			}
		case c == '#' && !inS && !inD && (i == 0 || s[i-1] == ' ' || s[i-1] == '\t'):
			return s[:i]
		}
	}
	return s
}

type parser struct {
	lines []line
	i     int
}

func (p *parser) skipBlank() {
	for p.i < len(p.lines) && p.lines[p.i].text == "" {
		p.i++
	}
}

func (p *parser) errf(l line, format string, args ...any) error {
	return fmt.Errorf("line %d: %s", l.n, fmt.Sprintf(format, args...))
}

func isSeqItem(t string) bool { return t == "-" || strings.HasPrefix(t, "- ") }

// block parses a mapping or sequence whose items are at indent.
func (p *parser) block(indent int) (any, error) {
	p.skipBlank()
	if p.i >= len(p.lines) {
		return nil, nil
	}
	if isSeqItem(p.lines[p.i].text) {
		return p.sequence(indent)
	}
	return p.mapping(indent)
}

func (p *parser) sequence(indent int) (any, error) {
	out := []any{}
	for {
		p.skipBlank()
		if p.i >= len(p.lines) {
			return out, nil
		}
		l := p.lines[p.i]
		if l.indent < indent {
			return out, nil
		}
		if l.indent > indent {
			return nil, p.errf(l, "unexpected indentation")
		}
		if !isSeqItem(l.text) {
			return out, nil
		}
		rest := strings.TrimSpace(strings.TrimPrefix(l.text, "-"))
		switch {
		case rest == "":
			p.i++
			p.skipBlank()
			if p.i < len(p.lines) && p.lines[p.i].indent > indent {
				v, err := p.block(p.lines[p.i].indent)
				if err != nil {
					return nil, err
				}
				out = append(out, v)
			} else {
				out = append(out, nil)
			}
		case looksLikeKey(rest):
			// "- key: value" starts a mapping nested at the item's content.
			off := l.indent + (len(l.text) - len(strings.TrimLeft(strings.TrimPrefix(l.text, "-"), " "))) + 0
			p.lines[p.i] = line{n: l.n, indent: off, text: rest, raw: l.raw}
			v, err := p.mapping(off)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		default:
			p.i++
			v, err := scalarOrFlow(rest)
			if err != nil {
				return nil, p.errf(l, "%v", err)
			}
			out = append(out, v)
		}
	}
}

// looksLikeKey reports whether s starts with "key:" (outside quotes/flow).
func looksLikeKey(s string) bool {
	if s == "" || s[0] == '[' || s[0] == '{' {
		return false
	}
	_, _, ok := splitKey(s)
	return ok
}

// splitKey splits "key: value" (the key may be quoted).
func splitKey(s string) (key, rest string, ok bool) {
	if s[0] == '"' || s[0] == '\'' {
		q := s[0]
		for i := 1; i < len(s); i++ {
			if s[i] == q && (q == '\'' || s[i-1] != '\\') {
				k, err := unquote(s[:i+1])
				if err != nil {
					return "", "", false
				}
				after := s[i+1:]
				if after == ":" || strings.HasPrefix(after, ": ") {
					return k, strings.TrimSpace(after[1:]), true
				}
				return "", "", false
			}
		}
		return "", "", false
	}
	for i := 0; i < len(s); i++ {
		if s[i] == ':' && (i == len(s)-1 || s[i+1] == ' ') {
			return strings.TrimSpace(s[:i]), strings.TrimSpace(s[i+1:]), true
		}
	}
	return "", "", false
}

func (p *parser) mapping(indent int) (any, error) {
	out := map[string]any{}
	for {
		p.skipBlank()
		if p.i >= len(p.lines) {
			return out, nil
		}
		l := p.lines[p.i]
		if l.indent < indent || (l.indent == indent && isSeqItem(l.text)) {
			return out, nil
		}
		if l.indent > indent {
			return nil, p.errf(l, "unexpected indentation")
		}
		key, rest, ok := splitKey(l.text)
		if !ok {
			return nil, p.errf(l, "expected \"key: value\", got %q", l.text)
		}
		if _, dup := out[key]; dup {
			return nil, p.errf(l, "duplicate key %q", key)
		}
		p.i++
		switch {
		case rest == "":
			p.skipBlank()
			if p.i < len(p.lines) && (p.lines[p.i].indent > indent || (p.lines[p.i].indent == indent && isSeqItem(p.lines[p.i].text))) {
				v, err := p.block(p.lines[p.i].indent)
				if err != nil {
					return nil, err
				}
				out[key] = v
			} else {
				out[key] = nil
			}
		case rest == "|" || rest == "|-" || rest == ">" || rest == ">-":
			out[key] = p.blockScalar(indent, rest)
		default:
			v, err := scalarOrFlow(rest)
			if err != nil {
				return nil, p.errf(l, "%v", err)
			}
			out[key] = v
		}
	}
}

func (p *parser) blockScalar(parent int, style string) string {
	var parts []string
	ind := -1
	for p.i < len(p.lines) {
		l := p.lines[p.i]
		rawTrim := strings.TrimLeft(l.raw, " ")
		if rawTrim == "" {
			parts = append(parts, "")
			p.i++
			continue
		}
		cur := len(l.raw) - len(rawTrim)
		if cur <= parent {
			break
		}
		if ind < 0 {
			ind = cur
		}
		if cur < ind {
			break
		}
		parts = append(parts, l.raw[ind:])
		p.i++
	}
	for len(parts) > 0 && parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}
	sep := "\n"
	if strings.HasPrefix(style, ">") {
		sep = " "
	}
	s := strings.Join(parts, sep)
	if !strings.HasSuffix(style, "-") {
		s += "\n"
	}
	return s
}

// ---------------------------------------------------------------- scalars

func scalarOrFlow(s string) (any, error) {
	if s != "" && (s[0] == '[' || s[0] == '{') {
		fp := &flow{s: s}
		v, err := fp.value()
		if err != nil {
			return nil, err
		}
		fp.ws()
		if fp.i != len(fp.s) {
			return nil, fmt.Errorf("unexpected %q after flow collection", fp.s[fp.i:])
		}
		return v, nil
	}
	return scalar(s)
}

func unquote(s string) (string, error) {
	if s[0] == '\'' {
		if len(s) < 2 || s[len(s)-1] != '\'' {
			return "", fmt.Errorf("unterminated string %s", s)
		}
		return strings.ReplaceAll(s[1:len(s)-1], "''", "'"), nil
	}
	v, err := strconv.Unquote(s)
	if err != nil {
		return "", fmt.Errorf("invalid double-quoted string %s", s)
	}
	return v, nil
}

func scalar(s string) (any, error) {
	if s == "" {
		return "", nil
	}
	if s[0] == '"' || s[0] == '\'' {
		return unquote(s)
	}
	switch s {
	case "null", "~", "Null", "NULL":
		return nil, nil
	case "true", "True", "TRUE":
		return true, nil
	case "false", "False", "FALSE":
		return false, nil
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return n, nil
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil && !strings.ContainsAny(s, "xXnN") {
		return f, nil
	}
	return s, nil
}

type flow struct {
	s string
	i int
}

func (f *flow) ws() {
	for f.i < len(f.s) && f.s[f.i] == ' ' {
		f.i++
	}
}

func (f *flow) value() (any, error) {
	f.ws()
	if f.i >= len(f.s) {
		return nil, fmt.Errorf("unexpected end of flow collection")
	}
	switch f.s[f.i] {
	case '[':
		f.i++
		out := []any{}
		for {
			f.ws()
			if f.i < len(f.s) && f.s[f.i] == ']' {
				f.i++
				return out, nil
			}
			v, err := f.value()
			if err != nil {
				return nil, err
			}
			out = append(out, v)
			f.ws()
			if f.i < len(f.s) && f.s[f.i] == ',' {
				f.i++
				continue
			}
			if f.i < len(f.s) && f.s[f.i] == ']' {
				f.i++
				return out, nil
			}
			return nil, fmt.Errorf("expected , or ] in flow sequence")
		}
	case '{':
		f.i++
		out := map[string]any{}
		for {
			f.ws()
			if f.i < len(f.s) && f.s[f.i] == '}' {
				f.i++
				return out, nil
			}
			k, err := f.token(":")
			if err != nil {
				return nil, err
			}
			ks, _ := k.(string)
			if f.i >= len(f.s) || f.s[f.i] != ':' {
				return nil, fmt.Errorf("expected : in flow mapping")
			}
			f.i++
			v, err := f.value()
			if err != nil {
				return nil, err
			}
			out[ks] = v
			f.ws()
			if f.i < len(f.s) && f.s[f.i] == ',' {
				f.i++
				continue
			}
			if f.i < len(f.s) && f.s[f.i] == '}' {
				f.i++
				return out, nil
			}
			return nil, fmt.Errorf("expected , or } in flow mapping")
		}
	}
	return f.token(",]}")
}

// token reads a quoted or plain scalar ending before one of stops.
func (f *flow) token(stops string) (any, error) {
	f.ws()
	if f.i < len(f.s) && (f.s[f.i] == '"' || f.s[f.i] == '\'') {
		q := f.s[f.i]
		for j := f.i + 1; j < len(f.s); j++ {
			if f.s[j] == q && (q == '\'' || f.s[j-1] != '\\') {
				v, err := unquote(f.s[f.i : j+1])
				f.i = j + 1
				return v, err
			}
		}
		return nil, fmt.Errorf("unterminated string in flow collection")
	}
	start := f.i
	for f.i < len(f.s) && !strings.ContainsRune(stops, rune(f.s[f.i])) {
		f.i++
	}
	return scalar(strings.TrimSpace(f.s[start:f.i]))
}
