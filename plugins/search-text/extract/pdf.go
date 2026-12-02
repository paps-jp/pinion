// SPDX-License-Identifier: MIT OR Apache-2.0

package extract

import (
	"bytes"
	"compress/flate"
	"compress/zlib"
	"embed"
	"encoding/ascii85"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"math"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode/utf16"
	"unicode/utf8"
)

// A PDF reader for text, standard library only. It does not trust the
// cross-reference table: it finds the objects by scanning the file ("N G
// obj", later definitions win) and reads object streams, so damaged or
// incrementally updated files work too. Text comes from the text operators
// of the page content streams (and of the forms they draw), decoded with
// the fonts' ToUnicode maps, the CID tables of the Adobe character
// collections (Japan1, GB1, CNS1, Korea1; extract/cid, BSD-3-Clause, see
// LICENSE-Adobe-cmap-resources.md there), UTF-16 encodings, or the simple
// encodings (WinAnsi, MacRoman, Standard and Differences).

const (
	pdfMaxObjects  = 1 << 20
	pdfMaxStream   = 64 << 20
	pdfMaxInflated = 256 << 20
	pdfMaxOps      = 20 << 20
	pdfMaxText     = 16 << 20
	pdfMaxDepth    = 64
	pdfMaxForms    = 8
)

// Skip reasons of PDF files.
const (
	ReasonNoFont = "unsupported-font" // text drawn with fonts that cannot be decoded
)

type pdfName string

type pdfRef struct{ n, g int }

type pdfDict map[pdfName]any

type pdfStream struct {
	d   pdfDict
	raw []byte
}

type pdfOp string // an operator of a content stream

var errPDF = &SkipError{reasonDamaged}

// ---------------------------------------------------------------- lexer

type pdfLexer struct {
	b []byte
	i int
}

func isPDFSpace(c byte) bool {
	return c == ' ' || c == '\n' || c == '\r' || c == '\t' || c == '\f' || c == 0
}

func isPDFDelim(c byte) bool {
	return strings.IndexByte("()<>[]{}/%", c) >= 0
}

func (l *pdfLexer) skip() {
	for l.i < len(l.b) {
		c := l.b[l.i]
		if isPDFSpace(c) {
			l.i++
			continue
		}
		if c == '%' {
			for l.i < len(l.b) && l.b[l.i] != '\n' && l.b[l.i] != '\r' {
				l.i++
			}
			continue
		}
		return
	}
}

func (l *pdfLexer) regular() []byte {
	s := l.i
	for l.i < len(l.b) && !isPDFSpace(l.b[l.i]) && !isPDFDelim(l.b[l.i]) {
		l.i++
	}
	return l.b[s:l.i]
}

// object reads one object (or an operator of a content stream); depth
// bounds nesting.
func (l *pdfLexer) object(depth int) (any, error) {
	if depth > pdfMaxDepth {
		return nil, errPDF
	}
	l.skip()
	if l.i >= len(l.b) {
		return nil, io.EOF
	}
	c := l.b[l.i]
	switch {
	case c == '/':
		l.i++
		raw := l.regular()
		if bytes.IndexByte(raw, '#') < 0 {
			return pdfName(raw), nil
		}
		var b strings.Builder
		for k := 0; k < len(raw); k++ {
			if raw[k] == '#' && k+2 < len(raw) {
				if v, err := strconv.ParseUint(string(raw[k+1:k+3]), 16, 8); err == nil {
					b.WriteByte(byte(v))
					k += 2
					continue
				}
			}
			b.WriteByte(raw[k])
		}
		return pdfName(b.String()), nil
	case c == '(':
		return l.literal()
	case c == '<':
		if l.i+1 < len(l.b) && l.b[l.i+1] == '<' {
			l.i += 2
			d := pdfDict{}
			for {
				l.skip()
				if l.i+1 < len(l.b) && l.b[l.i] == '>' && l.b[l.i+1] == '>' {
					l.i += 2
					break
				}
				k, err := l.object(depth + 1)
				if err != nil {
					return nil, err
				}
				name, ok := k.(pdfName)
				if !ok {
					return nil, errPDF
				}
				v, err := l.object(depth + 1)
				if err != nil {
					return nil, err
				}
				d[name] = v
			}
			return d, nil
		}
		l.i++
		s := l.i
		for l.i < len(l.b) && l.b[l.i] != '>' {
			l.i++
		}
		h := make([]byte, 0, l.i-s)
		for _, x := range l.b[s:l.i] {
			if !isPDFSpace(x) {
				h = append(h, x)
			}
		}
		l.i++
		if len(h)%2 == 1 {
			h = append(h, '0')
		}
		out := make([]byte, len(h)/2)
		if _, err := hex.Decode(out, h); err != nil {
			return []byte{}, nil
		}
		return out, nil
	case c == '[':
		l.i++
		var a []any
		for {
			l.skip()
			if l.i >= len(l.b) {
				return nil, errPDF
			}
			if l.b[l.i] == ']' {
				l.i++
				return a, nil
			}
			v, err := l.object(depth + 1)
			if err != nil {
				return nil, err
			}
			a = append(a, v)
		}
	case c == ']' || c == '>' || c == ')' || c == '{' || c == '}':
		l.i++
		return pdfOp(string(c)), nil
	case c >= '0' && c <= '9' || c == '-' || c == '+' || c == '.':
		raw := l.regular()
		f, err := strconv.ParseFloat(string(raw), 64)
		if err != nil {
			return pdfOp(raw), nil
		}
		// "N G R" is a reference.
		if n, err := strconv.Atoi(string(raw)); err == nil && n >= 0 {
			save := l.i
			l.skip()
			s := l.i
			g := l.regular()
			if gi, err := strconv.Atoi(string(g)); err == nil && len(g) > 0 && gi >= 0 && l.i > s {
				l.skip()
				if l.i < len(l.b) && l.b[l.i] == 'R' && (l.i+1 == len(l.b) || isPDFSpace(l.b[l.i+1]) || isPDFDelim(l.b[l.i+1])) {
					l.i++
					return pdfRef{n, gi}, nil
				}
			}
			l.i = save
		}
		return f, nil
	}
	raw := l.regular()
	if len(raw) == 0 {
		l.i++
		return pdfOp(string(c)), nil
	}
	switch string(raw) {
	case "true":
		return true, nil
	case "false":
		return false, nil
	case "null":
		return nil, nil
	}
	return pdfOp(raw), nil
}

