// SPDX-License-Identifier: MIT OR Apache-2.0

package wasm

import (
	"fmt"
)

// Internal opcodes: single-byte wasm opcodes keep their value; 0xFC xx
// becomes 0x100+xx; control flow uses the ops below.
const (
	opBr           = 0x200 + iota // x=target pc, y=arity, z=height
	opBrIf                        // same
	opBrTable                     // x=index into brTables
	opIfFalse                     // x=target pc (pops the condition)
	opJump                        // x=target pc
	opReturn                      // y=arity
	opCall                        // x=function index
	opCallIndirect                // x=type index, y=table index
	opUnreachable
	opSelect
	opDrop
	opLocalGet // x=slot
	opLocalSet
	opLocalTee
	opGlobalGet // x=global index
	opGlobalSet
	opConst // z=value (any type)
	opRefNull
	opRefIsNull
	opRefFunc // x=function index
	opNop
)

const fc = 0x100

type instr struct {
	op uint16
	x  uint32
	y  uint32
	z  uint64
}

type brTarget struct {
	pc     uint32
	arity  uint32
	height uint32
}

type compiledFunc struct {
	typ       FuncType
	numLocals int // params + locals
	maxHeight int // slots above fp
	code      []instr
	brTables  [][]brTarget
	localZero int // locals to zero (numLocals - params)
}

const unknown ValType = 0

type ctrlFrame struct {
	op          byte // 0x02 block, 0x03 loop, 0x04 if, 0 function
	start, end  []ValType
	height      int
	unreachable bool
	startPC     int
	fixups      []int
	tableFixups [][2]int // br_table entries (table, index) to patch at end
	ifFix       int
	hasElse     bool
}

type compiler struct {
	m       *Module
	r       *reader
	locals  []ValType
	vals    []ValType
	ctrls   []ctrlFrame
	out     []instr
	tables  [][]brTarget
	max     int
	nlocals int
}

func (c *compiler) fail(format string, args ...any) { c.r.fail(format, args...) }

func (c *compiler) push(t ValType) {
	c.vals = append(c.vals, t)
	if h := c.nlocals + len(c.vals); h > c.max {
		c.max = h
	}
}

func (c *compiler) pop() ValType {
	f := &c.ctrls[len(c.ctrls)-1]
	if len(c.vals) == f.height {
		if f.unreachable {
			return unknown
		}
		c.fail("type mismatch")
	}
	t := c.vals[len(c.vals)-1]
	c.vals = c.vals[:len(c.vals)-1]
	return t
}

func (c *compiler) popExpect(want ValType) ValType {
	got := c.pop()
	if got != want && got != unknown && want != unknown {
		c.fail("type mismatch")
	}
	if got == unknown {
		return want
	}
	return got
}

func (c *compiler) popVals(ts []ValType) {
	for i := len(ts) - 1; i >= 0; i-- {
		c.popExpect(ts[i])
	}
}

func (c *compiler) pushVals(ts []ValType) {
	for _, t := range ts {
		c.push(t)
	}
}

func (c *compiler) pushCtrl(op byte, in, out []ValType) {
	c.ctrls = append(c.ctrls, ctrlFrame{op: op, start: in, end: out, height: len(c.vals), startPC: len(c.out)})
	c.pushVals(in)
}

func (c *compiler) popCtrl() ctrlFrame {
	if len(c.ctrls) == 0 {
		c.fail("type mismatch")
	}
	f := c.ctrls[len(c.ctrls)-1]
	c.popVals(f.end)
	if len(c.vals) != f.height {
		c.fail("type mismatch")
	}
	c.ctrls = c.ctrls[:len(c.ctrls)-1]
	return f
}

func labelTypes(f *ctrlFrame) []ValType {
	if f.op == 0x03 {
		return f.start
	}
	return f.end
}

func (c *compiler) setUnreachable() {
	f := &c.ctrls[len(c.ctrls)-1]
	c.vals = c.vals[:f.height]
	f.unreachable = true
}

