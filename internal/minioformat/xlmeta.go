// SPDX-License-Identifier: MIT OR Apache-2.0

// Package minioformat reads the on-disk format of a MinIO server (format
// "xl" and "xl-single": xl.meta files and erasure-coded part files), so that
// a stopped MinIO deployment can be imported into Pinion.
//
// Everything here was derived from black-box observation of the files a
// released MinIO server writes (scripts/minio-observe.sh, AGENTS.md rule 1);
// docs/minio-format.md records the findings. No MinIO source code was read.
package minioformat

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Errors returned while parsing.
var (
	ErrNotXLMeta   = errors.New("minioformat: not an xl.meta file")
	ErrChecksum    = errors.New("minioformat: xl.meta checksum mismatch")
	ErrUnsupported = errors.New("minioformat: unsupported format")
)

// Version types as stored in the version headers.
const (
	TypeObject = 1
	TypeDelete = 2
)

// Version is one version of an object.
type Version struct {
	ID      string // UUID, or "null" for the null version
	ModTime time.Time
	Type    int // TypeObject or TypeDelete
	// Object fields (TypeObject only).
	DataDir    string // UUID of the directory holding part.N files
	DataShards int    // EcM
	Parity     int    // EcN
	BlockSize  int64  // EcBSize
	Index      int    // EcIndex: the shard (1-based) this drive holds
	Dist       []int  // EcDist: shard number per drive position
	CSumAlgo   int
	Parts      []Part
	Size       int64
	MetaSys    map[string][]byte
	MetaUsr    map[string]string
	// Inline is this drive's shard data when the object is stored inside
	// xl.meta (MetaSys x-minio-internal-inline-data).
	Inline []byte
}

// Part is one part of an object (one for a single PUT).
type Part struct {
	Number     int
	Size       int64 // stored size
	ActualSize int64 // size before compression or encryption
}

// IsInline reports whether the version's data is stored in xl.meta.
func (v *Version) IsInline() bool {
	return string(v.MetaSys["x-minio-internal-inline-data"]) == "true"
}

// ETag returns the S3 ETag (without quotes).
func (v *Version) ETag() string { return v.MetaUsr["etag"] }

// ContentType returns the stored Content-Type.
func (v *Version) ContentType() string { return v.MetaUsr["content-type"] }

// UserMetadata returns the x-amz-meta-* values keyed by the lower-case
// name without the prefix.
func (v *Version) UserMetadata() map[string]string {
	out := map[string]string{}
	for k, val := range v.MetaUsr {
		if lk := strings.ToLower(k); strings.HasPrefix(lk, "x-amz-meta-") {
			out[strings.TrimPrefix(lk, "x-amz-meta-")] = val
		}
	}
	return out
}

// Tags returns the URL-encoded object tags (X-Amz-Tagging).
func (v *Version) Tags() string { return v.MetaUsr["X-Amz-Tagging"] }

// Encrypted reports whether the version uses server-side encryption, and
// Compressed whether it is compressed; neither is supported by the reader.
func (v *Version) Encrypted() bool {
	for k := range v.MetaSys {
		if strings.Contains(strings.ToLower(k), "-sse-") || strings.Contains(strings.ToLower(k), "server-side-encryption") {
			return true
		}
	}
	return false
}

// Compressed reports whether the version is stored compressed.
func (v *Version) Compressed() bool {
	for k := range v.MetaSys {
		if strings.Contains(strings.ToLower(k), "compression") {
			return true
		}
	}
	return false
}

// XLMeta is a parsed xl.meta file.
type XLMeta struct {
	Major, Minor int
	// Versions, newest first (the order on disk).
	Versions []Version
	// Headers is the encoded version headers, identical on every drive of
	// a healthy set (used to pick the majority copy).
	Headers []byte
}