func (l *pdfLexer) literal() ([]byte, error) {
	l.i++
	var out []byte
	depth := 1
	for l.i < len(l.b) {
		c := l.b[l.i]
		l.i++
		switch c {
		case '(':
			depth++
		case ')':
			if depth--; depth == 0 {
				return out, nil
			}
		case '\\':
			if l.i >= len(l.b) {
				return out, nil
			}
			e := l.b[l.i]
			l.i++
			switch e {
			case 'n':
				c = '\n'
			case 'r':
				c = '\r'
			case 't':
				c = '\t'
			case 'b':
				c = '\b'
			case 'f':
				c = '\f'
			case '\r':
				if l.i < len(l.b) && l.b[l.i] == '\n' {
					l.i++
				}
				continue
			case '\n':
				continue
			default:
				if e >= '0' && e <= '7' {
					v := int(e - '0')
					for k := 0; k < 2 && l.i < len(l.b) && l.b[l.i] >= '0' && l.b[l.i] <= '7'; k++ {
						v = v*8 + int(l.b[l.i]-'0')
						l.i++
					}
					c = byte(v)
				} else {
					c = e
				}
			}
		}
		out = append(out, c)
	}
	return out, nil
}

// ---------------------------------------------------------------- document

type pdfDoc struct {
	b        []byte
	offsets  map[int]int // object number -> offset of its body
	objstm   map[int][2]int
	cache    map[int]any
	busy     map[int]bool
	inflated int64
	trailer  pdfDict
}

var objRe = regexp.MustCompile(`(?:^|[^0-9])(\d{1,10})[ \t\r\n\f\x00]+(\d{1,5})[ \t\r\n\f\x00]+obj\b`)

func openPDF(b []byte) (*pdfDoc, error) {
	if !bytes.Contains(b[:min(len(b), 1024)], []byte("%PDF-")) {
		return nil, errPDF
	}
	d := &pdfDoc{b: b, offsets: map[int]int{}, objstm: map[int][2]int{}, cache: map[int]any{}, busy: map[int]bool{}}
	for _, m := range objRe.FindAllSubmatchIndex(b, pdfMaxObjects+1) {
		n, err := strconv.Atoi(string(b[m[2]:m[3]]))
		if err != nil {
			continue
		}
		d.offsets[n] = m[1]
	}
	if len(d.offsets) == 0 || len(d.offsets) > pdfMaxObjects {
		return nil, errPDF
	}
	// Trailers: the classic ones and those of cross-reference streams;
	// later ones (incremental updates) win.
	d.trailer = pdfDict{}
	for _, at := range allIndex(b, []byte("trailer")) {
		l := &pdfLexer{b: b, i: at + len("trailer")}
		if t, err := l.object(0); err == nil {
			if td, ok := t.(pdfDict); ok {
				for k, v := range td {
					d.trailer[k] = v
				}
			}
		}
	}
	// Object streams and cross-reference stream dictionaries.
	for n := range d.offsets {
		o := d.raw(n)
		st, ok := o.(*pdfStream)
		if !ok {
			continue
		}
		switch st.d[pdfName("Type")] {
		case pdfName("ObjStm"):
			d.readObjStm(n, st)
		case pdfName("XRef"):
			for _, k := range []pdfName{"Root", "Info", "Encrypt"} {
				if v, ok := st.d[k]; ok {
					if _, set := d.trailer[k]; !set {
						d.trailer[k] = v
					}
				}
			}
		}
	}
	return d, nil
}

