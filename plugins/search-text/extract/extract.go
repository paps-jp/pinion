// SPDX-License-Identifier: MIT OR Apache-2.0

// Package extract takes the text out of objects: plain text, Markdown,
// HTML (and XML) and JSON (and JSON Lines), each split into fields.
package extract

import (
	"bytes"
	"encoding/json"
	"errors"
	"html"
	"io"
	"mime"
	"path"
	"strings"
	"unicode/utf8"
)

// Field is where text comes from; a heavier field has a higher number.
type Field uint8

// Fields, lightest first.
const (
	Body Field = iota
	Alt
	Description
	Heading
	Title
	NumFields
)

var fieldNames = [...]string{"body", "alt", "description", "heading", "title"}

func (f Field) String() string {
	if int(f) < len(fieldNames) {
		return fieldNames[f]
	}
	return "body"
}

// Text is a piece of text and its field.
type Text struct {
	Field Field
	S     string
}

// Reasons an object is not indexed.
const (
	ReasonUnsupported = "unsupported-format"
	ReasonBinary      = "binary"
	ReasonCharset     = "unsupported-charset"
	ReasonEmpty       = "no-text"
)

// Version is the version of the extractors. It goes up when they learn a
// format, so that objects skipped by an older version can be sent again
// (Retryable).
var Version uint32 = 4 // 2: Office, 3: PDF, 4: imported N-grams (.ngt, read by the index)

// Retryable reports whether an object skipped for reason may be extracted
// by a newer version of the extractors.
func Retryable(reason string) bool {
	switch reason {
	case ReasonUnsupported, ReasonCharset, "extract-failed":
		return true
	}
	return false
}

// SkipError reports an object whose text cannot be taken out.
type SkipError struct{ Reason string }

func (e *SkipError) Error() string { return "not indexed: " + e.Reason }

// Kind is the format of an object.
type Kind int

// Formats.
const (
	Unknown Kind = iota
	Plain
	Markdown
	HTML
	JSON
	Docx
	Xlsx
	Pptx
	PDF
)

// Isolated reports formats whose readers are complex enough to run in a
// separate process (untrusted binary input).
func (k Kind) Isolated() bool { return k == Docx || k == Xlsx || k == Pptx || k == PDF }

var officeTypes = map[string]Kind{
	"application/vnd.openxmlformats-officedocument.wordprocessingml.document":   Docx,
	"application/vnd.ms-word.document.macroenabled.12":                          Docx,
	"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet":         Xlsx,
	"application/vnd.ms-excel.sheet.macroenabled.12":                            Xlsx,
	"application/vnd.openxmlformats-officedocument.presentationml.presentation": Pptx,
	"application/vnd.ms-powerpoint.presentation.macroenabled.12":                Pptx,
}

// KindOf decides the format from the content type, or the key's extension
// when the type says nothing (empty or application/octet-stream).
func KindOf(contentType, key string) (Kind, string) {
	mt, params, _ := mime.ParseMediaType(contentType)
	mt = strings.ToLower(mt)
	cs := strings.ToLower(params["charset"])
	switch {
	case mt == "text/html" || mt == "application/xhtml+xml" || mt == "text/xml" || mt == "application/xml" || strings.HasSuffix(mt, "+xml"):
		return HTML, cs
	case mt == "text/markdown" || mt == "text/x-markdown":
		return Markdown, cs
	case mt == "application/json" || strings.HasSuffix(mt, "+json") || mt == "application/x-ndjson" || mt == "application/jsonl" || mt == "application/json-seq":
		return JSON, cs
	case strings.HasPrefix(mt, "text/"):
		if k := byExt(key); k == Markdown || k == HTML || k == JSON {
			return k, cs // text/plain for a .md file
		}
		return Plain, cs
	case mt == "" || mt == "application/octet-stream" || mt == "binary/octet-stream" || mt == "application/zip" || mt == "application/x-zip-compressed":
		return byExt(key), cs
	case mt == "application/pdf" || mt == "application/x-pdf":
		return PDF, cs
	}
	if k, ok := officeTypes[mt]; ok {
		return k, cs
	}
	return Unknown, cs
}

func byExt(key string) Kind {
	switch strings.ToLower(path.Ext(key)) {
	case ".txt", ".text", ".csv", ".tsv", ".log":
		return Plain
	case ".md", ".markdown":
		return Markdown
	case ".html", ".htm", ".xhtml", ".xml":
		return HTML
	case ".json", ".jsonl", ".ndjson":
		return JSON
	case ".docx", ".docm":
		return Docx
	case ".xlsx", ".xlsm":
		return Xlsx
	case ".pptx", ".pptm":
		return Pptx
	case ".pdf":
		return PDF
	}
	return Unknown
}