func uuidString(b []byte) string {
	if len(b) != 16 || bytes.Equal(b, make([]byte, 16)) {
		return "null"
	}
	h := hex.EncodeToString(b)
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

func intOf(v Value, ok bool) int64 {
	if !ok {
		return 0
	}
	n, _ := v.Int64()
	return n
}

func intList(v Value, ok bool) []int64 {
	if !ok || v.Kind != Array {
		return nil
	}
	out := make([]int64, len(v.Items))
	for i, it := range v.Items {
		out[i], _ = it.Int64()
	}
	return out
}

// ParseXLMeta parses an xl.meta file (format "XL2 " 1.3, as observed).
func ParseXLMeta(b []byte) (*XLMeta, error) {
	if len(b) < 8 || string(b[:4]) != "XL2 " {
		return nil, ErrNotXLMeta
	}
	m := &XLMeta{Major: int(binary.LittleEndian.Uint16(b[4:])), Minor: int(binary.LittleEndian.Uint16(b[6:]))}
	if m.Major != 1 || m.Minor < 3 {
		return nil, fmt.Errorf("%w: xl.meta version %d.%d", ErrUnsupported, m.Major, m.Minor)
	}
	body, rest, err := Decode(b[8:])
	if err != nil || body.Kind != Bin {
		return nil, fmt.Errorf("%w: metadata block: %v", ErrNotXLMeta, err)
	}
	crc, rest, err := Decode(rest)
	if err != nil {
		return nil, fmt.Errorf("%w: checksum: %v", ErrNotXLMeta, err)
	}
	if n, _ := crc.Int64(); uint32(n) != uint32(XXH64(body.Raw, 0)) {
		return nil, ErrChecksum
	}
	// The metadata block: header version, meta version, version count,
	// then a (header, metadata) pair of bins per version.
	in := body.Raw
	var hv, mv, count Value
	if hv, in, err = Decode(in); err != nil {
		return nil, err
	}
	if mv, in, err = Decode(in); err != nil {
		return nil, err
	}
	if count, in, err = Decode(in); err != nil {
		return nil, err
	}
	if h, _ := hv.Int64(); h != 3 {
		return nil, fmt.Errorf("%w: header version %d", ErrUnsupported, h)
	}
	if v, _ := mv.Int64(); v != 3 {
		return nil, fmt.Errorf("%w: meta version %d", ErrUnsupported, v)
	}
	n, _ := count.Int64()
	if n < 0 || n > int64(len(in)) {
		return nil, fmt.Errorf("%w: version count %d", ErrNotXLMeta, n)
	}
	for i := int64(0); i < n; i++ {
		var hdr, meta Value
		if hdr, in, err = Decode(in); err != nil || hdr.Kind != Bin {
			return nil, fmt.Errorf("%w: version header %d", ErrNotXLMeta, i)
		}
		if meta, in, err = Decode(in); err != nil || meta.Kind != Bin {
			return nil, fmt.Errorf("%w: version metadata %d", ErrNotXLMeta, i)
		}
		m.Headers = append(m.Headers, hdr.Raw...)
		v, err := parseVersion(meta.Raw)
		if err != nil {
			return nil, fmt.Errorf("version %d: %w", i, err)
		}
		m.Versions = append(m.Versions, v)
	}
	// Inline data: a format byte, then a map from version ID ("null" for
	// the null version) to this drive's shard data.
	if len(rest) > 0 {
		f, r, err := Decode(rest)
		if err != nil {
			return nil, fmt.Errorf("%w: inline data: %v", ErrNotXLMeta, err)
		}
		if x, _ := f.Int64(); x != 1 {
			return nil, fmt.Errorf("%w: inline data format %d", ErrUnsupported, x)
		}
		inl, _, err := Decode(r)
		if err != nil || inl.Kind != Map {
			return nil, fmt.Errorf("%w: inline data map", ErrNotXLMeta)
		}
		for i, k := range inl.Keys {
			for j := range m.Versions {
				if m.Versions[j].ID == k.S {
					m.Versions[j].Inline, _ = inl.Vals[i].Bytes()
				}
			}
		}
	}
	return m, nil
}

func parseVersion(b []byte) (Version, error) {
	top, _, err := Decode(b)
	if err != nil || top.Kind != Map {
		return Version{}, fmt.Errorf("%w: version map", ErrNotXLMeta)
	}
	typ := intOf(top.Get("Type"))
	v := Version{Type: int(typ)}
	switch typ {
	case TypeObject:
		o, ok := top.Get("V2Obj")
		if !ok || o.Kind != Map {
			return v, fmt.Errorf("%w: no V2Obj", ErrNotXLMeta)
		}
		id, _ := o.Get("ID")
		v.ID = uuidString(id.Raw)
		dd, _ := o.Get("DDir")
		if len(dd.Raw) == 16 {
			v.DataDir = uuidString(dd.Raw)
		}
		v.DataShards = int(intOf(o.Get("EcM")))
		v.Parity = int(intOf(o.Get("EcN")))
		v.BlockSize = intOf(o.Get("EcBSize"))
		v.Index = int(intOf(o.Get("EcIndex")))
		for _, d := range intList(o.Get("EcDist")) {
			v.Dist = append(v.Dist, int(d))
		}
		v.CSumAlgo = int(intOf(o.Get("CSumAlgo")))
		nums, sizes, asizes := intList(o.Get("PartNums")), intList(o.Get("PartSizes")), intList(o.Get("PartASizes"))
		if len(nums) != len(sizes) {
			return v, fmt.Errorf("%w: %d part numbers, %d sizes", ErrNotXLMeta, len(nums), len(sizes))
		}
		for i := range nums {
			p := Part{Number: int(nums[i]), Size: sizes[i], ActualSize: sizes[i]}
			if i < len(asizes) {
				p.ActualSize = asizes[i]
			}
			v.Parts = append(v.Parts, p)
		}
		v.Size = intOf(o.Get("Size"))
		v.ModTime = time.Unix(0, intOf(o.Get("MTime"))).UTC()
		v.MetaSys = map[string][]byte{}
		if ms, ok := o.Get("MetaSys"); ok && ms.Kind == Map {
			for i, k := range ms.Keys {
				v.MetaSys[k.S], _ = ms.Vals[i].Bytes()
			}
		}
		v.MetaUsr = map[string]string{}
		if mu, ok := o.Get("MetaUsr"); ok && mu.Kind == Map {
			for i, k := range mu.Keys {
				b, _ := mu.Vals[i].Bytes()
				v.MetaUsr[k.S] = string(b)
			}
		}
		if v.DataShards < 1 || v.Parity < 0 || v.BlockSize <= 0 || len(v.Dist) != v.DataShards+v.Parity {
			return v, fmt.Errorf("%w: erasure layout %d+%d block %d dist %v", ErrNotXLMeta, v.DataShards, v.Parity, v.BlockSize, v.Dist)
		}
	case TypeDelete:
		o, ok := top.Get("DelObj")
		if !ok || o.Kind != Map {
			return v, fmt.Errorf("%w: no DelObj", ErrNotXLMeta)
		}
		id, _ := o.Get("ID")
		v.ID = uuidString(id.Raw)
		v.ModTime = time.Unix(0, intOf(o.Get("MTime"))).UTC()
	default:
		return v, fmt.Errorf("%w: version type %d", ErrUnsupported, typ)
	}
	return v, nil
}