func allIndex(b, sub []byte) []int {
	var out []int
	for i := 0; ; {
		k := bytes.Index(b[i:], sub)
		if k < 0 {
			return out
		}
		out = append(out, i+k)
		i += k + len(sub)
	}
}

// raw parses the object at its offset (no object streams, no cache).
func (d *pdfDoc) raw(n int) any {
	off, ok := d.offsets[n]
	if !ok {
		return nil
	}
	l := &pdfLexer{b: d.b, i: off}
	o, err := l.object(0)
	if err != nil {
		return nil
	}
	dict, ok := o.(pdfDict)
	if !ok {
		return o
	}
	l.skip()
	if !bytes.HasPrefix(d.b[l.i:], []byte("stream")) {
		return dict
	}
	s := l.i + len("stream")
	if s < len(d.b) && d.b[s] == '\r' {
		s++
	}
	if s < len(d.b) && d.b[s] == '\n' {
		s++
	}
	end := -1
	if n, ok := dict[pdfName("Length")].(float64); ok && n >= 0 && s+int(n) <= len(d.b) {
		e := s + int(n)
		rest := d.b[e:min(len(d.b), e+32)]
		if bytes.Contains(rest, []byte("endstream")) {
			end = e
		}
	}
	if end < 0 {
		k := bytes.Index(d.b[s:], []byte("endstream"))
		if k < 0 {
			return dict
		}
		end = s + k
		for end > s && (d.b[end-1] == '\n' || d.b[end-1] == '\r') {
			end--
		}
	}
	if end-s > pdfMaxStream {
		return dict
	}
	return &pdfStream{d: dict, raw: d.b[s:end]}
}

func (d *pdfDoc) readObjStm(n int, st *pdfStream) {
	data, err := d.decode(st)
	if err != nil {
		return
	}
	cnt, _ := st.d[pdfName("N")].(float64)
	first, _ := st.d[pdfName("First")].(float64)
	if cnt <= 0 || cnt > pdfMaxObjects || first < 0 || int(first) > len(data) {
		return
	}
	l := &pdfLexer{b: data}
	for k := 0; k < int(cnt); k++ {
		a, err1 := l.object(0)
		b, err2 := l.object(0)
		on, ok1 := a.(float64)
		off, ok2 := b.(float64)
		if err1 != nil || err2 != nil || !ok1 || !ok2 {
			return
		}
		if _, direct := d.offsets[int(on)]; !direct {
			d.objstm[int(on)] = [2]int{n, int(first) + int(off)}
		}
	}
}

// get returns object n, from the file or an object stream.
func (d *pdfDoc) get(n int) any {
	if o, ok := d.cache[n]; ok {
		return o
	}
	if d.busy[n] {
		return nil
	}
	d.busy[n] = true
	defer delete(d.busy, n)
	var o any
	if _, ok := d.offsets[n]; ok {
		o = d.raw(n)
	} else if loc, ok := d.objstm[n]; ok {
		if st, ok := d.get(loc[0]).(*pdfStream); ok {
			if data, err := d.decode(st); err == nil && loc[1] < len(data) {
				l := &pdfLexer{b: data, i: loc[1]}
				o, _ = l.object(0)
			}
		}
	}
	d.cache[n] = o
	return o
}

// resolve follows references.
func (d *pdfDoc) resolve(o any) any {
	for k := 0; k < 32; k++ {
		r, ok := o.(pdfRef)
		if !ok {
			return o
		}
		o = d.get(r.n)
	}
	return nil
}

func (d *pdfDoc) dict(o any) pdfDict {
	switch x := d.resolve(o).(type) {
	case pdfDict:
		return x
	case *pdfStream:
		return x.d
	}
	return nil
}

// decode applies a stream's filters.
func (d *pdfDoc) decode(st *pdfStream) ([]byte, error) {
	var filters []pdfName
	switch f := d.resolve(st.d[pdfName("Filter")]).(type) {
	case pdfName:
		filters = []pdfName{f}
	case []any:
		for _, x := range f {
			if n, ok := d.resolve(x).(pdfName); ok {
				filters = append(filters, n)
			}
		}
	}
	var parms []pdfDict
	switch p := d.resolve(st.d[pdfName("DecodeParms")]).(type) {
	case pdfDict:
		parms = []pdfDict{p}
	case []any:
		for _, x := range p {
			parms = append(parms, d.dict(x))
		}
	}
	data := st.raw
	for i, f := range filters {
		var err error
		switch f {
		case "FlateDecode", "Fl":
			data, err = d.inflate(data)
			if err == nil && i < len(parms) && parms[i] != nil {
				data, err = unpredict(data, parms[i])
			}
		case "ASCIIHexDecode", "AHx":
			data = asciiHex(data)
		case "ASCII85Decode", "A85":
			data, err = a85(data)
		case "RunLengthDecode", "RL":
			data = runLength(data)
		default:
			return nil, errors.New("unsupported filter " + string(f))
		}
		if err != nil {
			return nil, err
		}
	}
	return data, nil
}