func (c *compiler) emit(in instr) int {
	c.out = append(c.out, in)
	return len(c.out) - 1
}

// branch emits a branch (op opBr or opBrIf) to label depth l.
func (c *compiler) branchTarget(l uint32) (brTarget, *ctrlFrame, int) {
	if int(l) >= len(c.ctrls) {
		c.fail("unknown label")
	}
	f := &c.ctrls[len(c.ctrls)-1-int(l)]
	t := brTarget{arity: uint32(len(labelTypes(f))), height: uint32(c.nlocals + f.height)}
	if f.op == 0x03 {
		t.pc = uint32(f.startPC)
	}
	return t, f, len(c.ctrls) - 1 - int(l)
}

func (c *compiler) blockType() ([]ValType, []ValType) {
	b := c.r.b[c.r.pos]
	switch {
	case b == 0x40:
		c.r.pos++
		return nil, nil
	case b == byte(I32) || b == byte(I64) || b == byte(F32) || b == byte(F64) || b == byte(FuncRef) || b == byte(ExternRef):
		c.r.pos++
		return nil, []ValType{ValType(b)}
	}
	idx := c.r.s33()
	if idx < 0 || int(idx) >= len(c.m.Types) {
		c.fail("unknown type")
	}
	ft := c.m.Types[idx]
	return ft.Params, ft.Results
}

func (c *compiler) memarg(natural uint32) uint64 {
	align := c.r.u32()
	off := c.r.u32()
	if len(c.m.memTypes) == 0 {
		c.fail("unknown memory 0")
	}
	if align >= 32 || 1<<align > natural {
		c.fail("alignment must not be larger than natural")
	}
	return uint64(off)
}

func (c *compiler) needMemory() {
	if len(c.m.memTypes) == 0 {
		c.fail("unknown memory 0")
	}
}

func (c *compiler) table(idx uint32) TableType {
	if int(idx) >= len(c.m.tableTypes) {
		c.fail("unknown table %d", idx)
	}
	return c.m.tableTypes[idx]
}

func (c *compiler) needDataCount(idx uint32) {
	if c.m.DataCount == nil {
		c.fail("data count section required")
	}
	if idx >= *c.m.DataCount {
		c.fail("unknown data segment %d", idx)
	}
}

// unop/binop/cvt signatures.
func numericSig(op byte) (in []ValType, out ValType, ok bool) {
	i32, i64, f32, f64 := I32, I64, F32, F64
	switch {
	case op == 0x45:
		return []ValType{i32}, i32, true
	case op >= 0x46 && op <= 0x4f:
		return []ValType{i32, i32}, i32, true
	case op == 0x50:
		return []ValType{i64}, i32, true
	case op >= 0x51 && op <= 0x5a:
		return []ValType{i64, i64}, i32, true
	case op >= 0x5b && op <= 0x60:
		return []ValType{f32, f32}, i32, true
	case op >= 0x61 && op <= 0x66:
		return []ValType{f64, f64}, i32, true
	case op >= 0x67 && op <= 0x69:
		return []ValType{i32}, i32, true
	case op >= 0x6a && op <= 0x78:
		return []ValType{i32, i32}, i32, true
	case op >= 0x79 && op <= 0x7b:
		return []ValType{i64}, i64, true
	case op >= 0x7c && op <= 0x8a:
		return []ValType{i64, i64}, i64, true
	case op >= 0x8b && op <= 0x91:
		return []ValType{f32}, f32, true
	case op >= 0x92 && op <= 0x98:
		return []ValType{f32, f32}, f32, true
	case op >= 0x99 && op <= 0x9f:
		return []ValType{f64}, f64, true
	case op >= 0xa0 && op <= 0xa6:
		return []ValType{f64, f64}, f64, true
	}
	cvt := map[byte][2]ValType{
		0xa7: {i64, i32}, 0xa8: {f32, i32}, 0xa9: {f32, i32}, 0xaa: {f64, i32}, 0xab: {f64, i32},
		0xac: {i32, i64}, 0xad: {i32, i64}, 0xae: {f32, i64}, 0xaf: {f32, i64}, 0xb0: {f64, i64}, 0xb1: {f64, i64},
		0xb2: {i32, f32}, 0xb3: {i32, f32}, 0xb4: {i64, f32}, 0xb5: {i64, f32}, 0xb6: {f64, f32},
		0xb7: {i32, f64}, 0xb8: {i32, f64}, 0xb9: {i64, f64}, 0xba: {i64, f64}, 0xbb: {f32, f64},
		0xbc: {f32, i32}, 0xbd: {f64, i64}, 0xbe: {i32, f32}, 0xbf: {i64, f64},
		0xc0: {i32, i32}, 0xc1: {i32, i32}, 0xc2: {i64, i64}, 0xc3: {i64, i64}, 0xc4: {i64, i64},
	}
	if s, ok := cvt[op]; ok {
		return []ValType{s[0]}, s[1], true
	}
	return nil, 0, false
}

