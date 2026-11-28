// SPDX-License-Identifier: MIT OR Apache-2.0

// Package wasm is a WebAssembly interpreter written with the standard
// library only, for running Pinion plugins. It decodes and validates
// binary modules (the 2.0 core: MVP plus sign extension, non-trapping
// float-to-int conversion, bulk memory, multi-value, mutable globals and
// reference types), compiles function bodies into a compact internal form
// and interprets them with limits on instructions (fuel), memory, call
// depth and time. WASI preview 1 is provided in part (wasi.go).
package wasm

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"unicode/utf8"
)

// ValType is a value type.
type ValType byte

// Value types.
const (
	I32       ValType = 0x7f
	I64       ValType = 0x7e
	F32       ValType = 0x7d
	F64       ValType = 0x7c
	V128      ValType = 0x7b
	FuncRef   ValType = 0x70
	ExternRef ValType = 0x6f
)

func (t ValType) String() string {
	switch t {
	case I32:
		return "i32"
	case I64:
		return "i64"
	case F32:
		return "f32"
	case F64:
		return "f64"
	case V128:
		return "v128"
	case FuncRef:
		return "funcref"
	case ExternRef:
		return "externref"
	}
	return fmt.Sprintf("type(0x%x)", byte(t))
}

func isRef(t ValType) bool { return t == FuncRef || t == ExternRef }

// FuncType is a function signature.
type FuncType struct {
	Params, Results []ValType
}

func (f FuncType) String() string {
	return fmt.Sprintf("%v -> %v", f.Params, f.Results)
}

func (f FuncType) equal(g FuncType) bool {
	return bytes.Equal(valBytes(f.Params), valBytes(g.Params)) && bytes.Equal(valBytes(f.Results), valBytes(g.Results))
}

func valBytes(v []ValType) []byte {
	b := make([]byte, len(v))
	for i, t := range v {
		b[i] = byte(t)
	}
	return b
}

func (f FuncType) key() string { return string(valBytes(f.Params)) + "|" + string(valBytes(f.Results)) }

// Limits of a memory or table.
type Limits struct {
	Min    uint32
	Max    uint32
	HasMax bool
}

// TableType describes a table.
type TableType struct {
	Elem   ValType
	Limits Limits
}

// GlobalType describes a global.
type GlobalType struct {
	Type    ValType
	Mutable bool
}

// External kinds.
const (
	ExternFunc   = 0
	ExternTable  = 1
	ExternMemory = 2
	ExternGlobal = 3
)

// Import is one import.
type Import struct {
	Module, Name string
	Kind         byte
	Func         uint32 // type index
	Table        TableType
	Memory       Limits
	Global       GlobalType
}

// Export is one export.
type Export struct {
	Name  string
	Kind  byte
	Index uint32
}

// constExpr is a constant expression (global initializers, offsets).
type constExpr struct {
	op    byte
	value uint64 // constant, global index or function index
}

type global struct {
	Type GlobalType
	Init constExpr
}

// element segment modes.
const (
	segActive = iota
	segPassive
	segDeclarative
)

type elemSegment struct {
	Mode   int
	Table  uint32
	Offset constExpr
	Type   ValType
	Init   []constExpr // ref.func / ref.null / global.get
}

type dataSegment struct {
	Mode   int
	Memory uint32
	Offset constExpr
	Init   []byte
}

type code struct {
	Locals []ValType
	Body   []byte
	pos    int // offset in the module (for errors)
}

// Module is a decoded and validated module.
type Module struct {
	Types     []FuncType
	Imports   []Import
	Funcs     []uint32 // type index of each defined function
	Tables    []TableType
	Memories  []Limits
	Globals   []global
	Exports   []Export
	Start     *uint32
	Elems     []elemSegment
	Datas     []dataSegment
	DataCount *uint32
	codes     []code

	// Index spaces including imports.
	funcTypes   []uint32
	tableTypes  []TableType
	memTypes    []Limits
	globalTypes []GlobalType
	numImported struct{ funcs, tables, mems, globals int }

	compiled []*compiledFunc
	declared map[uint32]bool // functions referenced outside bodies
}

// ExportedFunc returns the type of an exported function.
func (m *Module) ExportedFunc(name string) (FuncType, bool) {
	for _, e := range m.Exports {
		if e.Name == name && e.Kind == ExternFunc {
			return m.Types[m.funcTypes[e.Index]], true
		}
	}
	return FuncType{}, false
}

