// SPDX-License-Identifier: MIT OR Apache-2.0

// Package proto is a minimal Protocol Buffers wire-format encoder and
// decoder (standard library only). Messages are encoded by hand with an
// Encoder and decoded field by field with a Decoder; this is enough for
// Pinion's internal RPC, OTLP export and the plugin contracts, whose .proto
// files are kept in proto/.
package proto

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
)

// Wire types.
const (
	Varint = 0
	I64    = 1
	Bytes  = 2
	I32    = 5
)

// ErrTruncated reports a message that ends in the middle of a field.
var ErrTruncated = errors.New("proto: truncated message")

// Encoder appends fields to a buffer.
type Encoder struct{ b []byte }

// NewEncoder returns an encoder with capacity hint n.
func NewEncoder(n int) *Encoder { return &Encoder{b: make([]byte, 0, n)} }

// Bytes returns the encoded message.
func (e *Encoder) Bytes() []byte { return e.b }

func (e *Encoder) tag(num, wt int) { e.b = binary.AppendUvarint(e.b, uint64(num)<<3|uint64(wt)) }

// Uint64 writes a varint field (omitted when zero).
func (e *Encoder) Uint64(num int, v uint64) {
	if v == 0 {
		return
	}
	e.tag(num, Varint)
	e.b = binary.AppendUvarint(e.b, v)
}

// Uint64Always writes a varint field even when zero (oneof members and
// fields whose presence matters).
func (e *Encoder) Uint64Always(num int, v uint64) {
	e.tag(num, Varint)
	e.b = binary.AppendUvarint(e.b, v)
}

// Int64 writes an int64 as a varint (two's complement, like protobuf int64).
func (e *Encoder) Int64(num int, v int64) { e.Uint64(num, uint64(v)) }

// Bool writes a bool field (omitted when false).
func (e *Encoder) Bool(num int, v bool) {
	if v {
		e.Uint64(num, 1)
	}
}

// Fixed64 writes a fixed64 field (omitted when zero).
func (e *Encoder) Fixed64(num int, v uint64) {
	if v == 0 {
		return
	}
	e.tag(num, I64)
	e.b = binary.LittleEndian.AppendUint64(e.b, v)
}

// Double writes a double field (omitted when zero).
func (e *Encoder) Double(num int, v float64) { e.Fixed64(num, math.Float64bits(v)) }

// BytesField writes a length-delimited field (omitted when empty).
func (e *Encoder) BytesField(num int, v []byte) {
	if len(v) == 0 {
		return
	}
	e.tag(num, Bytes)
	e.b = binary.AppendUvarint(e.b, uint64(len(v)))
	e.b = append(e.b, v...)
}

// BytesAlways writes a length-delimited field even when empty (for
// repeated fields, where every element counts).
func (e *Encoder) BytesAlways(num int, v []byte) {
	e.tag(num, Bytes)
	e.b = binary.AppendUvarint(e.b, uint64(len(v)))
	e.b = append(e.b, v...)
}

// String writes a string field (omitted when empty).
func (e *Encoder) String(num int, v string) {
	if v == "" {
		return
	}
	e.tag(num, Bytes)
	e.b = binary.AppendUvarint(e.b, uint64(len(v)))
	e.b = append(e.b, v...)
}

// Message writes an embedded message produced by fn (always written, so
// an empty message in a repeated field is preserved).
func (e *Encoder) Message(num int, fn func(*Encoder)) {
	sub := &Encoder{}
	fn(sub)
	e.BytesAlways(num, sub.b)
}

// Field is one decoded field.
type Field struct {
	Num  int
	Type int
	// Varint, I64 and I32 values.
	U uint64
	// Length-delimited value (aliases the input).
	B []byte
}

// Int64 returns the field as int64.
func (f Field) Int64() int64 { return int64(f.U) }

// Bool returns the field as bool.
func (f Field) Bool() bool { return f.U != 0 }

// String returns the field as string.
func (f Field) String() string { return string(f.B) }

// Double returns an I64 field as float64.
func (f Field) Double() float64 { return math.Float64frombits(f.U) }

// Decode calls fn for every field of msg. Unknown fields can simply be
// ignored by fn.
func Decode(msg []byte, fn func(Field) error) error {
	for len(msg) > 0 {
		key, n := binary.Uvarint(msg)
		if n <= 0 {
			return ErrTruncated
		}
		msg = msg[n:]
		f := Field{Num: int(key >> 3), Type: int(key & 7)}
		if f.Num <= 0 {
			return fmt.Errorf("proto: invalid field number %d", f.Num)
		}
		switch f.Type {
		case Varint:
			v, n := binary.Uvarint(msg)
			if n <= 0 {
				return ErrTruncated
			}
			f.U, msg = v, msg[n:]
		case I64:
			if len(msg) < 8 {
				return ErrTruncated
			}
			f.U, msg = binary.LittleEndian.Uint64(msg), msg[8:]
		case I32:
			if len(msg) < 4 {
				return ErrTruncated
			}
			f.U, msg = uint64(binary.LittleEndian.Uint32(msg)), msg[4:]
		case Bytes:
			l, n := binary.Uvarint(msg)
			if n <= 0 || uint64(len(msg)-n) < l {
				return ErrTruncated
			}
			f.B, msg = msg[n:n+int(l)], msg[n+int(l):]
		default:
			return fmt.Errorf("proto: unsupported wire type %d", f.Type)
		}
		if err := fn(f); err != nil {
			return err
		}
	}
	return nil
}