var loadNatural = map[byte]struct {
	size uint32
	t    ValType
}{
	0x28: {4, I32}, 0x29: {8, I64}, 0x2a: {4, F32}, 0x2b: {8, F64},
	0x2c: {1, I32}, 0x2d: {1, I32}, 0x2e: {2, I32}, 0x2f: {2, I32},
	0x30: {1, I64}, 0x31: {1, I64}, 0x32: {2, I64}, 0x33: {2, I64}, 0x34: {4, I64}, 0x35: {4, I64},
}

var storeNatural = map[byte]struct {
	size uint32
	t    ValType
}{
	0x36: {4, I32}, 0x37: {8, I64}, 0x38: {4, F32}, 0x39: {8, F64},
	0x3a: {1, I32}, 0x3b: {2, I32}, 0x3c: {1, I64}, 0x3d: {2, I64}, 0x3e: {4, I64},
}

func (m *Module) compileFunc(idx int) *compiledFunc {
	cd := m.codes[idx]
	ft := m.Types[m.Funcs[idx]]
	c := &compiler{m: m, r: &reader{b: cd.Body, off: cd.pos}}
	c.locals = append(append([]ValType(nil), ft.Params...), cd.Locals...)
	c.nlocals = len(c.locals)
	c.max = c.nlocals
	c.ctrls = []ctrlFrame{{op: 0, end: ft.Results, height: 0}}
	r := c.r
	for {
		if r.eof() {
			if len(c.ctrls) > 0 {
				c.fail("unexpected end of section or function")
			}
			break
		}
		if len(c.ctrls) == 0 {
			c.fail("section size mismatch")
		}
		op := r.byte()
		switch op {
		case 0x00: // unreachable
			c.emit(instr{op: opUnreachable})
			c.setUnreachable()
		case 0x01: // nop
		case 0x02, 0x03: // block, loop
			in, out := c.blockType()
			c.popVals(in)
			c.pushCtrl(op, in, out)
		case 0x04: // if
			in, out := c.blockType()
			c.popExpect(I32)
			c.popVals(in)
			c.pushCtrl(op, in, out)
			f := &c.ctrls[len(c.ctrls)-1]
			f.ifFix = c.emit(instr{op: opIfFalse})
		case 0x05: // else
			f := &c.ctrls[len(c.ctrls)-1]
			if f.op != 0x04 || f.hasElse {
				c.fail("else without if")
			}
			c.popVals(f.end)
			if len(c.vals) != f.height {
				c.fail("type mismatch")
			}
			f.fixups = append(f.fixups, c.emit(instr{op: opJump}))
			c.out[f.ifFix].x = uint32(len(c.out))
			f.hasElse = true
			f.unreachable = false
			c.pushVals(f.start)
		case 0x0b: // end
			f := c.popCtrl()
			if f.op == 0x04 && !f.hasElse {
				// if without else: the params pass through.
				if len(f.start) != len(f.end) {
					c.fail("type mismatch")
				}
				for i := range f.start {
					if f.start[i] != f.end[i] {
						c.fail("type mismatch")
					}
				}
				c.out[f.ifFix].x = uint32(len(c.out))
			}
			if f.op == 0 {
				for _, fx := range f.fixups {
					c.out[fx].x = uint32(len(c.out))
				}
				for _, tf := range f.tableFixups {
					c.tables[tf[0]][tf[1]].pc = uint32(len(c.out))
				}
				c.emit(instr{op: opReturn, y: uint32(len(f.end))})
				if !r.eof() {
					c.fail("section size mismatch")
				}
				return &compiledFunc{typ: ft, numLocals: c.nlocals, maxHeight: c.max + 4, code: c.out, brTables: c.tables,
					localZero: c.nlocals - len(ft.Params)}
			}
			for _, fx := range f.fixups {
				c.out[fx].x = uint32(len(c.out))
			}
			for _, tf := range f.tableFixups {
				c.tables[tf[0]][tf[1]].pc = uint32(len(c.out))
			}
			c.pushVals(f.end)
		case 0x0c, 0x0d: // br, br_if
			l := r.u32()
			t, _, depth := c.branchTarget(l)
			if op == 0x0d {
				c.popExpect(I32)
			}
			f := &c.ctrls[depth]
			lt := labelTypes(f)
			c.popVals(lt)
			code := uint16(opBr)
			if op == 0x0d {
				code = opBrIf
			}
			at := c.emit(instr{op: code, x: t.pc, y: t.arity, z: uint64(t.height)})
			if f.op != 0x03 {
				f.fixups = append(f.fixups, at)
			}
			if op == 0x0c {
				c.setUnreachable()
			} else {
				c.pushVals(lt)
			}
		case 0x0e: // br_table
			n := r.u32()
			if n > 1<<20 {
				c.fail("br_table too large")
			}
			labels := make([]uint32, n+1)
			for i := range labels {
				labels[i] = r.u32()
			}
			c.popExpect(I32)
			def := labels[n]
			_, df, _ := c.branchTarget(def)
			arity := len(labelTypes(df))
			ti := len(c.tables)
			c.tables = append(c.tables, make([]brTarget, len(labels)))
			c.emit(instr{op: opBrTable, x: uint32(ti)})
			for i, l := range labels {
				t, f, _ := c.branchTarget(l)
				lt := labelTypes(f)
				if len(lt) != arity {
					c.fail("type mismatch")
				}
				// Check the operand types against every label.
				saved := append([]ValType(nil), c.vals...)
				c.popVals(lt)
				c.vals = saved
				c.tables[ti][i] = t
				if f.op != 0x03 {
					f.tableFixups = append(f.tableFixups, [2]int{ti, i})
				}
			}
			c.popVals(labelTypes(df))
			c.setUnreachable()
		case 0x0f: // return
			c.popVals(c.ctrls[0].end)
			c.emit(instr{op: opReturn, y: uint32(len(c.ctrls[0].end))})
			c.setUnreachable()
		case 0x10: // call
			fi := r.u32()
			if int(fi) >= len(m.funcTypes) {
				c.fail("unknown function %d", fi)
			}
			ft := m.Types[m.funcTypes[fi]]
			c.popVals(ft.Params)
			c.emit(instr{op: opCall, x: fi})
			c.pushVals(ft.Results)
		case 0x11: // call_indirect
			ti := r.u32()
			tab := r.u32()
			if int(ti) >= len(m.Types) {
				c.fail("unknown type")
			}
			if c.table(tab).Elem != FuncRef {
				c.fail("type mismatch")
			}
			c.popExpect(I32)
			ft := m.Types[ti]
			c.popVals(ft.Params)
			c.emit(instr{op: opCallIndirect, x: ti, y: tab})
			c.pushVals(ft.Results)
		case 0x1a: // drop
			c.pop()
			c.emit(instr{op: opDrop})
		case 0x1b: // select
			c.popExpect(I32)
			t1 := c.pop()
			t2 := c.pop()
			if isRef(t1) || isRef(t2) {
				c.fail("type mismatch")
			}
			if t1 != t2 && t1 != unknown && t2 != unknown {
				c.fail("type mismatch")
			}
			if t1 == unknown {
				t1 = t2
			}
			c.emit(instr{op: opSelect})
			c.push(t1)
		case 0x1c: // select t*
			n := r.u32()
			if n != 1 {
				c.fail("invalid result arity")
			}
			t := r.valType()
			c.popExpect(I32)
			c.popExpect(t)
			c.popExpect(t)
			c.emit(instr{op: opSelect})
			c.push(t)
		case 0x20, 0x21, 0x22: // local.get/set/tee
			li := r.u32()
			if int(li) >= len(c.locals) {
				c.fail("unknown local %d", li)
			}
			t := c.locals[li]
			switch op {
			case 0x20:
				c.emit(instr{op: opLocalGet, x: li})
				c.push(t)
			case 0x21:
				c.popExpect(t)
				c.emit(instr{op: opLocalSet, x: li})
			default:
				c.popExpect(t)
				c.emit(instr{op: opLocalTee, x: li})
				c.push(t)
			}
		case 0x23, 0x24: // global.get/set
			gi := r.u32()
			if int(gi) >= len(m.globalTypes) {
				c.fail("unknown global %d", gi)
			}
			g := m.globalTypes[gi]
			if op == 0x23 {
				c.emit(instr{op: opGlobalGet, x: gi})
				c.push(g.Type)
			} else {
				if !g.Mutable {
					c.fail("global is immutable")
				}
				c.popExpect(g.Type)
				c.emit(instr{op: opGlobalSet, x: gi})
			}
		case 0x25, 0x26: // table.get/set
			ti := r.u32()
			tt := c.table(ti)
			if op == 0x25 {
				c.popExpect(I32)
				c.emit(instr{op: uint16(op), x: ti})
				c.push(tt.Elem)
			} else {
				c.popExpect(tt.Elem)
				c.popExpect(I32)
				c.emit(instr{op: uint16(op), x: ti})
			}
		case 0x3f, 0x40: // memory.size/grow
			if r.byte() != 0 {
				c.fail("zero byte expected")
			}
			c.needMemory()
			if op == 0x40 {
				c.popExpect(I32)
			}
			c.emit(instr{op: uint16(op)})
			c.push(I32)
		case 0x41:
			c.emit(instr{op: opConst, z: uint64(uint32(r.s32()))})
			c.push(I32)
		case 0x42:
			c.emit(instr{op: opConst, z: uint64(r.s64())})
			c.push(I64)
		case 0x43:
			c.emit(instr{op: opConst, z: uint64(r.f32())})
			c.push(F32)
		case 0x44:
			c.emit(instr{op: opConst, z: r.f64()})
			c.push(F64)
		case 0xd0: // ref.null
			t := r.refType()
			c.emit(instr{op: opRefNull})
			c.push(t)
		case 0xd1: // ref.is_null
			t := c.pop()
			if t != unknown && !isRef(t) {
				c.fail("type mismatch")
			}
			c.emit(instr{op: opRefIsNull})
			c.push(I32)
		case 0xd2: // ref.func
			fi := r.u32()
			if int(fi) >= len(m.funcTypes) {
				c.fail("unknown function %d", fi)
			}
			if !m.declared[fi] {
				c.fail("undeclared function reference")
			}
			c.emit(instr{op: opRefFunc, x: fi})
			c.push(FuncRef)
		case 0xfc:
			sub := r.u32()
			c.compileFC(sub)
		default:
			if l, ok := loadNatural[op]; ok {
				off := c.memarg(l.size)
				c.popExpect(I32)
				c.emit(instr{op: uint16(op), z: off})
				c.push(l.t)
				continue
			}
			if s, ok := storeNatural[op]; ok {
				off := c.memarg(s.size)
				c.popExpect(s.t)
				c.popExpect(I32)
				c.emit(instr{op: uint16(op), z: off})
				continue
			}
			if in, out, ok := numericSig(op); ok {
				c.popVals(in)
				c.emit(instr{op: uint16(op)})
				c.push(out)
				continue
			}
			c.fail("illegal opcode 0x%x", op)
		}
	}
	c.fail("unexpected end")
	return nil
}