// ---------------------------------------------------------------- reader

// Error is a decoding or validation error.
type Error struct {
	Offset int
	Msg    string
}

func (e *Error) Error() string { return fmt.Sprintf("wasm: %s (at byte %d)", e.Msg, e.Offset) }

type reader struct {
	b   []byte
	pos int
	off int // offset of b in the module
}

func (r *reader) fail(format string, args ...any) {
	panic(&Error{Offset: r.off + r.pos, Msg: fmt.Sprintf(format, args...)})
}

func (r *reader) eof() bool { return r.pos >= len(r.b) }

func (r *reader) byte() byte {
	if r.pos >= len(r.b) {
		r.fail("unexpected end")
	}
	c := r.b[r.pos]
	r.pos++
	return c
}

func (r *reader) bytes(n int) []byte {
	if n < 0 || r.pos+n > len(r.b) {
		r.fail("unexpected end")
	}
	s := r.b[r.pos : r.pos+n]
	r.pos += n
	return s
}

func (r *reader) u32() uint32 {
	var v uint64
	var shift uint
	for i := 0; ; i++ {
		c := r.byte()
		if i == 4 && c&0x70 != 0 {
			r.fail("integer too large")
		}
		v |= uint64(c&0x7f) << shift
		if c&0x80 == 0 {
			break
		}
		shift += 7
		if i == 4 {
			r.fail("integer representation too long")
		}
	}
	return uint32(v)
}

func (r *reader) s32() int32 {
	var v int64
	var shift uint
	var c byte
	for i := 0; ; i++ {
		c = r.byte()
		v |= int64(c&0x7f) << shift
		shift += 7
		if c&0x80 == 0 {
			if i == 4 {
				// The unused bits must be a sign extension of bit 31.
				hi := c & 0x70
				if c&0x08 != 0 {
					if hi != 0x70 {
						r.fail("integer too large")
					}
				} else if hi != 0 {
					r.fail("integer too large")
				}
			}
			break
		}
		if i == 4 {
			r.fail("integer representation too long")
		}
	}
	if shift < 64 && c&0x40 != 0 {
		v |= -1 << shift
	}
	return int32(v)
}

func (r *reader) s33() int64 {
	var v int64
	var shift uint
	var c byte
	for i := 0; ; i++ {
		c = r.byte()
		v |= int64(c&0x7f) << shift
		shift += 7
		if c&0x80 == 0 {
			break
		}
		if i == 4 {
			r.fail("integer representation too long")
		}
	}
	if shift < 64 && c&0x40 != 0 {
		v |= -1 << shift
	}
	return v
}

func (r *reader) s64() int64 {
	var v int64
	var shift uint
	var c byte
	for i := 0; ; i++ {
		c = r.byte()
		if i == 9 {
			// Only the sign bit (and its extension) may be set.
			if c&0x80 != 0 {
				r.fail("integer representation too long")
			}
			if c != 0 && c != 0x7f {
				r.fail("integer too large")
			}
		}
		v |= int64(c&0x7f) << shift
		shift += 7
		if c&0x80 == 0 {
			break
		}
	}
	if shift < 64 && c&0x40 != 0 {
		v |= -1 << shift
	}
	return v
}

func (r *reader) f32() uint32 { return binary.LittleEndian.Uint32(r.bytes(4)) }
func (r *reader) f64() uint64 { return binary.LittleEndian.Uint64(r.bytes(8)) }

func (r *reader) name() string {
	n := r.u32()
	b := r.bytes(int(n))
	if !utf8.Valid(b) {
		r.fail("malformed UTF-8 encoding")
	}
	return string(b)
}

func (r *reader) valType() ValType {
	t := ValType(r.byte())
	switch t {
	case I32, I64, F32, F64, FuncRef, ExternRef:
		return t
	case V128:
		r.fail("SIMD (v128) is not supported")
	}
	r.fail("malformed value type 0x%x", byte(t))
	return 0
}

func (r *reader) refType() ValType {
	t := ValType(r.byte())
	if t != FuncRef && t != ExternRef {
		r.fail("malformed reference type")
	}
	return t
}

