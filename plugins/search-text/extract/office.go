// SPDX-License-Identifier: MIT OR Apache-2.0

package extract

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"path"
	"sort"
	"strconv"
	"strings"
)

// Office Open XML (docx, xlsx, pptx): a zip of XML parts. Only the parts
// that hold text are read, each with a size limit, and the whole archive
// with a limit on what it inflates to (zip bombs).

const (
	maxZipEntries   = 10000
	maxZipPart      = 64 << 20
	maxZipInflated  = 200 << 20
	maxXMLDepth     = 256
	reasonDamaged   = "damaged-file"
	reasonEncrypted = "encrypted-file"
)

// errTooBig reports an archive that inflates to more than the limits.
var errTooBig = &SkipError{"too-large-inflated"}

type zipDoc struct {
	r        *zip.Reader
	files    map[string]*zip.File
	inflated int64
}

func openZip(body []byte) (*zipDoc, error) {
	r, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		// An encrypted Office file is an OLE compound file, not a zip.
		if bytes.HasPrefix(body, []byte{0xD0, 0xCF, 0x11, 0xE0}) {
			return nil, &SkipError{reasonEncrypted}
		}
		return nil, &SkipError{reasonDamaged}
	}
	if len(r.File) > maxZipEntries {
		return nil, errTooBig
	}
	z := &zipDoc{r: r, files: map[string]*zip.File{}}
	for _, f := range r.File {
		z.files[f.Name] = f
	}
	return z, nil
}

// read inflates one part within the limits; a missing part is nil.
func (z *zipDoc) read(name string) ([]byte, error) {
	f, ok := z.files[name]
	if !ok {
		return nil, nil
	}
	rc, err := f.Open()
	if err != nil {
		return nil, &SkipError{reasonDamaged}
	}
	defer rc.Close()
	b, err := io.ReadAll(io.LimitReader(rc, maxZipPart+1))
	if err != nil {
		return nil, &SkipError{reasonDamaged}
	}
	if len(b) > maxZipPart {
		return nil, errTooBig
	}
	z.inflated += int64(len(b))
	if z.inflated > maxZipInflated {
		return nil, errTooBig
	}
	return b, nil
}

// names returns the parts matching dir/prefix*.xml in numeric order
// (slide2 before slide10).
func (z *zipDoc) names(dir, prefix string) []string {
	var out []string
	for n := range z.files {
		if path.Dir(n) == dir && strings.HasPrefix(path.Base(n), prefix) && strings.HasSuffix(n, ".xml") {
			out = append(out, n)
		}
	}
	num := func(s string) int {
		s = strings.TrimSuffix(strings.TrimPrefix(path.Base(s), prefix), ".xml")
		n, _ := strconv.Atoi(s)
		return n
	}
	sort.Slice(out, func(i, j int) bool { return num(out[i]) < num(out[j]) })
	return out
}

// xmlWalk calls fn for every start element, end element and text of an
// XML part (local names only).
func xmlWalk(b []byte, start func(name string, attr []xml.Attr), end func(name string), text func(s string)) error {
	d := xml.NewDecoder(bytes.NewReader(b))
	d.Strict = false
	depth := 0
	for {
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return &SkipError{reasonDamaged}
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if depth++; depth > maxXMLDepth {
				return &SkipError{reasonDamaged}
			}
			if start != nil {
				start(t.Name.Local, t.Attr)
			}
		case xml.EndElement:
			depth--
			if end != nil {
				end(t.Name.Local)
			}
		case xml.CharData:
			if text != nil {
				text(string(t))
			}
		}
	}
}

func attrVal(attr []xml.Attr, name string) string {
	for _, a := range attr {
		if a.Name.Local == name {
			return a.Value
		}
	}
	return ""
}

// coreProps reads the title and the description of docProps/core.xml.
func coreProps(z *zipDoc) ([]Text, error) {
	b, err := z.read("docProps/core.xml")
	if err != nil || b == nil {
		return nil, err
	}
	var out []Text
	var cur string
	var buf strings.Builder
	err = xmlWalk(b, func(name string, _ []xml.Attr) {
		cur = name
		buf.Reset()
	}, func(name string) {
		if name != cur {
			return
		}
		s := strings.TrimSpace(buf.String())
		switch name {
		case "title":
			if s != "" {
				out = append(out, Text{Title, s})
			}
		case "description", "subject":
			if s != "" {
				out = append(out, Text{Description, s})
			}
		}
		cur = ""
	}, func(s string) {
		if cur != "" {
			buf.WriteString(s)
		}
	})
	return out, err
}