// Extract returns the text of an object, or a *SkipError.
func Extract(contentType, key string, body []byte) ([]Text, error) {
	kind, cs := KindOf(contentType, key)
	switch kind {
	case Unknown:
		return nil, &SkipError{ReasonUnsupported}
	case Docx, Xlsx, Pptx:
		return nonEmpty(office(kind, body))
	case PDF:
		return nonEmpty(pdfText(body))
	}
	switch cs {
	case "", "utf-8", "utf8", "us-ascii", "ascii":
	default:
		return nil, &SkipError{ReasonCharset}
	}
	head := body[:min(len(body), 8192)]
	if bytes.IndexByte(head, 0) >= 0 {
		return nil, &SkipError{ReasonBinary}
	}
	body = bytes.TrimPrefix(body, []byte("\xEF\xBB\xBF"))
	s := string(body)
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, " ")
	}
	var out []Text
	switch kind {
	case Plain:
		out = []Text{{Body, s}}
	case Markdown:
		out = markdown(s)
	case HTML:
		out = htmlText(s)
	case JSON:
		var err error
		if out, err = jsonText(s); err != nil {
			out = []Text{{Body, s}} // not JSON after all: index it as text
		}
	}
	if len(out) == 0 {
		return nil, &SkipError{ReasonEmpty}
	}
	return out, nil
}

// nonEmpty turns an extraction without text into a skip.
func nonEmpty(ts []Text, err error) ([]Text, error) {
	if err != nil {
		return nil, err
	}
	for _, t := range ts {
		if strings.TrimSpace(t.S) != "" {
			return ts, nil
		}
	}
	return nil, &SkipError{ReasonEmpty}
}

// ---------------------------------------------------------------- Markdown

func markdown(s string) []Text {
	var out []Text
	var body strings.Builder
	lines := strings.Split(s, "\n")
	i := 0
	// Front matter: --- ... --- with title: and description:.
	if len(lines) > 0 && strings.TrimSpace(lines[0]) == "---" {
		for j := 1; j < len(lines); j++ {
			l := strings.TrimSpace(lines[j])
			if l == "---" || l == "..." {
				i = j + 1
				break
			}
			if k, v, ok := strings.Cut(l, ":"); ok {
				v = strings.Trim(strings.TrimSpace(v), `"'`)
				switch strings.ToLower(strings.TrimSpace(k)) {
				case "title":
					out = append(out, Text{Title, v})
				case "description", "summary":
					out = append(out, Text{Description, v})
				}
			}
		}
	}
	for ; i < len(lines); i++ {
		l := lines[i]
		t := strings.TrimLeft(l, " ")
		if strings.HasPrefix(t, "#") {
			h := strings.TrimLeft(t, "#")
			if h == "" || h[0] == ' ' || h[0] == '\t' {
				out = append(out, Text{Heading, strings.TrimSpace(strings.TrimRight(strings.TrimSpace(h), "#"))})
				continue
			}
		}
		// Image alt text: ![alt](url).
		for {
			a := strings.Index(l, "![")
			if a < 0 {
				break
			}
			b := strings.Index(l[a:], "](")
			if b < 0 {
				break
			}
			out = append(out, Text{Alt, l[a+2 : a+b]})
			l = l[:a] + " " + l[a+b+2:]
		}
		body.WriteString(l)
		body.WriteByte('\n')
	}
	if b := body.String(); strings.TrimSpace(b) != "" {
		out = append(out, Text{Body, b})
	}
	return out
}

// ---------------------------------------------------------------- HTML

// skipped elements: their text is not content.
var skipTags = map[string]bool{"script": true, "style": true, "noscript": true, "template": true, "svg": true}