func (r *reader) limits(maxAllowed uint64, what string) Limits {
	flag := r.byte()
	var l Limits
	switch flag {
	case 0:
		l.Min = r.u32()
	case 1:
		l.Min = r.u32()
		l.Max, l.HasMax = r.u32(), true
	default:
		r.fail("integer too large") // the spec's message for bad limit flags
	}
	if uint64(l.Min) > maxAllowed || (l.HasMax && uint64(l.Max) > maxAllowed) {
		r.fail("%s size must be at most %d", what, maxAllowed)
	}
	if l.HasMax && l.Max < l.Min {
		r.fail("size minimum must not be greater than maximum")
	}
	return l
}

func (r *reader) tableType() TableType {
	t := TableType{Elem: r.refType()}
	t.Limits = r.limits(math.MaxUint32, "table")
	return t
}

func (r *reader) globalType() GlobalType {
	g := GlobalType{Type: r.valType()}
	switch r.byte() {
	case 0:
	case 1:
		g.Mutable = true
	default:
		r.fail("malformed mutability")
	}
	return g
}

// constExpr reads a constant expression ending with end.
func (r *reader) constExpr() constExpr {
	var e constExpr
	e.op = r.byte()
	switch e.op {
	case 0x41:
		e.value = uint64(uint32(r.s32()))
	case 0x42:
		e.value = uint64(r.s64())
	case 0x43:
		e.value = uint64(r.f32())
	case 0x44:
		e.value = r.f64()
	case 0x23: // global.get
		e.value = uint64(r.u32())
	case 0xd0: // ref.null
		e.value = uint64(r.refType())
	case 0xd2: // ref.func
		e.value = uint64(r.u32())
	default:
		r.fail("constant expression required")
	}
	if r.byte() != 0x0b {
		r.fail("constant expression required")
	}
	return e
}

// ---------------------------------------------------------------- decode

