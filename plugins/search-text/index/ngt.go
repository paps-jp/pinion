// SPDX-License-Identifier: MIT OR Apache-2.0

package index

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/paps-jp/pinion/plugins/search-text/extract"
	"github.com/paps-jp/pinion/plugins/search-text/ngram"
)

// Imported N-grams: an object whose key ends in .ngt and that starts with
// "PNGT" holds documents tokenized elsewhere (ngram.QueryImported tells
// how their tokens are made), indexed as they are, without their text.
//
//	"PNGT" version (1 byte, 1), then a zlib stream of documents, each:
//	  key, group (strings), time (varint, Unix seconds, 0 when unknown),
//	  attributes (string: a JSON object, or empty),
//	  uvarint(tokens), then for each token in increasing order:
//	  uvarint(token - previous token, the first from 0), field (1 byte:
//	  0 body, 1 alt, 2 description, 3 heading, 4 title), uvarint(count)
//	a string is uvarint(length) and its UTF-8 bytes.

const (
	ngtMagic   = "PNGT"
	ngtVersion = 1
	// ngtMaxRaw bounds the uncompressed contents of an object.
	ngtMaxRaw = 256 << 20
	// ngtMaxRows bounds the tokens of all the documents of an object (each
	// takes 16 bytes of memory while the object is indexed).
	ngtMaxRows = 1 << 25
	// ngtMaxTokens bounds the tokens of a document.
	ngtMaxTokens = 1 << 20
	// ngtMaxString bounds a key, group or attributes.
	ngtMaxString = 1 << 16
)

// ngtDoc is a document of a .ngt object.
type ngtDoc struct {
	key, group, attrs string
	time              int64 // Unix nanoseconds
	toks              []ngram.Token
	tfs               []tf
}

// isNGT reports an object of imported N-grams.
func isNGT(it Item) bool {
	return strings.HasSuffix(strings.ToLower(it.Key), ".ngt") && bytes.HasPrefix(it.Body, []byte(ngtMagic))
}

var errNGT = errors.New("search-text: damaged .ngt object")

// readNGT reads the documents of a .ngt object.
func readNGT(body []byte) (docs []ngtDoc, err error) {
	if len(body) < len(ngtMagic)+1 || body[len(ngtMagic)] != ngtVersion {
		return nil, fmt.Errorf("%w: version", errNGT)
	}
	zr, err := zlib.NewReader(bytes.NewReader(body[len(ngtMagic)+1:]))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errNGT, err)
	}
	defer zr.Close()
	limited := &io.LimitedReader{R: zr, N: ngtMaxRaw + 1}
	r := bufio.NewReader(limited)
	fail := func(what string, err error) ([]ngtDoc, error) {
		if err == nil || err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return nil, fmt.Errorf("%w: document %d: %s: %v", errNGT, len(docs)+1, what, err)
	}
	str := func() (string, error) {
		n, err := binary.ReadUvarint(r)
		if err != nil {
			return "", err
		}
		if n > ngtMaxString {
			return "", errors.New("too long")
		}
		b := make([]byte, n)
		if _, err := io.ReadFull(r, b); err != nil {
			return "", err
		}
		if !utf8.Valid(b) {
			return "", errors.New("not UTF-8")
		}
		return string(b), nil
	}
	var rows uint64
	for {
		if _, err := r.Peek(1); err == io.EOF {
			break
		}
		if len(docs) >= extract.MaxDocuments {
			return nil, fmt.Errorf("%w: more than %d documents", errNGT, extract.MaxDocuments)
		}
		var d ngtDoc
		if d.key, err = str(); err != nil {
			return fail("key", err)
		}
		if d.group, err = str(); err != nil {
			return fail("group", err)
		}
		t, err := binary.ReadVarint(r)
		if err != nil {
			return fail("time", err)
		}
		if t < -1<<33 || t > 1<<33 {
			return fail("time", errors.New("out of range"))
		}
		d.time = t * 1e9
		if d.attrs, err = str(); err != nil {
			return fail("attributes", err)
		}
		n, err := binary.ReadUvarint(r)
		if err != nil {
			return fail("tokens", err)
		}
		if n > ngtMaxTokens || rows+n > ngtMaxRows {
			return fail("tokens", errors.New("too many"))
		}
		rows += n
		d.toks, d.tfs = make([]ngram.Token, n), make([]tf, n)
		var prev uint64
		for i := range d.toks {
			delta, err := binary.ReadUvarint(r)
			if err != nil {
				return fail("token", err)
			}
			if i > 0 && delta == 0 || prev+delta < prev {
				return fail("token", errors.New("not in increasing order"))
			}
			prev += delta
			f, err := r.ReadByte()
			if err != nil {
				return fail("field", err)
			}
			if f > uint8(extract.Title) {
				return fail("field", fmt.Errorf("%d", f))
			}
			c, err := binary.ReadUvarint(r)
			if err != nil {
				return fail("count", err)
			}
			d.toks[i], d.tfs[i] = ngram.Token(prev), tf{field: f, count: uint16(min(max(c, 1), 65535))}
		}
		docs = append(docs, d)
	}
	if limited.N == 0 {
		return nil, fmt.Errorf("%w: more than %d bytes", errNGT, ngtMaxRaw)
	}
	return docs, nil
}
