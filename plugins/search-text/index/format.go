// SPDX-License-Identifier: MIT OR Apache-2.0

package index

import (
	"bufio"
	"bytes"
	"compress/flate"
	"container/list"
	"crypto/cipher"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"hash/fnv"
	"io"
	"os"
	"sort"
	"sync"
	"sync/atomic"

	"github.com/paps-jp/pinion/plugins/search-text/extract"
	"github.com/paps-jp/pinion/plugins/search-text/ngram"
)

// A segment file (.ngp, format version 4; versions 1 to 3 are read too):
//
//	header   "PNGP" uint32(version) uint64(0), or the 8-byte salt of an
//	         encrypted segment (crypt.go: every part and the footer are
//	         then sealed with AES-GCM)
//	texts    (version 2) the extracted text of the documents, about
//	         textBlockSize per deflated block: per document uvarint(number
//	         of fields), then byte(field) uvarint(length) UTF-8 ...
//	chunks   document table, DocChunk documents per deflated chunk; version
//	         2 adds the text's block (1-based, 0 for none), offset, length
//	         and whether it was cut, and the extractor version; version 3
//	         the document of a bundle (key, group, time, line, attributes).
//	         Version 4 adds a byte, 1 when the tokens were imported (.ngt).
//	         The entries of one object are next to each other.
//	groups   token directory, GroupTokens tokens per deflated group:
//	         uvarint(token - previous token) uvarint(rows) ...
//	blocks   rows, BlockRows per deflated block, sorted by token then
//	         document; columns: zigzag varint document deltas, field
//	         bytes, uvarint counts
//	footer   the metadata of every chunk, group and block (offsets,
//	         lengths, CRC-32C, first token and document of a block)
//	trailer  uint64(footer offset) uint32(footer length) uint32(CRC) "PNGPEND1"
//
// Groups and blocks are interleaved as they are written. Every part is
// checked with its CRC when it is read; a mismatch is ErrCorrupt.

const (
	headerMagic   = "PNGP"
	trailerMagic  = "PNGPEND1"
	formatVersion = 4
	// textBlockSize is the raw size a text block is filled to.
	textBlockSize = 256 << 10
	// MaxStoredText bounds the text kept of one document; a longer text is
	// cut (matches after the cut cannot be checked).
	MaxStoredText = 1 << 20
	trailerLen    = 24
	// BlockRows is the number of rows in a block.
	BlockRows = 65536
	// GroupTokens is the number of tokens in a group of the directory.
	GroupTokens = 4096
	// DocChunk is the number of documents in a chunk of the table.
	DocChunk = 4096
	// flateLevel trades size for speed.
	flateLevel = 5
)

// ErrCorrupt reports a damaged or unreadable segment.
var ErrCorrupt = errors.New("search-text: damaged index segment")

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

// DocKind is what a document entry records.
type DocKind uint8

// Kinds of document entries.
const (
	KindDoc     DocKind = iota // indexed contents
	KindRemoved                // the object is gone
	KindSkipped                // not indexed (Reason)
)

// Doc is an entry of a segment's document table.
type Doc struct {
	Key, VersionID, ETag string
	Modified, Size       int64
	Kind                 DocKind
	Reason               string
	// The stored text (format version 2): TextBlock is 1-based, 0 when the
	// document has none; TextCut when it was cut at MaxStoredText.
	TextBlock, TextOff, TextLen uint32
	TextCut                     bool
	// Extractor is the version of the extractors that made the entry (1
	// for format version 1).
	Extractor uint32
	// A document of a bundle (format version 3): its key, group, time
	// (Unix nanoseconds, 0 when unknown), line (1-based) and attributes (a
	// JSON object). Line is 0 for an object that is one document.
	DocKey, Group, Attrs string
	Time                 int64
	Line                 uint32
	// Imported: the tokens were made elsewhere (.ngt; format version 4).
	Imported bool

	rec []byte // the text record to write (build)
}

// Row is one token of one document.
type Row struct {
	Tok   ngram.Token
	Doc   uint32
	Field uint8 // the heaviest field the token appears in
	Count uint16
}

type chunkMeta struct {
	off      int64
	len, crc uint32
	n        uint32
}

type groupMeta struct {
	first    uint64
	off      int64
	len, crc uint32
	n        uint32
	rowStart uint64
}

type blockMeta struct {
	off      int64
	len, crc uint32
	firstTok uint64
	firstDoc uint32
	n        uint32
}

// ---------------------------------------------------------------- writing

type writer struct {
	f   *os.File
	bw  *bufio.Writer
	off int64
	fw  *flate.Writer
	buf bytes.Buffer
	// aead seals the parts of an encrypted segment.
	aead cipher.AEAD

	chunks []chunkMeta
	groups []groupMeta
	blocks []blockMeta
	texts  []chunkMeta
	tbuf   []byte // the text block being filled
	ndocs  uint32
	rows   uint64
	ntoks  uint64

	// The block being filled.
	bdocs    []uint32
	bfields  []uint8
	bcounts  []uint16
	bFirstT  uint64
	prevTok  uint64
	haveTok  bool
	tokRows  uint64
	tokStart uint64
	// The group being filled.
	gtoks  []uint64
	grows  []uint64
	gStart uint64
}