// Decode parses and validates a binary module.
func Decode(bin []byte) (m *Module, err error) {
	defer func() {
		if p := recover(); p != nil {
			if we, ok := p.(*Error); ok {
				m, err = nil, we
				return
			}
			panic(p)
		}
	}()
	r := &reader{b: bin}
	if len(bin) < 4 || !bytes.Equal(bin[:4], []byte("\x00asm")) {
		r.fail("magic header not detected")
	}
	r.pos = 4
	if len(bin) < 8 {
		r.fail("unexpected end")
	}
	if binary.LittleEndian.Uint32(bin[4:8]) != 1 {
		r.fail("unknown binary version")
	}
	r.pos = 8
	m = &Module{declared: map[uint32]bool{}}
	var funcCount uint32
	haveFuncs, haveCode := false, false
	last := byte(0)
	order := map[byte]int{1: 1, 2: 2, 3: 3, 4: 4, 5: 5, 6: 6, 7: 7, 8: 8, 9: 9, 12: 10, 10: 11, 11: 12}
	for !r.eof() {
		id := r.byte()
		size := r.u32()
		start := r.pos
		body := r.bytes(int(size))
		sr := &reader{b: body, off: start}
		if id != 0 {
			o, ok := order[id]
			if !ok {
				r.pos = start
				r.fail("malformed section id %d", id)
			}
			if o <= order[last] && last != 0 {
				r.pos = start
				r.fail("unexpected content after last section")
			}
			last = id
		}
		switch id {
		case 0: // custom: a name and any payload
			sr.name()
			sr.pos = len(sr.b)
		case 1:
			n := sr.u32()
			for i := uint32(0); i < n; i++ {
				if sr.byte() != 0x60 {
					sr.fail("malformed function type")
				}
				var ft FuncType
				np := sr.u32()
				for j := uint32(0); j < np; j++ {
					ft.Params = append(ft.Params, sr.valType())
				}
				nr := sr.u32()
				for j := uint32(0); j < nr; j++ {
					ft.Results = append(ft.Results, sr.valType())
				}
				m.Types = append(m.Types, ft)
			}
		case 2:
			n := sr.u32()
			for i := uint32(0); i < n; i++ {
				im := Import{Module: sr.name(), Name: sr.name(), Kind: sr.byte()}
				switch im.Kind {
				case ExternFunc:
					im.Func = sr.u32()
				case ExternTable:
					im.Table = sr.tableType()
				case ExternMemory:
					im.Memory = sr.limits(65536, "memory")
				case ExternGlobal:
					im.Global = sr.globalType()
				default:
					sr.fail("malformed import kind")
				}
				m.Imports = append(m.Imports, im)
			}
		case 3:
			funcCount = sr.u32()
			haveFuncs = true
			for i := uint32(0); i < funcCount; i++ {
				m.Funcs = append(m.Funcs, sr.u32())
			}
		case 4:
			n := sr.u32()
			for i := uint32(0); i < n; i++ {
				m.Tables = append(m.Tables, sr.tableType())
			}
		case 5:
			n := sr.u32()
			for i := uint32(0); i < n; i++ {
				m.Memories = append(m.Memories, sr.limits(65536, "memory"))
			}
		case 6:
			n := sr.u32()
			for i := uint32(0); i < n; i++ {
				g := global{Type: sr.globalType()}
				g.Init = sr.constExpr()
				m.Globals = append(m.Globals, g)
			}
		case 7:
			n := sr.u32()
			seen := map[string]bool{}
			for i := uint32(0); i < n; i++ {
				e := Export{Name: sr.name(), Kind: sr.byte(), Index: sr.u32()}
				if e.Kind > 3 {
					sr.fail("malformed export kind")
				}
				if seen[e.Name] {
					sr.fail("duplicate export name")
				}
				seen[e.Name] = true
				m.Exports = append(m.Exports, e)
			}
		case 8:
			s := sr.u32()
			m.Start = &s
		case 9:
			n := sr.u32()
			for i := uint32(0); i < n; i++ {
				m.Elems = append(m.Elems, sr.elemSegment())
			}
		case 12:
			c := sr.u32()
			m.DataCount = &c
		case 10:
			n := sr.u32()
			haveCode = true
			if n != funcCount {
				sr.fail("function and code section have inconsistent lengths")
			}
			for i := uint32(0); i < n; i++ {
				sz := sr.u32()
				cstart := sr.pos
				cb := sr.bytes(int(sz))
				cr := &reader{b: cb, off: sr.off + cstart}
				var locals []ValType
				ng := cr.u32()
				total := uint64(0)
				for j := uint32(0); j < ng; j++ {
					cnt := cr.u32()
					total += uint64(cnt)
					if total > 50000 {
						cr.fail("too many locals")
					}
					t := cr.valType()
					for k := uint32(0); k < cnt; k++ {
						locals = append(locals, t)
					}
				}
				m.codes = append(m.codes, code{Locals: locals, Body: cb[cr.pos:], pos: cr.off + cr.pos})
			}
		case 11:
			n := sr.u32()
			if m.DataCount != nil && *m.DataCount != n {
				sr.fail("data count and data section have inconsistent lengths")
			}
			for i := uint32(0); i < n; i++ {
				var d dataSegment
				flag := sr.u32()
				switch flag {
				case 0:
					d.Offset = sr.constExpr()
				case 1:
					d.Mode = segPassive
				case 2:
					d.Memory = sr.u32()
					d.Offset = sr.constExpr()
				default:
					sr.fail("malformed data segment flags")
				}
				d.Init = sr.bytes(int(sr.u32()))
				m.Datas = append(m.Datas, d)
			}
		}
		if !sr.eof() {
			sr.fail("section size mismatch")
		}
	}
	if haveFuncs && funcCount > 0 && !haveCode {
		r.fail("function and code section have inconsistent lengths")
	}
	if !haveFuncs && haveCode && len(m.codes) > 0 {
		r.fail("function and code section have inconsistent lengths")
	}
	if m.DataCount != nil && int(*m.DataCount) != len(m.Datas) {
		r.fail("data count and data section have inconsistent lengths")
	}
	m.validate()
	return m, nil
}

func (r *reader) elemSegment() elemSegment {
	flag := r.u32()
	if flag > 7 {
		r.fail("malformed elements segment kind")
	}
	var s elemSegment
	s.Type = FuncRef
	switch {
	case flag&1 == 0:
		s.Mode = segActive
		if flag&2 != 0 {
			s.Table = r.u32()
		}
		s.Offset = r.constExpr()
	case flag&2 != 0:
		s.Mode = segDeclarative
	default:
		s.Mode = segPassive
	}
	exprs := flag&4 != 0
	if flag&3 != 0 { // explicit element kind or type
		if exprs {
			s.Type = r.refType()
		} else if r.byte() != 0 {
			r.fail("malformed element kind")
		}
	}
	n := r.u32()
	for i := uint32(0); i < n; i++ {
		if exprs {
			s.Init = append(s.Init, r.constExpr())
		} else {
			s.Init = append(s.Init, constExpr{op: 0xd2, value: uint64(r.u32())})
		}
	}
	return s
}

// errValidation is returned by validate (wrapped in *Error).
var errValidation = errors.New("invalid module")