func (c *compiler) compileFC(sub uint32) {
	r := c.r
	switch {
	case sub <= 7: // trunc_sat
		in := map[uint32]ValType{0: F32, 1: F32, 2: F64, 3: F64, 4: F32, 5: F32, 6: F64, 7: F64}[sub]
		out := I32
		if sub >= 4 {
			out = I64
		}
		c.popExpect(in)
		c.emit(instr{op: fc + uint16(sub)})
		c.push(out)
	case sub == 8: // memory.init
		di := r.u32()
		if r.byte() != 0 {
			c.fail("zero byte expected")
		}
		c.needMemory()
		c.needDataCount(di)
		c.popExpect(I32)
		c.popExpect(I32)
		c.popExpect(I32)
		c.emit(instr{op: fc + 8, x: di})
	case sub == 9: // data.drop
		di := r.u32()
		c.needDataCount(di)
		c.emit(instr{op: fc + 9, x: di})
	case sub == 10: // memory.copy
		if r.byte() != 0 || r.byte() != 0 {
			c.fail("zero byte expected")
		}
		c.needMemory()
		c.popExpect(I32)
		c.popExpect(I32)
		c.popExpect(I32)
		c.emit(instr{op: fc + 10})
	case sub == 11: // memory.fill
		if r.byte() != 0 {
			c.fail("zero byte expected")
		}
		c.needMemory()
		c.popExpect(I32)
		c.popExpect(I32)
		c.popExpect(I32)
		c.emit(instr{op: fc + 11})
	case sub == 12: // table.init
		ei := r.u32()
		ti := r.u32()
		tt := c.table(ti)
		if int(ei) >= len(c.m.Elems) {
			c.fail("unknown elem segment %d", ei)
		}
		if c.m.Elems[ei].Type != tt.Elem {
			c.fail("type mismatch")
		}
		c.popExpect(I32)
		c.popExpect(I32)
		c.popExpect(I32)
		c.emit(instr{op: fc + 12, x: ei, y: ti})
	case sub == 13: // elem.drop
		ei := r.u32()
		if int(ei) >= len(c.m.Elems) {
			c.fail("unknown elem segment %d", ei)
		}
		c.emit(instr{op: fc + 13, x: ei})
	case sub == 14: // table.copy
		dst := r.u32()
		src := r.u32()
		if c.table(dst).Elem != c.table(src).Elem {
			c.fail("type mismatch")
		}
		c.popExpect(I32)
		c.popExpect(I32)
		c.popExpect(I32)
		c.emit(instr{op: fc + 14, x: dst, y: src})
	case sub == 15: // table.grow
		ti := r.u32()
		tt := c.table(ti)
		c.popExpect(I32)
		c.popExpect(tt.Elem)
		c.emit(instr{op: fc + 15, x: ti})
		c.push(I32)
	case sub == 16: // table.size
		ti := r.u32()
		c.table(ti)
		c.emit(instr{op: fc + 16, x: ti})
		c.push(I32)
	case sub == 17: // table.fill
		ti := r.u32()
		tt := c.table(ti)
		c.popExpect(I32)
		c.popExpect(tt.Elem)
		c.popExpect(I32)
		c.emit(instr{op: fc + 17, x: ti})
	default:
		c.fail("illegal opcode 0xfc %d", sub)
	}
}

