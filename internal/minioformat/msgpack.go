// SPDX-License-Identifier: MIT OR Apache-2.0

package minioformat

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strings"
)

// A small MessagePack decoder (https://github.com/msgpack/msgpack/blob/master/spec.md).
// MinIO's xl.meta is MessagePack inside a small binary envelope; see
// docs/minio-format.md.

// Kind is the type of a decoded MessagePack value.
type Kind int

// Value kinds.
const (
	Nil Kind = iota
	Bool
	Int  // signed integer (also positive fixint and uint values that fit)
	Uint // unsigned integer above math.MaxInt64
	Float
	Str
	Bin
	Array
	Map
	Ext
)

// Value is a decoded MessagePack value. Maps keep their key order.
type Value struct {
	Kind    Kind
	B       bool
	I       int64
	U       uint64
	F       float64
	S       string // Str
	Raw     []byte // Bin, Ext payload
	ExtType int8
	Items   []Value // Array
	Keys    []Value // Map keys
	Vals    []Value // Map values
}

// Get returns the value for the string key k of a map.
func (v Value) Get(k string) (Value, bool) {
	for i, key := range v.Keys {
		if key.Kind == Str && key.S == k {
			return v.Vals[i], true
		}
	}
	return Value{}, false
}

// Int64 returns an integer value (signed or unsigned) as int64.
func (v Value) Int64() (int64, bool) {
	switch v.Kind {
	case Int:
		return v.I, true
	case Uint:
		return int64(v.U), v.U <= math.MaxInt64
	}
	return 0, false
}

// Bytes returns a Bin or Str value's bytes.
func (v Value) Bytes() ([]byte, bool) {
	switch v.Kind {
	case Bin:
		return v.Raw, true
	case Str:
		return []byte(v.S), true
	}
	return nil, false
}

// ErrShort is returned when the input ends inside a value.
var ErrShort = errors.New("msgpack: unexpected end of input")

const maxDepth = 64

// Decode decodes one value from b and returns it with the remaining bytes.
func Decode(b []byte) (Value, []byte, error) { return decode(b, 0) }

func need(b []byte, n int) error {
	if n < 0 || len(b) < n {
		return ErrShort
	}
	return nil
}

func decode(b []byte, depth int) (Value, []byte, error) {
	if depth > maxDepth {
		return Value{}, nil, errors.New("msgpack: nested too deeply")
	}
	if len(b) == 0 {
		return Value{}, nil, ErrShort
	}
	c := b[0]
	b = b[1:]
	switch {
	case c <= 0x7f:
		return Value{Kind: Int, I: int64(c)}, b, nil
	case c >= 0xe0:
		return Value{Kind: Int, I: int64(int8(c))}, b, nil
	case c&0xf0 == 0x80:
		return decodeMap(b, int(c&0x0f), depth)
	case c&0xf0 == 0x90:
		return decodeArray(b, int(c&0x0f), depth)
	case c&0xe0 == 0xa0:
		return decodeStr(b, int(c&0x1f))
	}
	sz := func(n int) (int, []byte, error) {
		if err := need(b, n); err != nil {
			return 0, nil, err
		}
		switch n {
		case 1:
			return int(b[0]), b[1:], nil
		case 2:
			return int(binary.BigEndian.Uint16(b)), b[2:], nil
		default:
			u := binary.BigEndian.Uint32(b)
			if u > math.MaxInt32 {
				return 0, nil, errors.New("msgpack: length too large")
			}
			return int(u), b[4:], nil
		}
	}
	var n int
	var err error
	switch c {
	case 0xc0:
		return Value{Kind: Nil}, b, nil
	case 0xc2, 0xc3:
		return Value{Kind: Bool, B: c == 0xc3}, b, nil
	case 0xc4, 0xc5, 0xc6:
		if n, b, err = sz(1 << (c - 0xc4)); err != nil {
			return Value{}, nil, err
		}
		if err := need(b, n); err != nil {
			return Value{}, nil, err
		}
		return Value{Kind: Bin, Raw: b[:n:n]}, b[n:], nil
	case 0xc7, 0xc8, 0xc9:
		if n, b, err = sz(1 << (c - 0xc7)); err != nil {
			return Value{}, nil, err
		}
		if err := need(b, n+1); err != nil {
			return Value{}, nil, err
		}
		return Value{Kind: Ext, ExtType: int8(b[0]), Raw: b[1 : 1+n : 1+n]}, b[1+n:], nil
	case 0xca:
		if err := need(b, 4); err != nil {
			return Value{}, nil, err
		}
		return Value{Kind: Float, F: float64(math.Float32frombits(binary.BigEndian.Uint32(b)))}, b[4:], nil
	case 0xcb:
		if err := need(b, 8); err != nil {
			return Value{}, nil, err
		}
		return Value{Kind: Float, F: math.Float64frombits(binary.BigEndian.Uint64(b))}, b[8:], nil
	case 0xcc, 0xcd, 0xce, 0xcf:
		w := 1 << (c - 0xcc)
		if err := need(b, w); err != nil {
			return Value{}, nil, err
		}
		var u uint64
		for i := 0; i < w; i++ {
			u = u<<8 | uint64(b[i])
		}
		if u > math.MaxInt64 {
			return Value{Kind: Uint, U: u}, b[w:], nil
		}
		return Value{Kind: Int, I: int64(u)}, b[w:], nil
	case 0xd0, 0xd1, 0xd2, 0xd3:
		w := 1 << (c - 0xd0)
		if err := need(b, w); err != nil {
			return Value{}, nil, err
		}
		var u uint64
		for i := 0; i < w; i++ {
			u = u<<8 | uint64(b[i])
		}
		shift := 64 - 8*w
		return Value{Kind: Int, I: int64(u<<shift) >> shift}, b[w:], nil
	case 0xd4, 0xd5, 0xd6, 0xd7, 0xd8:
		n = 1 << (c - 0xd4)
		if err := need(b, n+1); err != nil {
			return Value{}, nil, err
		}
		return Value{Kind: Ext, ExtType: int8(b[0]), Raw: b[1 : 1+n : 1+n]}, b[1+n:], nil
	case 0xd9, 0xda, 0xdb:
		if n, b, err = sz(1 << (c - 0xd9)); err != nil {
			return Value{}, nil, err
		}
		return decodeStr(b, n)
	case 0xdc, 0xdd:
		if n, b, err = sz(2 << (c - 0xdc)); err != nil {
			return Value{}, nil, err
		}
		return decodeArray(b, n, depth)
	case 0xde, 0xdf:
		if n, b, err = sz(2 << (c - 0xde)); err != nil {
			return Value{}, nil, err
		}
		return decodeMap(b, n, depth)
	}
	return Value{}, nil, fmt.Errorf("msgpack: invalid type byte 0x%02x", c)
}