// block elements end a line.
var blockTags = map[string]bool{"p": true, "div": true, "br": true, "li": true, "ul": true, "ol": true, "tr": true, "td": true, "th": true,
	"table": true, "section": true, "article": true, "header": true, "footer": true, "nav": true, "aside": true, "main": true,
	"blockquote": true, "pre": true, "hr": true, "dd": true, "dt": true, "dl": true, "figure": true, "figcaption": true, "form": true,
	"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true, "title": true, "option": true}

func htmlText(s string) []Text {
	var out []Text
	var body, cur strings.Builder
	field := Body
	skip := ""
	flush := func() {
		if t := strings.TrimSpace(cur.String()); t != "" {
			out = append(out, Text{field, html.UnescapeString(t)})
		}
		cur.Reset()
	}
	for i := 0; i < len(s); {
		if s[i] != '<' {
			j := strings.IndexByte(s[i:], '<')
			if j < 0 {
				j = len(s) - i
			}
			if skip == "" {
				if field == Body {
					body.WriteString(html.UnescapeString(s[i : i+j]))
				} else {
					cur.WriteString(s[i : i+j])
				}
			}
			i += j
			continue
		}
		if strings.HasPrefix(s[i:], "<!--") {
			j := strings.Index(s[i+4:], "-->")
			if j < 0 {
				break
			}
			i += 4 + j + 3
			continue
		}
		if strings.HasPrefix(s[i:], "<![CDATA[") {
			j := strings.Index(s[i+9:], "]]>")
			if j < 0 {
				j = len(s) - i - 9
			}
			if skip == "" {
				body.WriteString(s[i+9 : i+9+j])
			}
			i += 9 + j + 3
			continue
		}
		end := tagEnd(s, i+1)
		tag := s[i+1 : end]
		i = min(end+1, len(s))
		closing := strings.HasPrefix(tag, "/")
		tag = strings.TrimPrefix(tag, "/")
		if strings.HasPrefix(tag, "!") || strings.HasPrefix(tag, "?") {
			continue // doctype, processing instruction
		}
		name, attrs := splitTag(tag)
		if skip != "" {
			if closing && name == skip {
				skip = ""
			}
			continue
		}
		if !closing && skipTags[name] && !strings.HasSuffix(tag, "/") {
			skip = name
			continue
		}
		var f Field = Body
		switch name {
		case "title":
			f = Title
		case "h1", "h2", "h3", "h4", "h5", "h6":
			f = Heading
		}
		if f != Body {
			if closing {
				flush()
				field = Body
			} else {
				flush()
				field = f
			}
		}
		if blockTags[name] && field == Body {
			body.WriteByte('\n')
		}
		if closing {
			continue
		}
		switch name {
		case "img", "area":
			if v := attr(attrs, "alt"); v != "" {
				out = append(out, Text{Alt, v})
			}
		case "meta":
			n := strings.ToLower(attr(attrs, "name") + attr(attrs, "property"))
			if n == "description" || n == "og:description" || n == "twitter:description" {
				if v := attr(attrs, "content"); v != "" {
					out = append(out, Text{Description, v})
				}
			}
		}
	}
	flush()
	if b := body.String(); strings.TrimSpace(b) != "" {
		out = append(out, Text{Body, b})
	}
	return out
}

// tagEnd finds the '>' that ends a tag starting at i, skipping quoted
// attribute values.
func tagEnd(s string, i int) int {
	q := byte(0)
	for ; i < len(s); i++ {
		c := s[i]
		switch {
		case q != 0:
			if c == q {
				q = 0
			}
		case c == '"' || c == '\'':
			q = c
		case c == '>':
			return i
		}
	}
	return len(s)
}

func splitTag(tag string) (name, attrs string) {
	i := strings.IndexAny(tag, " \t\r\n/")
	if i < 0 {
		return strings.ToLower(tag), ""
	}
	return strings.ToLower(tag[:i]), tag[i:]
}

// attr returns the unescaped value of an attribute.
func attr(attrs, name string) string {
	s := attrs
	for len(s) > 0 {
		s = strings.TrimLeft(s, " \t\r\n/")
		i := strings.IndexAny(s, "= \t\r\n/")
		if i < 0 {
			return ""
		}
		n := strings.ToLower(s[:i])
		s = strings.TrimLeft(s[i:], " \t\r\n")
		if !strings.HasPrefix(s, "=") {
			continue
		}
		s = strings.TrimLeft(s[1:], " \t\r\n")
		var v string
		if s != "" && (s[0] == '"' || s[0] == '\'') {
			j := strings.IndexByte(s[1:], s[0])
			if j < 0 {
				return ""
			}
			v, s = s[1:1+j], s[2+j:]
		} else {
			j := strings.IndexAny(s, " \t\r\n>")
			if j < 0 {
				j = len(s)
			}
			v, s = s[:j], s[j:]
		}
		if n == name {
			return html.UnescapeString(v)
		}
	}
	return ""
}

// ---------------------------------------------------------------- JSON

var jsonFields = map[string]Field{"title": Title, "name": Title, "headline": Title, "subject": Title,
	"description": Description, "summary": Description, "abstract": Description,
	"heading": Heading, "alt": Alt, "caption": Alt}

// jsonText takes the strings out of JSON values (JSON Lines: one after
// the other).
func jsonText(s string) ([]Text, error) {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var out []Text
	var body strings.Builder
	n := 0
	for {
		var v any
		err := dec.Decode(&v)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		n++
		walk(v, Body, &out, &body, 0)
		body.WriteByte('\n')
	}
	if n == 0 {
		return nil, errors.New("no JSON value")
	}
	if b := body.String(); strings.TrimSpace(b) != "" {
		out = append(out, Text{Body, b})
	}
	return out, nil
}

func walk(v any, f Field, out *[]Text, body *strings.Builder, depth int) {
	if depth > 64 {
		return
	}
	switch x := v.(type) {
	case string:
		if f == Body {
			body.WriteString(x)
			body.WriteByte('\n')
		} else {
			*out = append(*out, Text{f, x})
		}
	case []any:
		for _, e := range x {
			walk(e, f, out, body, depth+1)
		}
	case map[string]any:
		for k, e := range x {
			g := Body
			if jf, ok := jsonFields[strings.ToLower(k)]; ok {
				g = jf
			}
			walk(e, g, out, body, depth+1)
		}
	}
}