// ---------------------------------------------------------------- module validation

func (m *Module) validate() {
	r := &reader{}
	for _, im := range m.Imports {
		switch im.Kind {
		case ExternFunc:
			if int(im.Func) >= len(m.Types) {
				r.fail("unknown type")
			}
			m.funcTypes = append(m.funcTypes, im.Func)
			m.numImported.funcs++
		case ExternTable:
			m.tableTypes = append(m.tableTypes, im.Table)
			m.numImported.tables++
		case ExternMemory:
			m.memTypes = append(m.memTypes, im.Memory)
			m.numImported.mems++
		case ExternGlobal:
			m.globalTypes = append(m.globalTypes, im.Global)
			m.numImported.globals++
		}
	}
	for _, t := range m.Funcs {
		if int(t) >= len(m.Types) {
			r.fail("unknown type")
		}
		m.funcTypes = append(m.funcTypes, t)
	}
	m.tableTypes = append(m.tableTypes, m.Tables...)
	m.memTypes = append(m.memTypes, m.Memories...)
	if len(m.memTypes) > 1 {
		r.fail("multiple memories")
	}
	// Functions referenced from outside function bodies may be used by
	// ref.func.
	for _, e := range m.Exports {
		if e.Kind == ExternFunc {
			m.declared[e.Index] = true
		}
	}
	for _, s := range m.Elems {
		for _, e := range s.Init {
			if e.op == 0xd2 {
				m.declared[uint32(e.value)] = true
			}
		}
	}
	for _, g := range m.Globals {
		if g.Init.op == 0xd2 {
			m.declared[uint32(g.Init.value)] = true
		}
	}
	for _, g := range m.Globals {
		m.checkConst(g.Init, g.Type.Type, m.numImported.globals)
		m.globalTypes = append(m.globalTypes, g.Type)
	}
	for _, e := range m.Exports {
		var n int
		switch e.Kind {
		case ExternFunc:
			n = len(m.funcTypes)
		case ExternTable:
			n = len(m.tableTypes)
		case ExternMemory:
			n = len(m.memTypes)
		case ExternGlobal:
			n = len(m.globalTypes)
		}
		if int(e.Index) >= n {
			r.fail("unknown %s %d", [...]string{"function", "table", "memory", "global"}[e.Kind], e.Index)
		}
	}
	if m.Start != nil {
		if int(*m.Start) >= len(m.funcTypes) {
			r.fail("unknown function")
		}
		ft := m.Types[m.funcTypes[*m.Start]]
		if len(ft.Params) != 0 || len(ft.Results) != 0 {
			r.fail("start function")
		}
	}
	for _, s := range m.Elems {
		for _, e := range s.Init {
			m.checkConst(e, s.Type, len(m.globalTypes))
		}
		if s.Mode == segActive {
			if int(s.Table) >= len(m.tableTypes) {
				r.fail("unknown table %d", s.Table)
			}
			if m.tableTypes[s.Table].Elem != s.Type {
				r.fail("type mismatch")
			}
			m.checkConst(s.Offset, I32, m.numImported.globals)
		}
	}
	for _, d := range m.Datas {
		if d.Mode == segActive {
			if int(d.Memory) >= len(m.memTypes) {
				r.fail("unknown memory %d", d.Memory)
			}
			m.checkConst(d.Offset, I32, m.numImported.globals)
		}
	}
	m.compiled = make([]*compiledFunc, len(m.codes))
	for i := range m.codes {
		m.compiled[i] = m.compileFunc(i)
	}
}

func (m *Module) checkConst(e constExpr, want ValType, globals int) {
	r := &reader{}
	var got ValType
	switch e.op {
	case 0x41:
		got = I32
	case 0x42:
		got = I64
	case 0x43:
		got = F32
	case 0x44:
		got = F64
	case 0x23:
		if int(e.value) >= globals || int(e.value) >= len(m.globalTypes) {
			r.fail("unknown global %d", e.value)
		}
		g := m.globalTypes[e.value]
		if g.Mutable {
			r.fail("constant expression required")
		}
		got = g.Type
	case 0xd0:
		got = ValType(e.value)
	case 0xd2:
		if int(e.value) >= len(m.funcTypes) {
			r.fail("unknown function %d", e.value)
		}
		got = FuncRef
	}
	if got != want {
		r.fail("type mismatch")
	}
}

func (f *compiledFunc) String() string { return fmt.Sprintf("func %v (%d instrs)", f.typ, len(f.code)) }