// docx: paragraphs of word/document.xml (and headers, footers, footnotes);
// a paragraph styled Title is the title, Heading* a heading.
func docx(z *zipDoc) ([]Text, error) {
	out, err := coreProps(z)
	if err != nil {
		return nil, err
	}
	var body strings.Builder
	parts := append([]string{"word/document.xml", "word/footnotes.xml", "word/endnotes.xml", "word/comments.xml"},
		append(z.names("word", "header"), z.names("word", "footer")...)...)
	for _, name := range parts {
		b, err := z.read(name)
		if err != nil {
			return nil, err
		}
		if b == nil {
			continue
		}
		var para strings.Builder
		style := ""
		inText := false
		err = xmlWalk(b, func(n string, attr []xml.Attr) {
			switch n {
			case "p":
				para.Reset()
				style = ""
			case "pStyle":
				style = strings.ToLower(attrVal(attr, "val"))
			case "t":
				inText = true
			case "tab":
				para.WriteByte(' ')
			case "br", "cr":
				para.WriteByte('\n')
			}
		}, func(n string) {
			switch n {
			case "t":
				inText = false
			case "p":
				s := strings.TrimSpace(para.String())
				switch {
				case s == "":
				case style == "title":
					out = append(out, Text{Title, s})
				case strings.HasPrefix(style, "heading") || strings.HasPrefix(style, "subtitle"):
					out = append(out, Text{Heading, s})
				default:
					body.WriteString(s)
					body.WriteByte('\n')
				}
				para.Reset()
			}
		}, func(s string) {
			if inText {
				para.WriteString(s)
			}
		})
		if err != nil {
			return nil, err
		}
	}
	if b := body.String(); strings.TrimSpace(b) != "" {
		out = append(out, Text{Body, b})
	}
	return out, nil
}

// xlsx: the shared strings and inline strings of the sheets, sheet names
// as headings.
func xlsx(z *zipDoc) ([]Text, error) {
	out, err := coreProps(z)
	if err != nil {
		return nil, err
	}
	b, err := z.read("xl/workbook.xml")
	if err != nil {
		return nil, err
	}
	if b != nil {
		if err := xmlWalk(b, func(n string, attr []xml.Attr) {
			if n == "sheet" {
				if s := strings.TrimSpace(attrVal(attr, "name")); s != "" {
					out = append(out, Text{Heading, s})
				}
			}
		}, nil, nil); err != nil {
			return nil, err
		}
	}
	var body strings.Builder
	collect := func(b []byte, inline bool) error {
		var cell strings.Builder
		inT, inIS := false, false
		return xmlWalk(b, func(n string, _ []xml.Attr) {
			switch n {
			case "si", "is":
				inIS = true
				cell.Reset()
			case "t":
				inT = true
			}
		}, func(n string) {
			switch n {
			case "t":
				inT = false
			case "si", "is":
				inIS = false
				if s := strings.TrimSpace(cell.String()); s != "" {
					body.WriteString(s)
					body.WriteByte('\n')
				}
			}
		}, func(s string) {
			if inT && (inIS || !inline) {
				cell.WriteString(s)
			}
		})
	}
	if b, err = z.read("xl/sharedStrings.xml"); err != nil {
		return nil, err
	}
	if b != nil {
		if err := collect(b, false); err != nil {
			return nil, err
		}
	}
	for _, name := range z.names("xl/worksheets", "sheet") {
		b, err := z.read(name)
		if err != nil {
			return nil, err
		}
		if err := collect(b, true); err != nil {
			return nil, err
		}
	}
	if s := body.String(); strings.TrimSpace(s) != "" {
		out = append(out, Text{Body, s})
	}
	return out, nil
}

// pptx: the text of the slides (a title placeholder is a heading) and of
// the notes.
func pptx(z *zipDoc) ([]Text, error) {
	out, err := coreProps(z)
	if err != nil {
		return nil, err
	}
	var body strings.Builder
	parts := append(z.names("ppt/slides", "slide"), z.names("ppt/notesSlides", "notesSlide")...)
	for _, name := range parts {
		b, err := z.read(name)
		if err != nil {
			return nil, err
		}
		var shape, para strings.Builder
		title, inT := false, false
		err = xmlWalk(b, func(n string, attr []xml.Attr) {
			switch n {
			case "sp":
				shape.Reset()
				title = false
			case "ph":
				if t := attrVal(attr, "type"); t == "title" || t == "ctrTitle" {
					title = true
				}
			case "p":
				para.Reset()
			case "t":
				inT = true
			case "br":
				para.WriteByte('\n')
			}
		}, func(n string) {
			switch n {
			case "t":
				inT = false
			case "p":
				if s := strings.TrimSpace(para.String()); s != "" {
					shape.WriteString(s)
					shape.WriteByte('\n')
				}
			case "sp":
				s := strings.TrimSpace(shape.String())
				switch {
				case s == "":
				case title:
					out = append(out, Text{Heading, s})
				default:
					body.WriteString(s)
					body.WriteByte('\n')
				}
				shape.Reset()
			}
		}, func(s string) {
			if inT {
				para.WriteString(s)
			}
		})
		if err != nil {
			return nil, err
		}
	}
	if s := body.String(); strings.TrimSpace(s) != "" {
		out = append(out, Text{Body, s})
	}
	return out, nil
}

// office extracts an Office Open XML document of kind k.
func office(k Kind, body []byte) ([]Text, error) {
	z, err := openZip(body)
	if err != nil {
		return nil, err
	}
	switch k {
	case Docx:
		return docx(z)
	case Xlsx:
		return xlsx(z)
	case Pptx:
		return pptx(z)
	}
	return nil, &SkipError{ReasonUnsupported}
}