// newWriter starts a segment file; with a key it is encrypted.
func newWriter(path string, key []byte) (*writer, error) {
	if err := checkKey(key); err != nil {
		return nil, err
	}
	var h [16]byte
	copy(h[:], headerMagic)
	binary.LittleEndian.PutUint32(h[4:], formatVersion)
	var aead cipher.AEAD
	if len(key) > 0 {
		salt := newSalt()
		copy(h[8:], salt[:])
		var err error
		if aead, err = segmentAEAD(key, salt[:]); err != nil {
			return nil, err
		}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	fw, _ := flate.NewWriter(io.Discard, flateLevel)
	w := &writer{f: f, bw: bufio.NewWriterSize(f, 1<<20), fw: fw, aead: aead}
	if err := w.write(h[:]); err != nil {
		f.Close()
		return nil, err
	}
	return w, nil
}

func (w *writer) write(b []byte) error {
	n, err := w.bw.Write(b)
	w.off += int64(n)
	return err
}

// part deflates raw (and seals it in an encrypted segment) and writes it;
// it returns offset, length and CRC.
func (w *writer) part(raw []byte) (int64, uint32, uint32, error) {
	w.buf.Reset()
	w.fw.Reset(&w.buf)
	if _, err := w.fw.Write(raw); err != nil {
		return 0, 0, 0, err
	}
	if err := w.fw.Close(); err != nil {
		return 0, 0, 0, err
	}
	off := w.off
	b := w.buf.Bytes()
	if w.aead != nil {
		b = w.aead.Seal(nil, partNonce(off), b, nil)
	}
	return off, uint32(len(b)), crc32.Checksum(b, castagnoli), w.write(b)
}

func putString(b []byte, s string) []byte {
	b = binary.AppendUvarint(b, uint64(len(s)))
	return append(b, s...)
}

// text stores a document's text record; call it before docs.
func (w *writer) text(d *Doc, rec []byte, cut bool) error {
	if len(w.tbuf) > 0 && len(w.tbuf)+len(rec) > textBlockSize {
		if err := w.flushText(); err != nil {
			return err
		}
	}
	d.TextBlock, d.TextOff, d.TextLen, d.TextCut = uint32(len(w.texts)+1), uint32(len(w.tbuf)), uint32(len(rec)), cut
	w.tbuf = append(w.tbuf, rec...)
	return nil
}

func (w *writer) flushText() error {
	if len(w.tbuf) == 0 {
		return nil
	}
	off, l, c, err := w.part(w.tbuf)
	if err != nil {
		return err
	}
	w.texts = append(w.texts, chunkMeta{off, l, c, 0})
	w.tbuf = w.tbuf[:0]
	return nil
}

// docs writes the document table; call it once, after the texts and
// before the rows.
func (w *writer) docs(ds []Doc) error {
	if err := w.flushText(); err != nil {
		return err
	}
	for i := 0; i < len(ds); i += DocChunk {
		if err := w.docChunk(ds[i:min(i+DocChunk, len(ds))]); err != nil {
			return err
		}
	}
	return nil
}

// docChunk writes a chunk of the document table: DocChunk documents, fewer
// only for the last chunk. Text blocks and chunks may come in any order.
func (w *writer) docChunk(ds []Doc) error {
	raw := make([]byte, 0, 64*len(ds))
	for _, d := range ds {
		raw = append(raw, byte(d.Kind))
		raw = putString(raw, d.Key)
		raw = putString(raw, d.VersionID)
		raw = putString(raw, d.ETag)
		raw = binary.AppendVarint(raw, d.Modified)
		raw = binary.AppendVarint(raw, d.Size)
		raw = putString(raw, d.Reason)
		raw = binary.AppendUvarint(raw, uint64(d.TextBlock))
		raw = binary.AppendUvarint(raw, uint64(d.TextOff))
		raw = binary.AppendUvarint(raw, uint64(d.TextLen))
		if d.TextCut {
			raw = append(raw, 1)
		} else {
			raw = append(raw, 0)
		}
		raw = binary.AppendUvarint(raw, uint64(d.Extractor))
		raw = putString(raw, d.DocKey)
		raw = putString(raw, d.Group)
		raw = binary.AppendVarint(raw, d.Time)
		raw = binary.AppendUvarint(raw, uint64(d.Line))
		raw = putString(raw, d.Attrs)
		raw = append(raw, b2u8(d.Imported))
	}
	off, l, c, err := w.part(raw)
	if err != nil {
		return err
	}
	w.chunks = append(w.chunks, chunkMeta{off, l, c, uint32(len(ds))})
	w.ndocs += uint32(len(ds))
	return nil
}

// add appends a row; rows must come sorted by token, then document.
func (w *writer) add(r Row) error {
	t := uint64(r.Tok)
	if !w.haveTok || t != w.prevTok {
		if w.haveTok {
			if err := w.endToken(); err != nil {
				return err
			}
		}
		w.prevTok, w.haveTok, w.tokRows, w.tokStart = t, true, 0, w.rows
	}
	if len(w.bdocs) == 0 {
		w.bFirstT = t
	}
	w.bdocs = append(w.bdocs, r.Doc)
	w.bfields = append(w.bfields, r.Field)
	w.bcounts = append(w.bcounts, r.Count)
	w.tokRows++
	w.rows++
	if len(w.bdocs) == BlockRows {
		return w.flushBlock()
	}
	return nil
}

func (w *writer) endToken() error {
	if len(w.gtoks) == 0 {
		w.gStart = w.tokStart
	}
	w.gtoks = append(w.gtoks, w.prevTok)
	w.grows = append(w.grows, w.tokRows)
	w.ntoks++
	if len(w.gtoks) == GroupTokens {
		return w.flushGroup()
	}
	return nil
}

func (w *writer) flushGroup() error {
	if len(w.gtoks) == 0 {
		return nil
	}
	var raw []byte
	prev := uint64(0)
	for i, t := range w.gtoks {
		raw = binary.AppendUvarint(raw, t-prev)
		raw = binary.AppendUvarint(raw, w.grows[i])
		prev = t
	}
	off, l, c, err := w.part(raw)
	if err != nil {
		return err
	}
	w.groups = append(w.groups, groupMeta{first: w.gtoks[0], off: off, len: l, crc: c, n: uint32(len(w.gtoks)), rowStart: w.gStart})
	w.gtoks, w.grows = w.gtoks[:0], w.grows[:0]
	return nil
}

func (w *writer) flushBlock() error {
	if len(w.bdocs) == 0 {
		return nil
	}
	raw := make([]byte, 0, len(w.bdocs)*4)
	prev := int64(0)
	for _, d := range w.bdocs {
		raw = binary.AppendVarint(raw, int64(d)-prev)
		prev = int64(d)
	}
	raw = append(raw, w.bfields...)
	for _, c := range w.bcounts {
		raw = binary.AppendUvarint(raw, uint64(c))
	}
	off, l, c, err := w.part(raw)
	if err != nil {
		return err
	}
	w.blocks = append(w.blocks, blockMeta{off: off, len: l, crc: c, firstTok: w.bFirstT, firstDoc: w.bdocs[0], n: uint32(len(w.bdocs))})
	w.bdocs, w.bfields, w.bcounts = w.bdocs[:0], w.bfields[:0], w.bcounts[:0]
	return nil
}

// finish writes the footer, syncs and closes the file.
func (w *writer) finish() error {
	err := func() error {
		if w.haveTok {
			if err := w.endToken(); err != nil {
				return err
			}
		}
		if err := w.flushBlock(); err != nil {
			return err
		}
		if err := w.flushGroup(); err != nil {
			return err
		}
		var ft []byte
		u := func(v uint64) { ft = binary.AppendUvarint(ft, v) }
		u(formatVersion)
		u(uint64(w.ndocs))
		u(w.ntoks)
		u(w.rows)
		u(uint64(len(w.chunks)))
		for _, c := range w.chunks {
			u(uint64(c.off))
			u(uint64(c.len))
			u(uint64(c.crc))
			u(uint64(c.n))
		}
		u(uint64(len(w.groups)))
		for _, g := range w.groups {
			u(g.first)
			u(uint64(g.off))
			u(uint64(g.len))
			u(uint64(g.crc))
			u(uint64(g.n))
			u(g.rowStart)
		}
		u(uint64(len(w.blocks)))
		for _, b := range w.blocks {
			u(uint64(b.off))
			u(uint64(b.len))
			u(uint64(b.crc))
			u(b.firstTok)
			u(uint64(b.firstDoc))
			u(uint64(b.n))
		}
		u(uint64(len(w.texts)))
		for _, c := range w.texts {
			u(uint64(c.off))
			u(uint64(c.len))
			u(uint64(c.crc))
		}
		off := w.off
		if w.aead != nil {
			ft = w.aead.Seal(nil, partNonce(off), ft, nil)
		}
		if err := w.write(ft); err != nil {
			return err
		}
		var tr [trailerLen]byte
		binary.LittleEndian.PutUint64(tr[0:], uint64(off))
		binary.LittleEndian.PutUint32(tr[8:], uint32(len(ft)))
		binary.LittleEndian.PutUint32(tr[12:], crc32.Checksum(ft, castagnoli))
		copy(tr[16:], trailerMagic)
		if err := w.write(tr[:]); err != nil {
			return err
		}
		if err := w.bw.Flush(); err != nil {
			return err
		}
		return w.f.Sync()
	}()
	if cerr := w.f.Close(); err == nil {
		err = cerr
	}
	return err
}

func (w *writer) abort() {
	name := w.f.Name()
	w.f.Close()
	os.Remove(name)
}

// writeSegment writes docs and their sorted rows to path (encrypted with
// a key).
func writeSegment(path string, docs []Doc, rows []Row, key []byte) error {
	w, err := newWriter(path, key)
	if err != nil {
		return err
	}
	for i := range docs {
		if docs[i].rec != nil {
			if err := w.text(&docs[i], docs[i].rec, docs[i].TextCut); err != nil {
				w.abort()
				return err
			}
		}
	}
	if err := w.docs(docs); err != nil {
		w.abort()
		return err
	}
	for _, r := range rows {
		if err := w.add(r); err != nil {
			w.abort()
			return err
		}
	}
	return w.finish()
}

// ---------------------------------------------------------------- reading

// segment is an open segment file.
type segment struct {
	path   string
	f      io.ReaderAt
	closer io.Closer
	closed atomic.Bool
	// readers counts searches that read the segment outside the bucket's
	// lock; a segment a merge replaced is dropped when the last one ends.
	readers  atomic.Int32
	retired  atomic.Bool
	dropOnce sync.Once
	size     int64
	// The document table stays on disk (chunks, read through docCache);
	// memory holds its objects and a few columns per document.
	ndocs  uint32
	chunks []chunkMeta
	// liveDocs counts the entries the bucket's live map points at (b.mu).
	liveDocs int64
	objs     []docObject
	docObj   []uint32 // the object of each document
	when     []int64  // a document's time, else its object's modification time
	docGroup []uint32 // a document's group, an index into groupNames
	idHash   []uint64 // the hash of a document's key (docID), for dedupe
	// groupNames are the groups of the documents, each once.
	groupNames []string
	// imported: some documents have imported tokens (.ngt).
	imported bool
	groups   []groupMeta
	blocks   []blockMeta
	texts    []chunkMeta
	nrows    uint64
	version  uint32
	// checks remembers checks against the text, by document and term: a
	// segment never changes, so neither do they (pages of a search check
	// the same documents again, while the index changes around them).
	checkMu sync.Mutex
	checks  map[checkID]checkMemo
	// aead opens the parts of an encrypted segment.
	aead cipher.AEAD
}

func corrupt(path, what string) error {
	return fmt.Errorf("%w: %s: %s", ErrCorrupt, path, what)
}

// openSegment opens a segment file; an encrypted one needs its key, and
// with a key a plain one is refused.
func openSegment(path string, key []byte) (*segment, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	s, err := readSegment(path, f, st.Size(), key)
	if err != nil {
		f.Close()
		return nil, err
	}
	s.closer = f
	return s, nil
}

func readSegment(path string, f io.ReaderAt, size int64, key []byte) (*segment, error) {
	if size < 16+trailerLen {
		return nil, corrupt(path, "too short")
	}
	var h [16]byte
	if _, err := f.ReadAt(h[:], 0); err != nil {
		return nil, err
	}
	if string(h[:4]) != headerMagic {
		return nil, corrupt(path, "not a segment")
	}
	version := binary.LittleEndian.Uint32(h[4:])
	if version < 1 || version > formatVersion {
		return nil, corrupt(path, fmt.Sprintf("format version %d (this release reads 1 to %d)", version, formatVersion))
	}
	var aead cipher.AEAD
	switch salt := h[8:16]; {
	case binary.LittleEndian.Uint64(salt) == 0:
		if len(key) > 0 {
			return nil, corrupt(path, "not encrypted")
		}
	case len(key) == 0:
		return nil, corrupt(path, "encrypted, and no key was given")
	default:
		var err error
		if aead, err = segmentAEAD(key, salt); err != nil {
			return nil, err
		}
	}
	var tr [trailerLen]byte
	if _, err := f.ReadAt(tr[:], size-trailerLen); err != nil {
		return nil, err
	}
	if string(tr[16:]) != trailerMagic {
		return nil, corrupt(path, "no trailer (incomplete file)")
	}
	foff, flen := int64(binary.LittleEndian.Uint64(tr[0:])), int64(binary.LittleEndian.Uint32(tr[8:]))
	if foff < 16 || foff+flen > size-trailerLen {
		return nil, corrupt(path, "bad footer position")
	}
	ft := make([]byte, flen)
	if _, err := f.ReadAt(ft, foff); err != nil {
		return nil, err
	}
	if crc32.Checksum(ft, castagnoli) != binary.LittleEndian.Uint32(tr[12:]) {
		return nil, corrupt(path, "footer checksum")
	}
	if aead != nil {
		var err error
		if ft, err = aead.Open(ft[:0], partNonce(foff), ft, nil); err != nil {
			return nil, corrupt(path, "footer does not open with the key")
		}
	}
	s := &segment{path: path, f: f, size: size, version: version, aead: aead}
	bad := false
	u := func() uint64 {
		v, n := binary.Uvarint(ft)
		if n <= 0 {
			bad = true
			return 0
		}
		ft = ft[n:]
		return v
	}
	if u() != uint64(version) {
		return nil, corrupt(path, "footer version")
	}
	ndocs := u()
	u() // tokens
	s.nrows = u()
	nc := u()
	if bad || nc > uint64(len(ft)) {
		return nil, corrupt(path, "footer")
	}
	chunks := make([]chunkMeta, nc)
	for i := range chunks {
		chunks[i] = chunkMeta{int64(u()), uint32(u()), uint32(u()), uint32(u())}
	}
	ng := u()
	if bad || ng > uint64(len(ft)) {
		return nil, corrupt(path, "footer")
	}
	s.groups = make([]groupMeta, ng)
	for i := range s.groups {
		s.groups[i] = groupMeta{first: u(), off: int64(u()), len: uint32(u()), crc: uint32(u()), n: uint32(u()), rowStart: u()}
	}
	nb := u()
	if bad || nb > uint64(len(ft)) {
		return nil, corrupt(path, "footer")
	}
	s.blocks = make([]blockMeta, nb)
	for i := range s.blocks {
		s.blocks[i] = blockMeta{off: int64(u()), len: uint32(u()), crc: uint32(u()), firstTok: u(), firstDoc: uint32(u()), n: uint32(u())}
	}
	if version >= 2 {
		nt := u()
		if bad || nt > uint64(len(ft)) {
			return nil, corrupt(path, "footer")
		}
		s.texts = make([]chunkMeta, nt)
		for i := range s.texts {
			s.texts[i] = chunkMeta{off: int64(u()), len: uint32(u()), crc: uint32(u())}
		}
		for _, c := range s.texts {
			if c.off < 16 || c.off+int64(c.len) > foff {
				return nil, corrupt(path, "text table")
			}
		}
	}
	if bad {
		return nil, corrupt(path, "footer")
	}
	for i, b := range s.blocks {
		if b.off < 16 || b.off+int64(b.len) > foff || (i < len(s.blocks)-1 && b.n != BlockRows) || b.n > BlockRows {
			return nil, corrupt(path, "block table")
		}
	}
	if uint64(len(s.blocks)) != (s.nrows+BlockRows-1)/BlockRows {
		return nil, corrupt(path, "row count")
	}
	for _, g := range s.groups {
		if g.off < 16 || g.off+int64(g.len) > foff || g.rowStart > s.nrows {
			return nil, corrupt(path, "token directory")
		}
	}
	if ndocs > 1<<32-1 {
		return nil, corrupt(path, "document count")
	}
	s.ndocs, s.chunks = uint32(ndocs), chunks
	s.docObj = make([]uint32, 0, ndocs)
	s.when = make([]int64, 0, ndocs)
	s.docGroup = make([]uint32, 0, ndocs)
	s.idHash = make([]uint64, 0, ndocs)
	groupIDs := map[string]uint32{}
	for i, c := range chunks {
		// Every chunk but the last holds DocChunk documents, so that a
		// document's chunk is its number / DocChunk.
		if c.off < 16 || c.off+int64(c.len) > foff || c.n == 0 || (i < len(chunks)-1 && c.n != DocChunk) || c.n > DocChunk {
			return nil, corrupt(path, "document table")
		}
		ds, err := s.decodeChunk(i)
		if err != nil {
			return nil, err
		}
		for k := range ds {
			d := &ds[k]
			if n := len(s.objs); n == 0 || s.objs[n-1].key != d.Key {
				s.objs = append(s.objs, docObject{key: d.Key, first: uint32(len(s.docObj)), kind: d.Kind, reason: d.Reason,
					extractor: d.Extractor, bundle: d.DocKey != "", imported: d.Imported})
				s.imported = s.imported || d.Imported
			} else if s.objs[n-1].kind != d.Kind {
				return nil, corrupt(path, "document table")
			}
			o := &s.objs[len(s.objs)-1]
			o.n++
			g, ok := groupIDs[d.Group]
			if !ok {
				g = uint32(len(s.groupNames))
				groupIDs[d.Group] = g
				s.groupNames = append(s.groupNames, d.Group)
			}
			when := d.Time
			if when == 0 {
				when = d.Modified
			}
			s.docObj = append(s.docObj, uint32(len(s.objs)-1))
			s.when = append(s.when, when)
			s.docGroup = append(s.docGroup, g)
			s.idHash = append(s.idHash, docID(d.DocKey, d.Key))
		}
	}
	if uint64(len(s.docObj)) != ndocs {
		return nil, corrupt(path, "document count")
	}
	return s, nil
}

// docObject is an object of a segment: its entries are the documents
// first to first+n-1, of one kind.
type docObject struct {
	key       string
	first, n  uint32
	kind      DocKind
	reason    string // KindSkipped
	extractor uint32
	bundle    bool // documents of a bundle
	imported  bool // tokens made elsewhere (.ngt)
}

// object returns the object of document d.
func (s *segment) object(d uint32) *docObject { return &s.objs[s.docObj[d]] }

// docID is the hash of a document's identity for dedupe: its key, or for
// an object that is one document the object's key.
func docID(docKey, objKey string) uint64 {
	h := fnv.New64a()
	if docKey == "" {
		h.Write([]byte{0})
		h.Write([]byte(objKey))
	} else {
		h.Write([]byte(docKey))
	}
	return h.Sum64()
}

// decodeChunk reads and decodes chunk i of the document table.
func (s *segment) decodeChunk(i int) ([]Doc, error) {
	c := s.chunks[i]
	raw, err := s.readPart(c.off, c.len, c.crc)
	if err != nil {
		return nil, err
	}
	ds := make([]Doc, c.n)
	for k := range ds {
		if raw, err = decodeDoc(raw, &ds[k], s.version); err != nil || ds[k].TextBlock > uint32(len(s.texts)) {
			return nil, corrupt(s.path, "document table")
		}
	}
	return ds, nil
}

// entry returns document d of the table, read through docCache; the
// caller must not change it.
func (s *segment) entry(d uint32) (*Doc, error) {
	if d >= s.ndocs {
		return nil, corrupt(s.path, "document number")
	}
	i := int(d / DocChunk)
	var ds []Doc
	if v, ok := docCache.get(cacheKey{s, i}); ok {
		ds = v.([]Doc)
	} else {
		var err error
		if ds, err = s.decodeChunk(i); err != nil {
			return nil, err
		}
		size := 0
		for k := range ds {
			e := &ds[k]
			size += 160 + len(e.Key) + len(e.VersionID) + len(e.ETag) + len(e.Reason) + len(e.DocKey) + len(e.Group) + len(e.Attrs)
		}
		docCache.put(cacheKey{s, i}, ds, size)
	}
	return &ds[d%DocChunk], nil
}

func getString(b []byte) (string, []byte, error) {
	l, n := binary.Uvarint(b)
	if n <= 0 || uint64(len(b)-n) < l {
		return "", nil, io.ErrUnexpectedEOF
	}
	return string(b[n : n+int(l)]), b[n+int(l):], nil
}

func decodeDoc(b []byte, d *Doc, version uint32) ([]byte, error) {
	if len(b) == 0 {
		return nil, io.ErrUnexpectedEOF
	}
	d.Kind = DocKind(b[0])
	if d.Kind > KindSkipped {
		return nil, io.ErrUnexpectedEOF
	}
	b = b[1:]
	var err error
	if d.Key, b, err = getString(b); err != nil {
		return nil, err
	}
	if d.VersionID, b, err = getString(b); err != nil {
		return nil, err
	}
	if d.ETag, b, err = getString(b); err != nil {
		return nil, err
	}
	var n int
	if d.Modified, n = binary.Varint(b); n <= 0 {
		return nil, io.ErrUnexpectedEOF
	}
	b = b[n:]
	if d.Size, n = binary.Varint(b); n <= 0 {
		return nil, io.ErrUnexpectedEOF
	}
	b = b[n:]
	if d.Reason, b, err = getString(b); err != nil || version < 2 {
		d.Extractor = 1
		return b, err
	}
	var v [3]uint64
	for i := range v {
		if v[i], n = binary.Uvarint(b); n <= 0 || v[i] > 1<<32-1 {
			return nil, io.ErrUnexpectedEOF
		}
		b = b[n:]
	}
	if len(b) == 0 || b[0] > 1 {
		return nil, io.ErrUnexpectedEOF
	}
	d.TextBlock, d.TextOff, d.TextLen, d.TextCut = uint32(v[0]), uint32(v[1]), uint32(v[2]), b[0] == 1
	b = b[1:]
	x, n := binary.Uvarint(b)
	if n <= 0 || x > 1<<32-1 {
		return nil, io.ErrUnexpectedEOF
	}
	d.Extractor = uint32(x)
	b = b[n:]
	if version < 3 {
		return b, nil
	}
	if d.DocKey, b, err = getString(b); err != nil {
		return nil, err
	}
	if d.Group, b, err = getString(b); err != nil {
		return nil, err
	}
	if d.Time, n = binary.Varint(b); n <= 0 {
		return nil, io.ErrUnexpectedEOF
	}
	b = b[n:]
	line, n := binary.Uvarint(b)
	if n <= 0 || line > 1<<32-1 {
		return nil, io.ErrUnexpectedEOF
	}
	d.Line = uint32(line)
	if d.Attrs, b, err = getString(b[n:]); err != nil || version < 4 {
		return b, err
	}
	if len(b) == 0 || b[0] > 1 {
		return nil, io.ErrUnexpectedEOF
	}
	d.Imported = b[0] == 1
	return b[1:], nil
}

// encodeTexts encodes a document's text record.
func encodeTexts(ts []extract.Text) []byte {
	var b []byte
	b = binary.AppendUvarint(b, uint64(len(ts)))
	for _, t := range ts {
		b = append(b, byte(t.Field))
		b = putString(b, t.S)
	}
	return b
}

func decodeTexts(b []byte) ([]extract.Text, error) {
	n, k := binary.Uvarint(b)
	if k <= 0 || n > uint64(len(b)) {
		return nil, io.ErrUnexpectedEOF
	}
	b = b[k:]
	out := make([]extract.Text, 0, n)
	for i := uint64(0); i < n; i++ {
		if len(b) == 0 || b[0] >= byte(extract.NumFields) {
			return nil, io.ErrUnexpectedEOF
		}
		f := extract.Field(b[0])
		s, rest, err := getString(b[1:])
		if err != nil {
			return nil, err
		}
		out = append(out, extract.Text{Field: f, S: s})
		b = rest
	}
	return out, nil
}

// textRecord returns the raw text record of document d (nil when it has
// none) and whether it was cut.
func (s *segment) textRecord(d uint32) ([]byte, bool, error) {
	e, err := s.entry(d)
	if err != nil {
		return nil, false, err
	}
	if e.TextBlock == 0 {
		return nil, false, nil
	}
	i := int(e.TextBlock - 1)
	var raw []byte
	if v, ok := textCache.get(cacheKey{s, i}); ok {
		raw = v.([]byte)
	} else {
		c := s.texts[i]
		var err error
		if raw, err = s.readPart(c.off, c.len, c.crc); err != nil {
			return nil, false, err
		}
		textCache.put(cacheKey{s, i}, raw, len(raw))
	}
	end := uint64(e.TextOff) + uint64(e.TextLen)
	if end > uint64(len(raw)) {
		return nil, false, corrupt(s.path, "text range")
	}
	return raw[e.TextOff:end], e.TextCut, nil
}

// text returns the stored text of document d (nil when it has none) and
// whether it was cut.
func (s *segment) text(d uint32) ([]extract.Text, bool, error) {
	rec, cut, err := s.textRecord(d)
	if err != nil || rec == nil {
		return nil, cut, err
	}
	ts, err := decodeTexts(rec)
	if err != nil {
		return nil, false, corrupt(s.path, "text record")
	}
	return ts, cut, nil
}

// maxPart bounds the inflated size of one part (a block is at most
// 65,536 rows of 10 + 1 + 3 bytes).
const maxPart = 64 << 20

func (s *segment) readPart(off int64, l, crc uint32) ([]byte, error) {
	b := make([]byte, l)
	if _, err := s.f.ReadAt(b, off); err != nil {
		if s.closed.Load() {
			return nil, errClosed // replaced by a merge or dropped: not damage
		}
		return nil, corrupt(s.path, "short read")
	}
	if crc32.Checksum(b, castagnoli) != crc {
		return nil, corrupt(s.path, "checksum")
	}
	if s.aead != nil {
		var err error
		if b, err = s.aead.Open(b[:0], partNonce(off), b, nil); err != nil {
			return nil, corrupt(s.path, "part does not open with the key")
		}
	}
	r := flate.NewReader(bytes.NewReader(b))
	defer r.Close()
	out, err := io.ReadAll(io.LimitReader(r, maxPart+1))
	if err != nil || len(out) > maxPart {
		return nil, corrupt(s.path, "deflate")
	}
	return out, nil
}

// errClosed reports a read of a segment that was closed meanwhile.
var errClosed = errors.New("search-text: the index segment was closed")

// hold marks a search that reads the segment outside the bucket's lock
// (taken under the lock, while the segment is listed); release ends it.
func (s *segment) hold() { s.readers.Add(1) }

func (s *segment) release() {
	if s.readers.Add(-1) == 0 && s.retired.Load() {
		s.dropOnce.Do(s.drop)
	}
}

// retire is called when a merge replaced the segment (under the bucket's
// lock, after it left the list): it is closed and deleted now, or when the
// last search reading it is done.
func (s *segment) retire() {
	s.retired.Store(true)
	if s.readers.Load() == 0 {
		s.dropOnce.Do(s.drop)
	}
}

func (s *segment) drop() {
	s.close()
	forgetCaches(s)
	os.Remove(s.path)
}

func (s *segment) close() error {
	s.closed.Store(true)
	if s.closer == nil {
		return nil
	}
	return s.closer.Close()
}

// tokEntry is a token of the directory and its rows.
type tokEntry struct {
	tok   uint64
	start uint64
	n     uint64
}

func (s *segment) group(i int) ([]tokEntry, error) {
	if v, ok := groupCache.get(cacheKey{s, i}); ok {
		return v.([]tokEntry), nil
	}
	g := s.groups[i]
	raw, err := s.readPart(g.off, g.len, g.crc)
	if err != nil {
		return nil, err
	}
	out := make([]tokEntry, 0, g.n)
	prev, row := uint64(0), g.rowStart
	for k := uint32(0); k < g.n; k++ {
		d, n := binary.Uvarint(raw)
		if n <= 0 {
			return nil, corrupt(s.path, "token directory")
		}
		raw = raw[n:]
		c, n := binary.Uvarint(raw)
		if n <= 0 || c == 0 || row+c > s.nrows {
			return nil, corrupt(s.path, "token directory")
		}
		raw = raw[n:]
		prev += d
		out = append(out, tokEntry{prev, row, c})
		row += c
	}
	if len(out) > 0 && out[0].tok != g.first {
		return nil, corrupt(s.path, "token directory")
	}
	groupCache.put(cacheKey{s, i}, out, len(out)*24)
	return out, nil
}

// find returns the rows of a token.
func (s *segment) find(t uint64) (tokEntry, bool, error) {
	i := sort.Search(len(s.groups), func(i int) bool { return s.groups[i].first > t }) - 1
	if i < 0 {
		return tokEntry{}, false, nil
	}
	es, err := s.group(i)
	if err != nil {
		return tokEntry{}, false, err
	}
	j := sort.Search(len(es), func(j int) bool { return es[j].tok >= t })
	if j < len(es) && es[j].tok == t {
		return es[j], true, nil
	}
	return tokEntry{}, false, nil
}

// block is a decoded block of rows.
type block struct {
	docs   []uint32
	fields []uint8
	counts []uint16
}

func (s *segment) decodeBlock(i int) (*block, error) {
	m := s.blocks[i]
	raw, err := s.readPart(m.off, m.len, m.crc)
	if err != nil {
		return nil, err
	}
	n := int(m.n)
	b := &block{docs: make([]uint32, n), fields: make([]uint8, n), counts: make([]uint16, n)}
	prev := int64(0)
	for k := 0; k < n; k++ {
		d, c := binary.Varint(raw)
		if c <= 0 {
			return nil, corrupt(s.path, "block")
		}
		raw = raw[c:]
		prev += d
		if prev < 0 || prev >= int64(s.ndocs) {
			return nil, corrupt(s.path, "block")
		}
		b.docs[k] = uint32(prev)
	}
	if len(raw) < n {
		return nil, corrupt(s.path, "block")
	}
	copy(b.fields, raw[:n])
	raw = raw[n:]
	for k := 0; k < n; k++ {
		c, w := binary.Uvarint(raw)
		if w <= 0 {
			return nil, corrupt(s.path, "block")
		}
		raw = raw[w:]
		b.counts[k] = uint16(min(c, 65535))
	}
	if n > 0 && b.docs[0] != m.firstDoc {
		return nil, corrupt(s.path, "block")
	}
	return b, nil
}

func (s *segment) block(i int) (*block, error) {
	if v, ok := blockCache.get(cacheKey{s, i}); ok {
		return v.(*block), nil
	}
	b, err := s.decodeBlock(i)
	if err != nil {
		return nil, err
	}
	blockCache.put(cacheKey{s, i}, b, len(b.docs)*7)
	return b, nil
}

// rows returns the documents and fields of a token's rows. With cand (a
// sorted list of documents), blocks that cannot hold one are not read and
// only documents of cand are returned.
func (s *segment) rows(e tokEntry, cand []uint32) ([]uint32, []uint8, error) {
	var docs []uint32
	var fields []uint8
	if e.n == 0 {
		return nil, nil, nil
	}
	end := e.start + e.n
	if end > s.nrows {
		return nil, nil, corrupt(s.path, "row range")
	}
	for bi := int(e.start / BlockRows); bi <= int((end-1)/BlockRows); bi++ {
		bStart := uint64(bi) * BlockRows
		if cand != nil {
			// The documents of this token in block bi lie in [lo, hi].
			lo, hi := uint32(0), ^uint32(0)
			if bStart >= e.start {
				lo = s.blocks[bi].firstDoc
			}
			if next := bStart + BlockRows; next < end {
				hi = s.blocks[bi+1].firstDoc
			}
			k := sort.Search(len(cand), func(k int) bool { return cand[k] >= lo })
			if k == len(cand) || cand[k] > hi {
				continue
			}
		}
		b, err := s.block(bi)
		if err != nil {
			return nil, nil, err
		}
		from, to := max(e.start, bStart)-bStart, min(end, bStart+uint64(len(b.docs)))-bStart
		if from > to || to > uint64(len(b.docs)) {
			return nil, nil, corrupt(s.path, "row range")
		}
		ds, fs := b.docs[from:to], b.fields[from:to]
		if cand == nil {
			docs = append(docs, ds...)
			fields = append(fields, fs...)
			continue
		}
		// Intersect two sorted lists.
		k := 0
		for j, d := range ds {
			for k < len(cand) && cand[k] < d {
				k++
			}
			if k == len(cand) {
				break
			}
			if cand[k] == d {
				docs = append(docs, d)
				fields = append(fields, fs[j])
			}
		}
	}
	return docs, fields, nil
}

// match returns the documents holding every token, with the lightest of
// the heaviest fields the tokens appear in. Rare tokens are read first.
func (s *segment) match(toks []ngram.Token) ([]uint32, []uint8, error) {
	es := make([]tokEntry, 0, len(toks))
	for _, t := range toks {
		e, ok, err := s.find(uint64(t))
		if err != nil {
			return nil, nil, err
		}
		if !ok {
			return nil, nil, nil
		}
		es = append(es, e)
	}
	sort.Slice(es, func(i, j int) bool { return es[i].n < es[j].n })
	var docs []uint32
	var fields []uint8
	for i, e := range es {
		if i == 0 {
			d, f, err := s.rows(e, nil)
			if err != nil {
				return nil, nil, err
			}
			docs, fields = d, f
			if err := sortedUnique(s.path, docs); err != nil {
				return nil, nil, err
			}
			continue
		}
		d, f, err := s.rows(e, docs)
		if err != nil {
			return nil, nil, err
		}
		// d is a subset of docs, in order: merge the fields.
		nf := make([]uint8, len(d))
		k := 0
		for j, x := range d {
			for k < len(docs) && docs[k] != x {
				k++
			}
			if k == len(docs) {
				return nil, nil, corrupt(s.path, "rows out of order")
			}
			nf[j] = min(fields[k], f[j])
		}
		docs, fields = d, nf
		if len(docs) == 0 {
			break
		}
	}
	return docs, fields, nil
}

func sortedUnique(path string, ds []uint32) error {
	for i := 1; i < len(ds); i++ {
		if ds[i] <= ds[i-1] {
			return corrupt(path, "rows out of order")
		}
	}
	return nil
}

// ---------------------------------------------------------------- caches

type cacheKey struct {
	s *segment
	i int
}

type lru struct {
	mu    sync.Mutex
	max   int
	size  int
	ll    *list.List
	items map[cacheKey]*list.Element
}

type lruEntry struct {
	k    cacheKey
	v    any
	size int
}

func newLRU(max int) *lru {
	return &lru{max: max, ll: list.New(), items: map[cacheKey]*list.Element{}}
}

var (
	blockCache = newLRU(256 << 20)
	groupCache = newLRU(64 << 20)
	textCache  = newLRU(64 << 20)
	docCache   = newLRU(64 << 20)
)

func (c *lru) get(k cacheKey) (any, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.items[k]; ok {
		c.ll.MoveToFront(e)
		return e.Value.(*lruEntry).v, true
	}
	return nil, false
}

func (c *lru) put(k cacheKey, v any, size int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.items[k]; ok {
		c.ll.MoveToFront(e)
		return
	}
	c.items[k] = c.ll.PushFront(&lruEntry{k, v, size})
	c.size += size
	for c.size > c.max && c.ll.Len() > 1 {
		e := c.ll.Back()
		en := e.Value.(*lruEntry)
		c.ll.Remove(e)
		delete(c.items, en.k)
		c.size -= en.size
	}
}

// forget drops the entries of a closed segment.
func (c *lru) forget(s *segment) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, e := range c.items {
		if k.s == s {
			c.ll.Remove(e)
			delete(c.items, k)
			c.size -= e.Value.(*lruEntry).size
		}
	}
}

