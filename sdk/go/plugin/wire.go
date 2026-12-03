// SPDX-License-Identifier: MIT OR Apache-2.0

package plugin

import (
	"encoding/binary"
	"errors"
	"sort"
)

// A minimal protobuf codec for the plugin messages (proto3, no
// dependencies).

type encoder struct{ b []byte }

func (e *encoder) tag(num, wt int) { e.b = binary.AppendUvarint(e.b, uint64(num)<<3|uint64(wt)) }

func (e *encoder) uint(num int, v uint64) {
	if v != 0 {
		e.tag(num, 0)
		e.b = binary.AppendUvarint(e.b, v)
	}
}

func (e *encoder) int(num int, v int64) { e.uint(num, uint64(v)) }

func (e *encoder) bool(num int, v bool) {
	if v {
		e.uint(num, 1)
	}
}

func (e *encoder) bytes(num int, v []byte) {
	if len(v) > 0 {
		e.tag(num, 2)
		e.b = binary.AppendUvarint(e.b, uint64(len(v)))
		e.b = append(e.b, v...)
	}
}

func (e *encoder) str(num int, v string) {
	if v != "" {
		e.tag(num, 2)
		e.b = binary.AppendUvarint(e.b, uint64(len(v)))
		e.b = append(e.b, v...)
	}
}

func (e *encoder) msg(num int, f func(*encoder)) {
	sub := &encoder{}
	f(sub)
	e.tag(num, 2)
	e.b = binary.AppendUvarint(e.b, uint64(len(sub.b)))
	e.b = append(e.b, sub.b...)
}

func (e *encoder) strMap(num int, m map[string]string) {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		e.msg(num, func(x *encoder) {
			x.str(1, k)
			x.str(2, m[k])
		})
	}
}

func (e *encoder) bytesMap(num int, m map[string][]byte) {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		e.msg(num, func(x *encoder) {
			x.str(1, k)
			x.bytes(2, m[k])
		})
	}
}

type field struct {
	num int
	u   uint64
	b   []byte
}

var errTruncated = errors.New("pinion plugin: truncated protobuf message")

func decode(b []byte, fn func(f field) error) error {
	for len(b) > 0 {
		k, n := binary.Uvarint(b)
		if n <= 0 {
			return errTruncated
		}
		b = b[n:]
		f := field{num: int(k >> 3)}
		switch k & 7 {
		case 0:
			v, n := binary.Uvarint(b)
			if n <= 0 {
				return errTruncated
			}
			f.u, b = v, b[n:]
		case 1:
			if len(b) < 8 {
				return errTruncated
			}
			f.u, b = binary.LittleEndian.Uint64(b), b[8:]
		case 2:
			l, n := binary.Uvarint(b)
			if n <= 0 || uint64(len(b)-n) < l {
				return errTruncated
			}
			f.b, b = b[n:n+int(l)], b[n+int(l):]
		case 5:
			if len(b) < 4 {
				return errTruncated
			}
			f.u, b = uint64(binary.LittleEndian.Uint32(b)), b[4:]
		default:
			return errors.New("pinion plugin: unsupported protobuf wire type")
		}
		if err := fn(f); err != nil {
			return err
		}
	}
	return nil
}

func mapEntry(b []byte, m *map[string]string) error {
	var k, v string
	err := decode(b, func(f field) error {
		switch f.num {
		case 1:
			k = string(f.b)
		case 2:
			v = string(f.b)
		}
		return nil
	})
	if *m == nil {
		*m = map[string]string{}
	}
	(*m)[k] = v
	return err
}

func bytesMapEntry(b []byte, m *map[string][]byte) error {
	var k string
	var v []byte
	err := decode(b, func(f field) error {
		switch f.num {
		case 1:
			k = string(f.b)
		case 2:
			v = clone(f.b)
		}
		return nil
	})
	if *m == nil {
		*m = map[string][]byte{}
	}
	(*m)[k] = v
	return err
}

func clone(b []byte) []byte { return append([]byte(nil), b...) }