func decodeStr(b []byte, n int) (Value, []byte, error) {
	if err := need(b, n); err != nil {
		return Value{}, nil, err
	}
	return Value{Kind: Str, S: string(b[:n])}, b[n:], nil
}

func decodeArray(b []byte, n, depth int) (Value, []byte, error) {
	if n > len(b) { // every element takes at least one byte
		return Value{}, nil, ErrShort
	}
	v := Value{Kind: Array, Items: make([]Value, 0, n)}
	for i := 0; i < n; i++ {
		var it Value
		var err error
		if it, b, err = decode(b, depth+1); err != nil {
			return Value{}, nil, err
		}
		v.Items = append(v.Items, it)
	}
	return v, b, nil
}

func decodeMap(b []byte, n, depth int) (Value, []byte, error) {
	if 2*n > len(b) {
		return Value{}, nil, ErrShort
	}
	v := Value{Kind: Map, Keys: make([]Value, 0, n), Vals: make([]Value, 0, n)}
	for i := 0; i < n; i++ {
		var k, val Value
		var err error
		if k, b, err = decode(b, depth+1); err != nil {
			return Value{}, nil, err
		}
		if val, b, err = decode(b, depth+1); err != nil {
			return Value{}, nil, err
		}
		v.Keys = append(v.Keys, k)
		v.Vals = append(v.Vals, val)
	}
	return v, b, nil
}

// String renders v as indented text for inspection (bin values longer than
// 64 bytes are abbreviated).
func (v Value) String() string {
	var sb strings.Builder
	v.dump(&sb, 0)
	return sb.String()
}

func (v Value) dump(sb *strings.Builder, ind int) {
	pad := strings.Repeat("  ", ind)
	switch v.Kind {
	case Nil:
		sb.WriteString("nil")
	case Bool:
		fmt.Fprint(sb, v.B)
	case Int:
		fmt.Fprint(sb, v.I)
	case Uint:
		fmt.Fprint(sb, v.U)
	case Float:
		fmt.Fprint(sb, v.F)
	case Str:
		fmt.Fprintf(sb, "%q", v.S)
	case Bin:
		if len(v.Raw) > 64 {
			fmt.Fprintf(sb, "bin[%d] %x…", len(v.Raw), v.Raw[:32])
		} else {
			fmt.Fprintf(sb, "bin[%d] %x", len(v.Raw), v.Raw)
		}
	case Ext:
		fmt.Fprintf(sb, "ext(%d)[%d] %x", v.ExtType, len(v.Raw), v.Raw)
	case Array:
		sb.WriteString("[\n")
		for _, it := range v.Items {
			sb.WriteString(pad + "  ")
			it.dump(sb, ind+1)
			sb.WriteString("\n")
		}
		sb.WriteString(pad + "]")
	case Map:
		sb.WriteString("{\n")
		for i := range v.Keys {
			sb.WriteString(pad + "  ")
			v.Keys[i].dump(sb, ind+1)
			sb.WriteString(": ")
			v.Vals[i].dump(sb, ind+1)
			sb.WriteString("\n")
		}
		sb.WriteString(pad + "}")
	}
}