// ---------------------------------------------------------------- merging

// rowIter walks the rows of a segment in order, reading each part once.
type rowIter struct {
	s     *segment
	gi    int
	toks  []tokEntry
	ti    int
	left  uint64 // rows of the current token not yet returned
	tok   uint64
	bi    int
	blk   *block
	row   uint64
	err   error
	valid bool
	cur   Row
}

func newRowIter(s *segment) *rowIter {
	it := &rowIter{s: s, bi: -1}
	it.next()
	return it
}

// next moves to the next row; valid is false at the end or on error.
func (it *rowIter) next() {
	it.valid = false
	if it.err != nil {
		return
	}
	for it.left == 0 {
		if it.ti == len(it.toks) {
			if it.gi == len(it.s.groups) {
				return
			}
			g := it.s.groups[it.gi]
			raw, err := it.s.readPart(g.off, g.len, g.crc)
			if err != nil {
				it.err = err
				return
			}
			// Decode without the cache: a merge reads everything once.
			toks := make([]tokEntry, 0, g.n)
			prev, row := uint64(0), g.rowStart
			for k := uint32(0); k < g.n; k++ {
				d, n := binary.Uvarint(raw)
				if n <= 0 {
					it.err = corrupt(it.s.path, "token directory")
					return
				}
				raw = raw[n:]
				c, n := binary.Uvarint(raw)
				if n <= 0 || c == 0 {
					it.err = corrupt(it.s.path, "token directory")
					return
				}
				raw = raw[n:]
				prev += d
				toks = append(toks, tokEntry{prev, row, c})
				row += c
			}
			it.toks, it.ti = toks, 0
			it.gi++
			continue
		}
		e := it.toks[it.ti]
		it.ti++
		if e.start != it.row {
			it.err = corrupt(it.s.path, "token directory")
			return
		}
		it.tok, it.left = e.tok, e.n
	}
	bi := int(it.row / BlockRows)
	if bi != it.bi {
		if bi >= len(it.s.blocks) {
			it.err = corrupt(it.s.path, "row range")
			return
		}
		b, err := it.s.decodeBlock(bi)
		if err != nil {
			it.err = err
			return
		}
		it.blk, it.bi = b, bi
	}
	k := int(it.row % BlockRows)
	if k >= len(it.blk.docs) {
		it.err = corrupt(it.s.path, "row range")
		return
	}
	it.cur = Row{Tok: ngram.Token(it.tok), Doc: it.blk.docs[k], Field: it.blk.fields[k], Count: it.blk.counts[k]}
	it.row++
	it.left--
	it.valid = true
}