func (d *pdfDoc) inflate(b []byte) ([]byte, error) {
	var r io.Reader
	if zr, err := zlib.NewReader(bytes.NewReader(b)); err == nil {
		r = zr
	} else {
		r = flate.NewReader(bytes.NewReader(b))
	}
	out, err := io.ReadAll(io.LimitReader(r, pdfMaxStream+1))
	if len(out) > pdfMaxStream {
		return nil, errTooBig
	}
	if d.inflated += int64(len(out)); d.inflated > pdfMaxInflated {
		return nil, errTooBig
	}
	if err != nil && len(out) == 0 {
		return nil, err
	}
	return out, nil // keep what a truncated stream gave
}

// unpredict undoes the PNG predictors of FlateDecode (cross-reference and
// object streams); TIFF predictors are left alone.
func unpredict(b []byte, p pdfDict) ([]byte, error) {
	pred, _ := p[pdfName("Predictor")].(float64)
	if pred < 10 {
		return b, nil
	}
	cols := 1
	if c, ok := p[pdfName("Columns")].(float64); ok && c > 0 && c < 1<<16 {
		cols = int(c)
	}
	row := cols + 1
	if len(b)%row != 0 {
		return b, nil
	}
	out := make([]byte, 0, len(b)/row*cols)
	prev := make([]byte, cols)
	for i := 0; i+row <= len(b); i += row {
		t, cur := b[i], append([]byte(nil), b[i+1:i+row]...)
		for k := range cur {
			var left, up, ul byte
			if k > 0 {
				left, ul = cur[k-1], prev[k-1]
			}
			up = prev[k]
			switch t {
			case 1:
				cur[k] += left
			case 2:
				cur[k] += up
			case 3:
				cur[k] += byte((int(left) + int(up)) / 2)
			case 4:
				pa, pb, pc := abs(int(up)-int(ul)), abs(int(left)-int(ul)), abs(int(left)+int(up)-2*int(ul))
				switch {
				case pa <= pb && pa <= pc:
					cur[k] += left
				case pb <= pc:
					cur[k] += up
				default:
					cur[k] += ul
				}
			}
		}
		out = append(out, cur...)
		prev = cur
	}
	return out, nil
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

func asciiHex(b []byte) []byte {
	var h []byte
	for _, c := range b {
		if c == '>' {
			break
		}
		if !isPDFSpace(c) {
			h = append(h, c)
		}
	}
	if len(h)%2 == 1 {
		h = append(h, '0')
	}
	out := make([]byte, len(h)/2)
	n, _ := hex.Decode(out, h)
	return out[:n]
}

func a85(b []byte) ([]byte, error) {
	b = bytes.TrimPrefix(bytes.TrimSpace(b), []byte("<~"))
	if i := bytes.Index(b, []byte("~>")); i >= 0 {
		b = b[:i]
	}
	out := make([]byte, len(b))
	n, _, err := ascii85.Decode(out, b, true)
	return out[:n], err
}

func runLength(b []byte) []byte {
	var out []byte
	for i := 0; i < len(b); {
		n := int(b[i])
		i++
		switch {
		case n == 128:
			return out
		case n < 128:
			e := min(len(b), i+n+1)
			out = append(out, b[i:e]...)
			i = e
		default:
			if i < len(b) {
				out = append(out, bytes.Repeat(b[i:i+1], 257-n)...)
				i++
			}
		}
		if len(out) > pdfMaxStream {
			return out
		}
	}
	return out
}

// ---------------------------------------------------------------- fonts

//go:embed cid/*.bin
var cidFiles embed.FS

var (
	cidMu     sync.Mutex
	cidTables = map[string]map[uint32]rune{}
)

// cidTable returns the CID -> Unicode table of an Adobe collection
// (Japan1, GB1, CNS1, Korea1), or nil.
func cidTable(ordering string) map[uint32]rune {
	cidMu.Lock()
	defer cidMu.Unlock()
	if t, ok := cidTables[ordering]; ok {
		return t
	}
	var t map[uint32]rune
	if raw, err := cidFiles.ReadFile("cid/" + ordering + ".bin"); err == nil {
		if b, err := io.ReadAll(flate.NewReader(bytes.NewReader(raw))); err == nil {
			t = map[uint32]rune{}
			cid := uint32(0)
			next := func() (uint64, bool) {
				v, n := binary.Uvarint(b)
				if n <= 0 {
					return 0, false
				}
				b = b[n:]
				return v, true
			}
			for len(b) > 0 {
				delta, ok1 := next()
				uni, ok2 := next()
				run, ok3 := next()
				if !ok1 || !ok2 || !ok3 {
					break
				}
				cid += uint32(delta)
				for k := uint64(0); k < run; k++ {
					t[cid] = rune(uni + k)
					cid++
				}
			}
		}
	}
	cidTables[ordering] = t
	return t
}

// pdfFont decodes the strings shown with one font.
type pdfFont struct {
	toUni   map[uint32]string
	lens    []int // code lengths in bytes, from the codespace ranges
	twoByte bool  // a composite font with 2-byte codes
	cid     map[uint32]rune
	utf16   bool
	simple  *[256]rune
	known   bool // the font can be decoded at all
}

func (d *pdfDoc) font(o any) *pdfFont {
	fd := d.dict(o)
	f := &pdfFont{}
	if fd == nil {
		return f
	}
	if tu, ok := d.resolve(fd[pdfName("ToUnicode")]).(*pdfStream); ok {
		if data, err := d.decode(tu); err == nil {
			f.toUni, f.lens = parseToUnicode(data)
		}
	}
	if d.resolve(fd[pdfName("Subtype")]) == pdfName("Type0") {
		f.twoByte = true
		enc, _ := d.resolve(fd[pdfName("Encoding")]).(pdfName)
		e := string(enc)
		switch {
		case strings.HasPrefix(e, "Uni") && (strings.Contains(e, "-UCS2-") || strings.Contains(e, "-UTF16-")):
			f.utf16 = true
		case e == "Identity-H" || e == "Identity-V":
			if desc, ok := d.resolve(fd[pdfName("DescendantFonts")]).([]any); ok && len(desc) > 0 {
				if info := d.dict(d.dict(desc[0])[pdfName("CIDSystemInfo")]); info != nil {
					if ord, ok := d.resolve(info[pdfName("Ordering")]).([]byte); ok {
						f.cid = cidTable(string(ord))
					}
				}
			}
		}
		f.known = f.toUni != nil || f.utf16 || f.cid != nil
		return f
	}
	f.simple = simpleEncoding(d, fd)
	f.known = true
	return f
}

// decode turns the bytes of a shown string into text.
func (f *pdfFont) decode(s []byte, out *strings.Builder) {
	if f.utf16 && f.toUni == nil {
		u := make([]uint16, 0, len(s)/2)
		for i := 0; i+1 < len(s); i += 2 {
			u = append(u, uint16(s[i])<<8|uint16(s[i+1]))
		}
		out.WriteString(string(utf16.Decode(u)))
		return
	}
	for i := 0; i < len(s); {
		n := 1
		if f.twoByte {
			n = 2
		}
		if f.toUni != nil && len(f.lens) > 0 {
			// The shortest code length whose code is mapped.
			for _, l := range f.lens {
				if i+l <= len(s) {
					if _, ok := f.toUni[code(s[i:i+l])]; ok {
						n = l
						break
					}
				}
			}
		}
		if i+n > len(s) {
			break
		}
		c := code(s[i : i+n])
		i += n
		if t, ok := f.toUni[c]; ok {
			out.WriteString(t)
			continue
		}
		switch {
		case f.cid != nil:
			if r, ok := f.cid[c]; ok {
				out.WriteRune(r)
			}
		case f.simple != nil && c < 256:
			if r := f.simple[c]; r != 0 {
				out.WriteRune(r)
			}
		}
	}
}

func code(b []byte) uint32 {
	var c uint32
	for _, x := range b {
		c = c<<8 | uint32(x)
	}
	return c
}

// utf16be decodes a ToUnicode destination.
func utf16be(b []byte) string {
	u := make([]uint16, 0, len(b)/2)
	for i := 0; i+1 < len(b); i += 2 {
		u = append(u, uint16(b[i])<<8|uint16(b[i+1]))
	}
	return string(utf16.Decode(u))
}

// parseToUnicode reads bfchar and bfrange sections and the codespace
// ranges of a ToUnicode CMap.
func parseToUnicode(data []byte) (map[uint32]string, []int) {
	m := map[uint32]string{}
	lens := map[int]bool{}
	l := &pdfLexer{b: data}
	section := ""
	for ops := 0; ops < pdfMaxOps; ops++ {
		o, err := l.object(0)
		if err != nil {
			break
		}
		if op, ok := o.(pdfOp); ok {
			switch op {
			case "begincodespacerange", "beginbfchar", "beginbfrange":
				section = string(op)
			case "endcodespacerange", "endbfchar", "endbfrange":
				section = ""
			}
			continue
		}
		switch section {
		case "begincodespacerange":
			if b, ok := o.([]byte); ok && len(b) > 0 && len(b) <= 4 {
				lens[len(b)] = true
			}
		case "beginbfchar":
			src, ok := o.([]byte)
			if !ok || len(src) == 0 || len(src) > 4 {
				continue
			}
			dst, _ := l.object(0)
			if b, ok := dst.([]byte); ok {
				m[code(src)] = utf16be(b)
			}
		case "beginbfrange":
			lo, ok := o.([]byte)
			if !ok || len(lo) == 0 || len(lo) > 4 {
				continue
			}
			hiO, _ := l.object(0)
			dst, _ := l.object(1)
			hi, ok := hiO.([]byte)
			if !ok || len(hi) != len(lo) {
				continue
			}
			a, b := code(lo), code(hi)
			if b < a || b-a > 0xFFFF {
				continue
			}
			switch dv := dst.(type) {
			case []byte:
				base := []rune(utf16be(dv))
				if len(base) == 0 {
					continue
				}
				for c := a; c <= b; c++ {
					r := append([]rune(nil), base...)
					r[len(r)-1] += rune(c - a)
					m[c] = string(r)
				}
			case []any:
				for k, x := range dv {
					if s, ok := x.([]byte); ok && a+uint32(k) <= b {
						m[a+uint32(k)] = utf16be(s)
					}
				}
			}
		}
	}
	var out []int
	for k := 1; k <= 4; k++ {
		if lens[k] {
			out = append(out, k)
		}
	}
	return m, out
}

// ---------------------------------------------------------------- simple encodings

var winAnsiHigh = []rune("€\x00‚ƒ„…†‡ˆ‰Š‹Œ\x00Ž\x00\x00‘’“”•–—˜™š›œ\x00žŸ")

var macRomanHigh = []rune("ÄÅÇÉÑÖÜáàâäãåçéèêëíìîïñóòôöõúùûü†°¢£§•¶ß®©™´¨≠ÆØ∞±≤≥¥µ∂∑∏π∫ªºΩæø¿¡¬√ƒ≈∆«»… ÀÃÕŒœ–—“”‘’÷◊ÿŸ⁄€‹›ﬁﬂ‡·‚„‰ÂÊÁËÈÍÎÏÌÓÔÒÚÛÙıˆ˜¯˘˙˚¸˝˛ˇ")

func baseEncoding(name string) [256]rune {
	var t [256]rune
	for c := 0x20; c < 0x7F; c++ {
		t[c] = rune(c)
	}
	switch name {
	case "MacRomanEncoding":
		for i, r := range macRomanHigh {
			if 0x80+i < 256 {
				t[0x80+i] = r
			}
		}
	case "StandardEncoding":
		t[0x27], t[0x60] = '’', '‘'
	default: // WinAnsiEncoding, and fonts without an encoding
		for i, r := range winAnsiHigh {
			t[0x80+i] = r
		}
		for c := 0xA0; c < 0x100; c++ {
			t[c] = rune(c)
		}
	}
	return t
}

func simpleEncoding(d *pdfDoc, fd pdfDict) *[256]rune {
	base := "WinAnsiEncoding"
	var diffs []any
	switch e := d.resolve(fd[pdfName("Encoding")]).(type) {
	case pdfName:
		base = string(e)
	case pdfDict:
		if b, ok := d.resolve(e[pdfName("BaseEncoding")]).(pdfName); ok {
			base = string(b)
		}
		diffs, _ = d.resolve(e[pdfName("Differences")]).([]any)
	}
	t := baseEncoding(base)
	c := -1
	for _, x := range diffs {
		switch v := d.resolve(x).(type) {
		case float64:
			c = int(v)
		case pdfName:
			if c >= 0 && c < 256 {
				t[c] = glyphRune(string(v))
				c++
			}
		}
	}
	return &t
}

var glyphNames = map[string]rune{
	"space": ' ', "exclam": '!', "quotedbl": '"', "numbersign": '#', "dollar": '$', "percent": '%', "ampersand": '&',
	"quotesingle": '\'', "quoteright": '’', "quoteleft": '‘', "parenleft": '(', "parenright": ')', "asterisk": '*',
	"plus": '+', "comma": ',', "hyphen": '-', "minus": '−', "period": '.', "slash": '/', "colon": ':', "semicolon": ';',
	"less": '<', "equal": '=', "greater": '>', "question": '?', "at": '@', "bracketleft": '[', "backslash": '\\',
	"bracketright": ']', "asciicircum": '^', "underscore": '_', "grave": '`', "braceleft": '{', "bar": '|',
	"braceright": '}', "asciitilde": '~', "bullet": '•', "endash": '–', "emdash": '—', "quotedblleft": '“',
	"quotedblright": '”', "ellipsis": '…', "fi": 'ﬁ', "fl": 'ﬂ', "copyright": '©', "registered": '®', "trademark": '™',
	"degree": '°', "sterling": '£', "yen": '¥', "Euro": '€', "section": '§', "paragraph": '¶', "dagger": '†',
	"zero": '0', "one": '1', "two": '2', "three": '3', "four": '4', "five": '5', "six": '6', "seven": '7', "eight": '8', "nine": '9',
	"germandbls": 'ß', "AE": 'Æ', "ae": 'æ', "OE": 'Œ', "oe": 'œ', "Oslash": 'Ø', "oslash": 'ø', "dotlessi": 'ı',
}

var accents = map[string]string{"acute": "́", "grave": "̀", "circumflex": "̂", "dieresis": "̈",
	"tilde": "̃", "ring": "̊", "cedilla": "̧", "caron": "̌"}

// glyphRune maps a glyph name to its character (0 when unknown).
func glyphRune(name string) rune {
	if i := strings.IndexByte(name, '.'); i > 0 {
		name = name[:i] // a.sc, one.oldstyle
	}
	if r, ok := glyphNames[name]; ok {
		return r
	}
	if len(name) == 1 {
		return rune(name[0])
	}
	if h, ok := strings.CutPrefix(name, "uni"); ok && len(h) >= 4 {
		if v, err := strconv.ParseUint(h[:4], 16, 32); err == nil {
			return rune(v)
		}
	}
	if h, ok := strings.CutPrefix(name, "u"); ok && len(h) >= 4 && len(h) <= 6 {
		if v, err := strconv.ParseUint(h, 16, 32); err == nil && v <= utf8.MaxRune {
			return rune(v)
		}
	}
	// Latin letters with an accent: eacute, Adieresis, ...
	if len(name) > 1 {
		for a, comb := range accents {
			if strings.HasSuffix(name, a) && len(name) == len(a)+1 {
				s := []rune(string(name[0]) + comb)
				if c := composeLatin(s[0], s[1]); c != 0 {
					return c
				}
			}
		}
	}
	return 0
}

// composeLatin composes a Latin-1 letter with a combining accent.
func composeLatin(base, comb rune) rune {
	const letters = "AEIOUaeiou"
	table := map[rune]string{'́': "ÁÉÍÓÚáéíóú", '̀': "ÀÈÌÒÙàèìòù", '̂': "ÂÊÎÔÛâêîôû", '̈': "ÄËÏÖÜäëïöü"}
	if row, ok := table[comb]; ok {
		if i := strings.IndexRune(letters, base); i >= 0 {
			return []rune(row)[i]
		}
	}
	switch string([]rune{base, comb}) {
	case "Ñ":
		return 'Ñ'
	case "ñ":
		return 'ñ'
	case "Ç":
		return 'Ç'
	case "ç":
		return 'ç'
	case "Å":
		return 'Å'
	case "å":
		return 'å'
	}
	return 0
}

// ---------------------------------------------------------------- pages

type pdfPages struct {
	d       *pdfDoc
	out     strings.Builder
	ops     int
	fonts   map[any]*pdfFont
	unknown int // strings shown with fonts that cannot be decoded
	shown   int
}

func (t *pdfPages) newline() {
	s := t.out.String()
	if len(s) > 0 && s[len(s)-1] != '\n' {
		t.out.WriteByte('\n')
	}
}

func (t *pdfPages) space() {
	s := t.out.String()
	if len(s) > 0 && s[len(s)-1] != ' ' && s[len(s)-1] != '\n' {
		t.out.WriteByte(' ')
	}
}

// content interprets a content stream with its resources.
func (t *pdfPages) content(data []byte, res pdfDict, depth int) {
	fonts := t.d.dict(res[pdfName("Font")])
	xobjs := t.d.dict(res[pdfName("XObject")])
	var cur *pdfFont
	var stack []any
	lastY, haveY := 0.0, false
	l := &pdfLexer{b: data}
	for t.out.Len() < pdfMaxText {
		if t.ops++; t.ops > pdfMaxOps {
			return
		}
		o, err := l.object(0)
		if err != nil {
			return
		}
		op, ok := o.(pdfOp)
		if !ok {
			if len(stack) < 64 {
				stack = append(stack, o)
			}
			continue
		}
		args := stack
		stack = stack[:0]
		num := func(i int) float64 {
			if i < len(args) {
				f, _ := args[i].(float64)
				return f
			}
			return 0
		}
		show := func(s []byte) {
			t.shown++
			if cur == nil || !cur.known {
				t.unknown++
				return
			}
			cur.decode(s, &t.out)
		}
		switch op {
		case "BI": // an inline image: skip its data
			if k := bytes.Index(data[l.i:], []byte("EI")); k >= 0 {
				l.i += k + 2
			} else {
				return
			}
		case "BT":
			haveY = false
		case "ET":
			t.space()
		case "Tf":
			if len(args) > 0 {
				if name, ok := args[0].(pdfName); ok {
					ref := fonts[name]
					key := any(ref)
					if r, ok := ref.(pdfRef); ok {
						key = r
					} else {
						key = string(name) + "@" + strconv.Itoa(depth)
					}
					if f, ok := t.fonts[key]; ok {
						cur = f
					} else {
						cur = t.d.font(ref)
						t.fonts[key] = cur
					}
				}
			}
		case "Tj":
			if len(args) > 0 {
				if s, ok := args[len(args)-1].([]byte); ok {
					show(s)
				}
			}
		case "'", "\"":
			t.newline()
			if len(args) > 0 {
				if s, ok := args[len(args)-1].([]byte); ok {
					show(s)
				}
			}
		case "TJ":
			if len(args) > 0 {
				if a, ok := args[0].([]any); ok {
					for _, x := range a {
						switch v := x.(type) {
						case []byte:
							show(v)
						case float64:
							if v < -250 {
								t.space()
							}
						}
					}
				}
			}
		case "Td", "TD":
			if num(1) != 0 {
				t.newline()
			} else if num(0) != 0 {
				t.space()
			}
		case "T*":
			t.newline()
		case "Tm":
			y := num(5)
			if haveY && math.Abs(y-lastY) > 0.1 {
				t.newline()
			} else if haveY {
				t.space()
			}
			lastY, haveY = y, true
		case "Do":
			if depth >= pdfMaxForms || len(args) == 0 {
				continue
			}
			name, _ := args[0].(pdfName)
			if st, ok := t.d.resolve(xobjs[name]).(*pdfStream); ok && st.d[pdfName("Subtype")] == pdfName("Form") {
				if data, err := t.d.decode(st); err == nil {
					r := t.d.dict(st.d[pdfName("Resources")])
					if r == nil {
						r = res
					}
					t.content(data, r, depth+1)
					t.newline()
				}
			}
		}
	}
}

// pages walks the page tree; inherited resources pass down.
func (t *pdfPages) pages(o any, res pdfDict, depth int, seen map[any]bool) {
	if depth > pdfMaxDepth || t.out.Len() >= pdfMaxText {
		return
	}
	if r, ok := o.(pdfRef); ok {
		if seen[r] {
			return
		}
		seen[r] = true
	}
	node := t.d.dict(o)
	if node == nil {
		return
	}
	if r := t.d.dict(node[pdfName("Resources")]); r != nil {
		res = r
	}
	if kids, ok := t.d.resolve(node[pdfName("Kids")]).([]any); ok {
		for _, k := range kids {
			t.pages(k, res, depth+1, seen)
		}
		return
	}
	var data []byte
	switch c := t.d.resolve(node[pdfName("Contents")]).(type) {
	case *pdfStream:
		data, _ = t.d.decode(c)
	case []any:
		for _, x := range c {
			if st, ok := t.d.resolve(x).(*pdfStream); ok {
				if b, err := t.d.decode(st); err == nil {
					data = append(append(data, b...), '\n')
				}
			}
		}
	}
	if data != nil {
		t.content(data, res, 0)
		t.newline()
		t.out.WriteByte('\n')
	}
}

// pdfString decodes a text string (UTF-16BE with a BOM, UTF-8 with a BOM,
// or PDFDocEncoding, read as Latin-1).
func pdfString(b []byte) string {
	switch {
	case bytes.HasPrefix(b, []byte{0xFE, 0xFF}):
		return utf16be(b[2:])
	case bytes.HasPrefix(b, []byte{0xEF, 0xBB, 0xBF}):
		return string(b[3:])
	}
	r := make([]rune, len(b))
	for i, c := range b {
		r[i] = rune(c)
	}
	return string(r)
}

// pdfText extracts the text of a PDF document.
func pdfText(body []byte) ([]Text, error) {
	d, err := openPDF(body)
	if err != nil {
		return nil, err
	}
	if d.trailer[pdfName("Encrypt")] != nil {
		return nil, &SkipError{reasonEncrypted}
	}
	var out []Text
	if info := d.dict(d.trailer[pdfName("Info")]); info != nil {
		if s, ok := d.resolve(info[pdfName("Title")]).([]byte); ok {
			if t := strings.TrimSpace(pdfString(s)); t != "" {
				out = append(out, Text{Title, t})
			}
		}
		if s, ok := d.resolve(info[pdfName("Subject")]).([]byte); ok {
			if t := strings.TrimSpace(pdfString(s)); t != "" {
				out = append(out, Text{Description, t})
			}
		}
	}
	root := d.dict(d.trailer[pdfName("Root")])
	if root == nil {
		// No usable trailer: find the catalog.
		for n := range d.offsets {
			if dd := d.dict(pdfRef{n, 0}); dd != nil && dd[pdfName("Type")] == pdfName("Catalog") {
				root = dd
				break
			}
		}
	}
	if root == nil {
		return nil, errPDF
	}
	t := &pdfPages{d: d, fonts: map[any]*pdfFont{}}
	t.pages(root[pdfName("Pages")], nil, 0, map[any]bool{})
	body2 := strings.ToValidUTF8(t.out.String(), " ")
	if strings.TrimSpace(body2) != "" {
		out = append(out, Text{Body, body2})
	} else if t.shown > 0 && t.unknown == t.shown {
		return nil, &SkipError{ReasonNoFont}
	}
	return out, nil
}
