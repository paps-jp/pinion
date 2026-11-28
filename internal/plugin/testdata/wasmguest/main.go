// SPDX-License-Identifier: MIT OR Apache-2.0

// Command wasmguest is a WASM plugin written against the raw ABI v1 (no
// SDK): build it with GOOS=wasip1 GOARCH=wasm go build -buildmode=c-shared.
// It denies keys ending in .exe (hook), upper-cases text (transform) and
// logs events (event target).
package main

import (
	"encoding/binary"
	"strings"
	"unsafe"
)

var (
	inbuf  []byte
	outbuf []byte
	events int
)

//go:wasmimport pinion log
func pinionLog(level, ptr, n int32)

func logf(s string) {
	b := []byte(s)
	pinionLog(1, int32(uintptr(unsafe.Pointer(unsafe.SliceData(b)))), int32(len(b)))
}

//go:wasmexport pinion_alloc
func alloc(n int32) int32 {
	inbuf = make([]byte, n)
	if n == 0 {
		inbuf = make([]byte, 1)
	}
	return int32(uintptr(unsafe.Pointer(unsafe.SliceData(inbuf))))
}

func input(ptr, n int32) []byte {
	return unsafe.Slice((*byte)(unsafe.Pointer(uintptr(ptr))), n)
}

func output(b []byte) int64 {
	if len(b) == 0 {
		b = []byte{0}[:0:1]
		outbuf = b
		return int64(uintptr(unsafe.Pointer(unsafe.SliceData(outbuf)))) << 32
	}
	outbuf = b
	return int64(uintptr(unsafe.Pointer(unsafe.SliceData(outbuf))))<<32 | int64(len(outbuf))
}

type field struct {
	num int
	u   uint64
	b   []byte
}

func fields(b []byte) []field {
	var out []field
	for len(b) > 0 {
		k, n := binary.Uvarint(b)
		b = b[n:]
		f := field{num: int(k >> 3)}
		switch k & 7 {
		case 0:
			f.u, n = binary.Uvarint(b)
			b = b[n:]
		case 2:
			l, n := binary.Uvarint(b)
			b = b[n:]
			f.b, b = b[:l], b[l:]
		case 1:
			b = b[8:]
		case 5:
			b = b[4:]
		}
		out = append(out, f)
	}
	return out
}

func appendString(b []byte, num int, s string) []byte {
	b = binary.AppendUvarint(b, uint64(num)<<3|2)
	b = binary.AppendUvarint(b, uint64(len(s)))
	return append(b, s...)
}

func config(fs []field, num int) map[string]string {
	m := map[string]string{}
	for _, f := range fs {
		if f.num == num {
			var k, v string
			for _, e := range fields(f.b) {
				if e.num == 1 {
					k = string(e.b)
				} else {
					v = string(e.b)
				}
			}
			m[k] = v
		}
	}
	return m
}

//go:wasmexport pinion_hook
func hook(ptr, n int32) int64 {
	fs := fields(input(ptr, n))
	var key string
	var size int64
	for _, f := range fs {
		switch f.num {
		case 3:
			key = string(f.b)
		case 4:
			size = int64(f.u)
		}
	}
	cfg := config(fs, 10)
	var out []byte
	switch {
	case strings.HasSuffix(key, ".exe"):
		out = appendString(out, 2, "executables are not allowed")
	case cfg["max"] != "" && size > int64(len(cfg["max"])*100):
		out = appendString(out, 2, "too large")
	case strings.Contains(key, "loop"):
		for {
		}
	default:
		out = append(out, 1<<3|0, 1) // allow = true
	}
	logf("hook " + key)
	return output(out)
}

//go:wasmexport pinion_transform
func transform(ptr, n int32) int64 {
	fs := fields(input(ptr, n))
	var body []byte
	var params map[string]string
	for _, f := range fs {
		if f.num == 5 {
			body = f.b
		}
	}
	params = config(fs, 6)
	s := strings.ToUpper(string(body))
	if p := params["suffix"]; p != "" {
		s += p
	}
	out := appendString(nil, 1, s)
	out = appendString(out, 2, "text/plain; charset=utf-8")
	return output(out)
}

//go:wasmexport pinion_event
func event(ptr, n int32) int64 {
	for _, f := range fields(input(ptr, n)) {
		if f.num == 1 {
			events++
			for _, e := range fields(f.b) {
				if e.num == 3 {
					logf("event " + string(e.b))
				}
			}
		}
	}
	return output(nil)
}

func main() {}