// mergeSegments writes the documents of ins kept by keep (keep[i][d] is the
// new number of document d of ins[i], or -1) into path.
func mergeSegments(path string, ins []*segment, keep [][]int32, key []byte) error {
	w, err := newWriter(path, key)
	if err != nil {
		return err
	}
	fail := func(err error) error {
		w.abort()
		return err
	}
	// The kept entries, read from the runs (through the cache) and written a
	// chunk at a time with their texts: memory holds one chunk, not the
	// table of the merged segment.
	chunk := make([]Doc, 0, DocChunk)
	var n int32
	for k, s := range ins {
		for d, nd := range keep[k] {
			if nd < 0 {
				continue
			}
			if nd != n {
				return fail(fmt.Errorf("search-text: merge: document %d out of order", nd))
			}
			n++
			e, err := s.entry(uint32(d))
			if err != nil {
				return fail(err)
			}
			doc := *e
			doc.rec = nil
			doc.TextBlock, doc.TextOff, doc.TextLen = 0, 0, 0
			rec, cut, err := s.textRecord(uint32(d))
			if err != nil {
				return fail(err)
			}
			if rec != nil {
				if err := w.text(&doc, rec, cut); err != nil {
					return fail(err)
				}
			}
			if chunk = append(chunk, doc); len(chunk) == DocChunk {
				if err := w.docChunk(chunk); err != nil {
					return fail(err)
				}
				chunk = chunk[:0]
			}
		}
	}
	if len(chunk) > 0 {
		if err := w.docChunk(chunk); err != nil {
			return fail(err)
		}
	}
	if err := w.flushText(); err != nil {
		return fail(err)
	}
	its := make([]*rowIter, len(ins))
	for i, s := range ins {
		its[i] = newRowIter(s)
	}
	for {
		// The iterator with the smallest token (the oldest on a tie, so
		// that the new document numbers of a token stay in order).
		best := -1
		for i, it := range its {
			if it.err != nil {
				return fail(it.err)
			}
			if it.valid && (best < 0 || it.cur.Tok < its[best].cur.Tok) {
				best = i
			}
		}
		if best < 0 {
			break
		}
		it := its[best]
		tok := it.cur.Tok
		for it.valid && it.cur.Tok == tok {
			if nd := keep[best][it.cur.Doc]; nd >= 0 {
				r := it.cur
				r.Doc = uint32(nd)
				if err := w.add(r); err != nil {
					return fail(err)
				}
			}
			it.next()
		}
		if it.err != nil {
			return fail(it.err)
		}
	}
	return w.finish()
}

// forgetCaches drops the cached parts of a closed segment.
func forgetCaches(s *segment) {
	blockCache.forget(s)
	groupCache.forget(s)
	textCache.forget(s)
	docCache.forget(s)
}

func b2u8(b bool) byte {
	if b {
		return 1
	}
	return 0
}
