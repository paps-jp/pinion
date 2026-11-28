// SPDX-License-Identifier: MIT OR Apache-2.0

package wasm

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"math/bits"
)

type frame struct {
	f  *funcInst
	pc int
	fp int
}

type machine struct {
	in     *Instance
	stack  []uint64
	frames []frame
	fuel   int64
	start  int64
	limit  bool
	busy   bool
}

func (m *machine) reset(fuel int64) {
	if m.stack == nil {
		m.stack = make([]uint64, 1024)
	}
	m.frames = m.frames[:0]
	m.limit = fuel > 0
	if !m.limit {
		fuel = math.MaxInt64
	}
	m.fuel, m.start = fuel, fuel
}

func (m *machine) used() int64 { return m.start - m.fuel }

func (m *machine) grow(need int) {
	if need <= len(m.stack) {
		return
	}
	if need > 64<<20 {
		trap(TrapCallStack)
	}
	n := make([]uint64, max(need, 2*len(m.stack)))
	copy(n, m.stack)
	m.stack = n
}

// invoke runs f with its arguments at stack[0:nargs] and returns the
// number of results now at stack[0:].
func (m *machine) invoke(ctx context.Context, f *funcInst, nargs int) int {
	if f.host != nil {
		n := max(len(f.typ.Params), len(f.typ.Results))
		m.grow(n)
		m.callHost(ctx, m.in, f, m.stack[:n])
		return len(f.typ.Results)
	}
	m.grow(f.code.maxHeight + 16)
	clear(m.stack[nargs:f.code.numLocals])
	m.run(ctx, f, 0)
	return len(f.typ.Results)
}

func (m *machine) callHost(ctx context.Context, in *Instance, f *funcInst, s []uint64) {
	if err := f.host.Fn(&Caller{Instance: in, Context: ctx}, s); err != nil {
		switch err.(type) {
		case *Trap, *ErrExit:
			panic(err)
		}
		panic(hostError{err})
	}
}

func b2u(b bool) uint64 {
	if b {
		return 1
	}
	return 0
}

func f32(v uint64) float32   { return math.Float32frombits(uint32(v)) }
func f64(v uint64) float64   { return math.Float64frombits(v) }
func pf32(f float32) uint64  { return uint64(math.Float32bits(f)) }
func pf64(f float64) uint64  { return math.Float64bits(f) }
func canonNaN32() uint64     { return 0x7fc00000 }
func canonNaN64() uint64     { return 0x7ff8000000000000 }
func isNaN32(v uint64) bool  { return f32(v) != f32(v) }
func isNaN64(v uint64) bool  { return f64(v) != f64(v) }
func sext8(v uint64) uint64  { return uint64(int64(int8(v))) }
func sext16(v uint64) uint64 { return uint64(int64(int16(v))) }
func sext32(v uint64) uint64 { return uint64(int64(int32(v))) }
func u32(v uint64) uint64    { return uint64(uint32(v)) }
func i32of(v int32) uint64   { return uint64(uint32(v)) }
func i32sext8(v uint64) uint64 {
	return uint64(uint32(int32(int8(v))))
}
func i32sext16(v uint64) uint64 { return uint64(uint32(int32(int16(v)))) }

func fmin(a, b float64) (float64, bool) {
	if a != a || b != b {
		return 0, false
	}
	if a == 0 && b == 0 {
		if math.Signbit(a) {
			return a, true
		}
		return b, true
	}
	if a < b {
		return a, true
	}
	return b, true
}

func fmax(a, b float64) (float64, bool) {
	if a != a || b != b {
		return 0, false
	}
	if a == 0 && b == 0 {
		if math.Signbit(a) {
			return b, true
		}
		return a, true
	}
	if a > b {
		return a, true
	}
	return b, true
}

func truncS32(f float64) uint64 {
	if f != f {
		trap(TrapConversion)
	}
	if f <= -2147483649.0 || f >= 2147483648.0 {
		trap(TrapOverflow)
	}
	return i32of(int32(f))
}

func truncU32(f float64) uint64 {
	if f != f {
		trap(TrapConversion)
	}
	if f <= -1.0 || f >= 4294967296.0 {
		trap(TrapOverflow)
	}
	return uint64(uint32(f))
}

func truncS64(f float64) uint64 {
	if f != f {
		trap(TrapConversion)
	}
	if f < -9223372036854775808.0 || f >= 9223372036854775808.0 {
		trap(TrapOverflow)
	}
	return uint64(int64(f))
}

func truncU64(f float64) uint64 {
	if f != f {
		trap(TrapConversion)
	}
	if f <= -1.0 || f >= 18446744073709551616.0 {
		trap(TrapOverflow)
	}
	return uint64(f)
}

func satS32(f float64) uint64 {
	switch {
	case f != f:
		return 0
	case f <= -2147483648.0:
		return i32of(math.MinInt32)
	case f >= 2147483647.0:
		return i32of(math.MaxInt32)
	}
	return i32of(int32(f))
}

func satU32(f float64) uint64 {
	switch {
	case f != f || f <= 0:
		return 0
	case f >= 4294967295.0:
		return math.MaxUint32
	}
	return uint64(uint32(f))
}

func satS64(f float64) uint64 {
	switch {
	case f != f:
		return 0
	case f <= -9223372036854775808.0:
		return 1 << 63
	case f >= 9223372036854775808.0:
		return math.MaxInt64
	}
	return uint64(int64(f))
}

func satU64(f float64) uint64 {
	switch {
	case f != f || f <= 0:
		return 0
	case f >= 18446744073709551616.0:
		return math.MaxUint64
	}
	return uint64(f)
}

// u64ToF32 converts with a single rounding (a direct conversion may round
// twice through float64).
func u64ToF32(v uint64) float32 {
	if v < 1<<53 {
		return float32(v)
	}
	// Keep a sticky bit so the float64 step is exact enough.
	shift := 64 - bits.LeadingZeros64(v) - 53
	lost := v & (1<<shift - 1)
	w := v >> shift
	if lost != 0 {
		w |= 1
	}
	return float32(math.Ldexp(float64(w), shift))
}

func i64ToF32(v int64) float32 {
	if v >= 0 {
		return u64ToF32(uint64(v))
	}
	if v == math.MinInt64 {
		return -9223372036854775808.0
	}
	return -u64ToF32(uint64(-v))
}

func (m *machine) run(ctx context.Context, entry *funcInst, fp int) {
	in := entry.inst // an exported function may belong to another instance
	store := in.store
	intr := &m.in.interrupt
	maxDepth := m.in.cfg.MaxCallDepth
	f := entry
	code := f.code.code
	pc := 0
	st := m.stack
	sp := fp + f.code.numLocals
	base := len(m.frames)
	fuel := m.fuel
	defer func() { m.fuel = fuel }()
	mem := in.mem
	memBounds := func(ea, size uint64) {
		if mem == nil || ea+size > uint64(len(mem.data)) {
			trap(TrapMemory)
		}
	}
	for {
		fuel--
		if fuel < 0 {
			fuel = 0
			trap(TrapFuel)
		}
		ins := &code[pc]
		pc++
		switch ins.op {
		case opNop:
		case opUnreachable:
			trap(TrapUnreachable)
		case opBr:
			if int(ins.x) < pc && intr.Load() {
				trap(TrapInterrupted)
			}
			ar := int(ins.y)
			h := fp + int(ins.z)
			copy(st[h:h+ar], st[sp-ar:sp])
			sp = h + ar
			pc = int(ins.x)
		case opBrIf:
			sp--
			if uint32(st[sp]) != 0 {
				if int(ins.x) < pc && intr.Load() {
					trap(TrapInterrupted)
				}
				ar := int(ins.y)
				h := fp + int(ins.z)
				copy(st[h:h+ar], st[sp-ar:sp])
				sp = h + ar
				pc = int(ins.x)
			}
		case opBrTable:
			sp--
			i := uint32(st[sp])
			tab := f.code.brTables[ins.x]
			if int(i) >= len(tab)-1 {
				i = uint32(len(tab) - 1)
			}
			t := tab[i]
			if int(t.pc) < pc && intr.Load() {
				trap(TrapInterrupted)
			}
			ar := int(t.arity)
			h := fp + int(t.height)
			copy(st[h:h+ar], st[sp-ar:sp])
			sp = h + ar
			pc = int(t.pc)
		case opIfFalse:
			sp--
			if uint32(st[sp]) == 0 {
				pc = int(ins.x)
			}
		case opJump:
			pc = int(ins.x)
		case opReturn:
			ar := int(ins.y)
			copy(st[fp:fp+ar], st[sp-ar:sp])
			sp = fp + ar
			if len(m.frames) == base {
				return
			}
			fr := m.frames[len(m.frames)-1]
			m.frames = m.frames[:len(m.frames)-1]
			f, pc, fp = fr.f, fr.pc, fr.fp
			code = f.code.code
			in = f.inst
			mem = in.mem
		case opCall, opCallIndirect:
			var callee *funcInst
			if ins.op == opCall {
				callee = store.funcs[in.funcs[ins.x]]
			} else {
				sp--
				idx := uint32(st[sp])
				t := in.tables[ins.y]
				if int(idx) >= len(t.elems) {
					trap(TrapUndefined)
				}
				ref := t.elems[idx]
				if ref == 0 {
					trap(fmt.Sprintf("%s %d", TrapUninitialized, idx))
				}
				callee = store.funcs[ref-1]
				if callee.key != in.module.Types[ins.x].key() {
					trap(TrapIndirectType)
				}
			}
			if intr.Load() {
				trap(TrapInterrupted)
			}
			np := len(callee.typ.Params)
			if callee.host != nil {
				n := max(np, len(callee.typ.Results))
				if sp-np+n > len(st) {
					m.grow(sp - np + n + 16)
					st = m.stack
				}
				m.fuel = fuel
				m.callHost(ctx, in, callee, st[sp-np:sp-np+n])
				sp = sp - np + len(callee.typ.Results)
				continue
			}
			if len(m.frames)-base >= maxDepth {
				trap(TrapCallStack)
			}
			m.frames = append(m.frames, frame{f: f, pc: pc, fp: fp})
			nfp := sp - np
			cf := callee.code
			if need := nfp + cf.maxHeight + 16; need > len(st) {
				m.grow(need)
				st = m.stack
			}
			clear(st[sp : nfp+cf.numLocals])
			f, fp, pc = callee, nfp, 0
			sp = nfp + cf.numLocals
			code = cf.code
			in = callee.inst
			mem = in.mem
		case opDrop:
			sp--
		case opSelect:
			sp -= 2
			if uint32(st[sp+1]) == 0 {
				st[sp-1] = st[sp]
			}
		case opLocalGet:
			st[sp] = st[fp+int(ins.x)]
			sp++
		case opLocalSet:
			sp--
			st[fp+int(ins.x)] = st[sp]
		case opLocalTee:
			st[fp+int(ins.x)] = st[sp-1]
		case opGlobalGet:
			st[sp] = in.globals[ins.x].Value
			sp++
		case opGlobalSet:
			sp--
			in.globals[ins.x].Value = st[sp]
		case opConst:
			st[sp] = ins.z
			sp++
		case opRefNull:
			st[sp] = 0
			sp++
		case opRefIsNull:
			st[sp-1] = b2u(st[sp-1] == 0)
		case opRefFunc:
			st[sp] = uint64(in.funcs[ins.x]) + 1
			sp++
		case 0x25: // table.get
			t := in.tables[ins.x]
			i := uint32(st[sp-1])
			if int(i) >= len(t.elems) {
				trap(TrapTable)
			}
			st[sp-1] = t.elems[i]
		case 0x26: // table.set
			t := in.tables[ins.x]
			sp -= 2
			i := uint32(st[sp])
			if int(i) >= len(t.elems) {
				trap(TrapTable)
			}
			t.elems[i] = st[sp+1]

		// ---- memory
		case 0x28:
			ea := u32(st[sp-1]) + ins.z
			memBounds(ea, 4)
			st[sp-1] = uint64(binary.LittleEndian.Uint32(mem.data[ea:]))
		case 0x29:
			ea := u32(st[sp-1]) + ins.z
			memBounds(ea, 8)
			st[sp-1] = binary.LittleEndian.Uint64(mem.data[ea:])
		case 0x2a:
			ea := u32(st[sp-1]) + ins.z
			memBounds(ea, 4)
			st[sp-1] = uint64(binary.LittleEndian.Uint32(mem.data[ea:]))
		case 0x2b:
			ea := u32(st[sp-1]) + ins.z
			memBounds(ea, 8)
			st[sp-1] = binary.LittleEndian.Uint64(mem.data[ea:])
		case 0x2c:
			ea := u32(st[sp-1]) + ins.z
			memBounds(ea, 1)
			st[sp-1] = i32sext8(uint64(mem.data[ea]))
		case 0x2d:
			ea := u32(st[sp-1]) + ins.z
			memBounds(ea, 1)
			st[sp-1] = uint64(mem.data[ea])
		case 0x2e:
			ea := u32(st[sp-1]) + ins.z
			memBounds(ea, 2)
			st[sp-1] = i32sext16(uint64(binary.LittleEndian.Uint16(mem.data[ea:])))
		case 0x2f:
			ea := u32(st[sp-1]) + ins.z
			memBounds(ea, 2)
			st[sp-1] = uint64(binary.LittleEndian.Uint16(mem.data[ea:]))
		case 0x30:
			ea := u32(st[sp-1]) + ins.z
			memBounds(ea, 1)
			st[sp-1] = sext8(uint64(mem.data[ea]))
		case 0x31:
			ea := u32(st[sp-1]) + ins.z
			memBounds(ea, 1)
			st[sp-1] = uint64(mem.data[ea])
		case 0x32:
			ea := u32(st[sp-1]) + ins.z
			memBounds(ea, 2)
			st[sp-1] = sext16(uint64(binary.LittleEndian.Uint16(mem.data[ea:])))
		case 0x33:
			ea := u32(st[sp-1]) + ins.z
			memBounds(ea, 2)
			st[sp-1] = uint64(binary.LittleEndian.Uint16(mem.data[ea:]))
		case 0x34:
			ea := u32(st[sp-1]) + ins.z
			memBounds(ea, 4)
			st[sp-1] = sext32(uint64(binary.LittleEndian.Uint32(mem.data[ea:])))
		case 0x35:
			ea := u32(st[sp-1]) + ins.z
			memBounds(ea, 4)
			st[sp-1] = uint64(binary.LittleEndian.Uint32(mem.data[ea:]))
		case 0x36, 0x38, 0x3e:
			sp -= 2
			ea := u32(st[sp]) + ins.z
			memBounds(ea, 4)
			binary.LittleEndian.PutUint32(mem.data[ea:], uint32(st[sp+1]))
		case 0x37, 0x39:
			sp -= 2
			ea := u32(st[sp]) + ins.z
			memBounds(ea, 8)
			binary.LittleEndian.PutUint64(mem.data[ea:], st[sp+1])
		case 0x3a, 0x3c:
			sp -= 2
			ea := u32(st[sp]) + ins.z
			memBounds(ea, 1)
			mem.data[ea] = byte(st[sp+1])
		case 0x3b, 0x3d:
			sp -= 2
			ea := u32(st[sp]) + ins.z
			memBounds(ea, 2)
			binary.LittleEndian.PutUint16(mem.data[ea:], uint16(st[sp+1]))
		case 0x3f:
			st[sp] = uint64(mem.Pages())
			sp++
		case 0x40:
			st[sp-1] = i32of(mem.Grow(uint32(st[sp-1])))

		// ---- i32
		case 0x45:
			st[sp-1] = b2u(uint32(st[sp-1]) == 0)
		case 0x46:
			sp--
			st[sp-1] = b2u(uint32(st[sp-1]) == uint32(st[sp]))
		case 0x47:
			sp--
			st[sp-1] = b2u(uint32(st[sp-1]) != uint32(st[sp]))
		case 0x48:
			sp--
			st[sp-1] = b2u(int32(st[sp-1]) < int32(st[sp]))
		case 0x49:
			sp--
			st[sp-1] = b2u(uint32(st[sp-1]) < uint32(st[sp]))
		case 0x4a:
			sp--
			st[sp-1] = b2u(int32(st[sp-1]) > int32(st[sp]))
		case 0x4b:
			sp--
			st[sp-1] = b2u(uint32(st[sp-1]) > uint32(st[sp]))
		case 0x4c:
			sp--
			st[sp-1] = b2u(int32(st[sp-1]) <= int32(st[sp]))
		case 0x4d:
			sp--
			st[sp-1] = b2u(uint32(st[sp-1]) <= uint32(st[sp]))
		case 0x4e:
			sp--
			st[sp-1] = b2u(int32(st[sp-1]) >= int32(st[sp]))
		case 0x4f:
			sp--
			st[sp-1] = b2u(uint32(st[sp-1]) >= uint32(st[sp]))
		// ---- i64 compare
		case 0x50:
			st[sp-1] = b2u(st[sp-1] == 0)
		case 0x51:
			sp--
			st[sp-1] = b2u(st[sp-1] == st[sp])
		case 0x52:
			sp--
			st[sp-1] = b2u(st[sp-1] != st[sp])
		case 0x53:
			sp--
			st[sp-1] = b2u(int64(st[sp-1]) < int64(st[sp]))
		case 0x54:
			sp--
			st[sp-1] = b2u(st[sp-1] < st[sp])
		case 0x55:
			sp--
			st[sp-1] = b2u(int64(st[sp-1]) > int64(st[sp]))
		case 0x56:
			sp--
			st[sp-1] = b2u(st[sp-1] > st[sp])
		case 0x57:
			sp--
			st[sp-1] = b2u(int64(st[sp-1]) <= int64(st[sp]))
		case 0x58:
			sp--
			st[sp-1] = b2u(st[sp-1] <= st[sp])
		case 0x59:
			sp--
			st[sp-1] = b2u(int64(st[sp-1]) >= int64(st[sp]))
		case 0x5a:
			sp--
			st[sp-1] = b2u(st[sp-1] >= st[sp])
		// ---- f32 compare
		case 0x5b:
			sp--
			st[sp-1] = b2u(f32(st[sp-1]) == f32(st[sp]))
		case 0x5c:
			sp--
			st[sp-1] = b2u(f32(st[sp-1]) != f32(st[sp]))
		case 0x5d:
			sp--
			st[sp-1] = b2u(f32(st[sp-1]) < f32(st[sp]))
		case 0x5e:
			sp--
			st[sp-1] = b2u(f32(st[sp-1]) > f32(st[sp]))
		case 0x5f:
			sp--
			st[sp-1] = b2u(f32(st[sp-1]) <= f32(st[sp]))
		case 0x60:
			sp--
			st[sp-1] = b2u(f32(st[sp-1]) >= f32(st[sp]))
		// ---- f64 compare
		case 0x61:
			sp--
			st[sp-1] = b2u(f64(st[sp-1]) == f64(st[sp]))
		case 0x62:
			sp--
			st[sp-1] = b2u(f64(st[sp-1]) != f64(st[sp]))
		case 0x63:
			sp--
			st[sp-1] = b2u(f64(st[sp-1]) < f64(st[sp]))
		case 0x64:
			sp--
			st[sp-1] = b2u(f64(st[sp-1]) > f64(st[sp]))
		case 0x65:
			sp--
			st[sp-1] = b2u(f64(st[sp-1]) <= f64(st[sp]))
		case 0x66:
			sp--
			st[sp-1] = b2u(f64(st[sp-1]) >= f64(st[sp]))
		// ---- i32 arithmetic
		case 0x67:
			st[sp-1] = uint64(bits.LeadingZeros32(uint32(st[sp-1])))
		case 0x68:
			st[sp-1] = uint64(bits.TrailingZeros32(uint32(st[sp-1])))
		case 0x69:
			st[sp-1] = uint64(bits.OnesCount32(uint32(st[sp-1])))
		case 0x6a:
			sp--
			st[sp-1] = u32(st[sp-1] + st[sp])
		case 0x6b:
			sp--
			st[sp-1] = u32(st[sp-1] - st[sp])
		case 0x6c:
			sp--
			st[sp-1] = uint64(uint32(st[sp-1]) * uint32(st[sp]))
		case 0x6d:
			sp--
			a, b := int32(st[sp-1]), int32(st[sp])
			if b == 0 {
				trap(TrapDivZero)
			}
			if a == math.MinInt32 && b == -1 {
				trap(TrapOverflow)
			}
			st[sp-1] = i32of(a / b)
		case 0x6e:
			sp--
			a, b := uint32(st[sp-1]), uint32(st[sp])
			if b == 0 {
				trap(TrapDivZero)
			}
			st[sp-1] = uint64(a / b)
		case 0x6f:
			sp--
			a, b := int32(st[sp-1]), int32(st[sp])
			if b == 0 {
				trap(TrapDivZero)
			}
			if b == -1 {
				st[sp-1] = 0
			} else {
				st[sp-1] = i32of(a % b)
			}
		case 0x70:
			sp--
			a, b := uint32(st[sp-1]), uint32(st[sp])
			if b == 0 {
				trap(TrapDivZero)
			}
			st[sp-1] = uint64(a % b)
		case 0x71:
			sp--
			st[sp-1] = uint64(uint32(st[sp-1]) & uint32(st[sp]))
		case 0x72:
			sp--
			st[sp-1] = uint64(uint32(st[sp-1]) | uint32(st[sp]))
		case 0x73:
			sp--
			st[sp-1] = uint64(uint32(st[sp-1]) ^ uint32(st[sp]))
		case 0x74:
			sp--
			st[sp-1] = uint64(uint32(st[sp-1]) << (uint32(st[sp]) & 31))
		case 0x75:
			sp--
			st[sp-1] = i32of(int32(st[sp-1]) >> (uint32(st[sp]) & 31))
		case 0x76:
			sp--
			st[sp-1] = uint64(uint32(st[sp-1]) >> (uint32(st[sp]) & 31))
		case 0x77:
			sp--
			st[sp-1] = uint64(bits.RotateLeft32(uint32(st[sp-1]), int(uint32(st[sp])&31)))
		case 0x78:
			sp--
			st[sp-1] = uint64(bits.RotateLeft32(uint32(st[sp-1]), -int(uint32(st[sp])&31)))
		// ---- i64 arithmetic
		case 0x79:
			st[sp-1] = uint64(bits.LeadingZeros64(st[sp-1]))
		case 0x7a:
			st[sp-1] = uint64(bits.TrailingZeros64(st[sp-1]))
		case 0x7b:
			st[sp-1] = uint64(bits.OnesCount64(st[sp-1]))
		case 0x7c:
			sp--
			st[sp-1] += st[sp]
		case 0x7d:
			sp--
			st[sp-1] -= st[sp]
		case 0x7e:
			sp--
			st[sp-1] *= st[sp]
		case 0x7f:
			sp--
			a, b := int64(st[sp-1]), int64(st[sp])
			if b == 0 {
				trap(TrapDivZero)
			}
			if a == math.MinInt64 && b == -1 {
				trap(TrapOverflow)
			}
			st[sp-1] = uint64(a / b)
		case 0x80:
			sp--
			if st[sp] == 0 {
				trap(TrapDivZero)
			}
			st[sp-1] /= st[sp]
		case 0x81:
			sp--
			a, b := int64(st[sp-1]), int64(st[sp])
			if b == 0 {
				trap(TrapDivZero)
			}
			if b == -1 {
				st[sp-1] = 0
			} else {
				st[sp-1] = uint64(a % b)
			}
		case 0x82:
			sp--
			if st[sp] == 0 {
				trap(TrapDivZero)
			}
			st[sp-1] %= st[sp]
		case 0x83:
			sp--
			st[sp-1] &= st[sp]
		case 0x84:
			sp--
			st[sp-1] |= st[sp]
		case 0x85:
			sp--
			st[sp-1] ^= st[sp]
		case 0x86:
			sp--
			st[sp-1] <<= st[sp] & 63
		case 0x87:
			sp--
			st[sp-1] = uint64(int64(st[sp-1]) >> (st[sp] & 63))
		case 0x88:
			sp--
			st[sp-1] >>= st[sp] & 63
		case 0x89:
			sp--
			st[sp-1] = bits.RotateLeft64(st[sp-1], int(st[sp]&63))
		case 0x8a:
			sp--
			st[sp-1] = bits.RotateLeft64(st[sp-1], -int(st[sp]&63))
		// ---- f32 arithmetic
		case 0x8b:
			st[sp-1] = st[sp-1] & 0x7fffffff
		case 0x8c:
			st[sp-1] = u32(st[sp-1] ^ 0x80000000)
		case 0x8d:
			st[sp-1] = pf32(float32(math.Ceil(float64(f32(st[sp-1])))))
		case 0x8e:
			st[sp-1] = pf32(float32(math.Floor(float64(f32(st[sp-1])))))
		case 0x8f:
			st[sp-1] = pf32(float32(math.Trunc(float64(f32(st[sp-1])))))
		case 0x90:
			st[sp-1] = pf32(float32(math.RoundToEven(float64(f32(st[sp-1])))))
		case 0x91:
			st[sp-1] = pf32(float32(math.Sqrt(float64(f32(st[sp-1])))))
		case 0x92:
			sp--
			st[sp-1] = pf32(f32(st[sp-1]) + f32(st[sp]))
		case 0x93:
			sp--
			st[sp-1] = pf32(f32(st[sp-1]) - f32(st[sp]))
		case 0x94:
			sp--
			st[sp-1] = pf32(f32(st[sp-1]) * f32(st[sp]))
		case 0x95:
			sp--
			st[sp-1] = pf32(f32(st[sp-1]) / f32(st[sp]))
		case 0x96:
			sp--
			if r, ok := fmin(float64(f32(st[sp-1])), float64(f32(st[sp]))); ok {
				st[sp-1] = pf32(float32(r))
			} else {
				st[sp-1] = canonNaN32()
			}
		case 0x97:
			sp--
			if r, ok := fmax(float64(f32(st[sp-1])), float64(f32(st[sp]))); ok {
				st[sp-1] = pf32(float32(r))
			} else {
				st[sp-1] = canonNaN32()
			}
		case 0x98:
			sp--
			st[sp-1] = (st[sp-1] & 0x7fffffff) | (st[sp] & 0x80000000)
		// ---- f64 arithmetic
		case 0x99:
			st[sp-1] &= 0x7fffffffffffffff
		case 0x9a:
			st[sp-1] ^= 0x8000000000000000
		case 0x9b:
			st[sp-1] = pf64(math.Ceil(f64(st[sp-1])))
		case 0x9c:
			st[sp-1] = pf64(math.Floor(f64(st[sp-1])))
		case 0x9d:
			st[sp-1] = pf64(math.Trunc(f64(st[sp-1])))
		case 0x9e:
			st[sp-1] = pf64(math.RoundToEven(f64(st[sp-1])))
		case 0x9f:
			st[sp-1] = pf64(math.Sqrt(f64(st[sp-1])))
		case 0xa0:
			sp--
			st[sp-1] = pf64(f64(st[sp-1]) + f64(st[sp]))
		case 0xa1:
			sp--
			st[sp-1] = pf64(f64(st[sp-1]) - f64(st[sp]))
		case 0xa2:
			sp--
			st[sp-1] = pf64(f64(st[sp-1]) * f64(st[sp]))
		case 0xa3:
			sp--
			st[sp-1] = pf64(f64(st[sp-1]) / f64(st[sp]))
		case 0xa4:
			sp--
			if r, ok := fmin(f64(st[sp-1]), f64(st[sp])); ok {
				st[sp-1] = pf64(r)
			} else {
				st[sp-1] = canonNaN64()
			}
		case 0xa5:
			sp--
			if r, ok := fmax(f64(st[sp-1]), f64(st[sp])); ok {
				st[sp-1] = pf64(r)
			} else {
				st[sp-1] = canonNaN64()
			}
		case 0xa6:
			sp--
			st[sp-1] = (st[sp-1] &^ (1 << 63)) | (st[sp] & (1 << 63))
		// ---- conversions
		case 0xa7:
			st[sp-1] = u32(st[sp-1])
		case 0xa8:
			st[sp-1] = truncS32(float64(f32(st[sp-1])))
		case 0xa9:
			st[sp-1] = truncU32(float64(f32(st[sp-1])))
		case 0xaa:
			st[sp-1] = truncS32(f64(st[sp-1]))
		case 0xab:
			st[sp-1] = truncU32(f64(st[sp-1]))
		case 0xac:
			st[sp-1] = sext32(st[sp-1])
		case 0xad:
			st[sp-1] = u32(st[sp-1])
		case 0xae:
			st[sp-1] = truncS64(float64(f32(st[sp-1])))
		case 0xaf:
			st[sp-1] = truncU64(float64(f32(st[sp-1])))
		case 0xb0:
			st[sp-1] = truncS64(f64(st[sp-1]))
		case 0xb1:
			st[sp-1] = truncU64(f64(st[sp-1]))
		case 0xb2:
			st[sp-1] = pf32(float32(int32(st[sp-1])))
		case 0xb3:
			st[sp-1] = pf32(float32(uint32(st[sp-1])))
		case 0xb4:
			st[sp-1] = pf32(i64ToF32(int64(st[sp-1])))
		case 0xb5:
			st[sp-1] = pf32(u64ToF32(st[sp-1]))
		case 0xb6:
			st[sp-1] = pf32(float32(f64(st[sp-1])))
		case 0xb7:
			st[sp-1] = pf64(float64(int32(st[sp-1])))
		case 0xb8:
			st[sp-1] = pf64(float64(uint32(st[sp-1])))
		case 0xb9:
			st[sp-1] = pf64(float64(int64(st[sp-1])))
		case 0xba:
			st[sp-1] = pf64(float64(st[sp-1]))
		case 0xbb:
			st[sp-1] = pf64(float64(f32(st[sp-1])))
		case 0xbc, 0xbe:
			st[sp-1] = u32(st[sp-1])
		case 0xbd, 0xbf:
		case 0xc0:
			st[sp-1] = i32sext8(st[sp-1])
		case 0xc1:
			st[sp-1] = i32sext16(st[sp-1])
		case 0xc2:
			st[sp-1] = sext8(st[sp-1])
		case 0xc3:
			st[sp-1] = sext16(st[sp-1])
		case 0xc4:
			st[sp-1] = sext32(st[sp-1])
		// ---- 0xFC
		case fc + 0:
			st[sp-1] = satS32(float64(f32(st[sp-1])))
		case fc + 1:
			st[sp-1] = satU32(float64(f32(st[sp-1])))
		case fc + 2:
			st[sp-1] = satS32(f64(st[sp-1]))
		case fc + 3:
			st[sp-1] = satU32(f64(st[sp-1]))
		case fc + 4:
			st[sp-1] = satS64(float64(f32(st[sp-1])))
		case fc + 5:
			st[sp-1] = satU64(float64(f32(st[sp-1])))
		case fc + 6:
			st[sp-1] = satS64(f64(st[sp-1]))
		case fc + 7:
			st[sp-1] = satU64(f64(st[sp-1]))
		case fc + 8: // memory.init
			sp -= 3
			in.memInit(ins.x, uint32(st[sp]), uint32(st[sp+1]), uint32(st[sp+2]))
		case fc + 9:
			in.dataDropped[ins.x] = true
		case fc + 10: // memory.copy
			sp -= 3
			d, s, n := u32(st[sp]), u32(st[sp+1]), u32(st[sp+2])
			if mem == nil || s+n > uint64(len(mem.data)) || d+n > uint64(len(mem.data)) {
				trap(TrapMemory)
			}
			copy(mem.data[d:d+n], mem.data[s:s+n])
		case fc + 11: // memory.fill
			sp -= 3
			d, v, n := u32(st[sp]), byte(st[sp+1]), u32(st[sp+2])
			if mem == nil || d+n > uint64(len(mem.data)) {
				trap(TrapMemory)
			}
			b := mem.data[d : d+n]
			for i := range b {
				b[i] = v
			}
		case fc + 12: // table.init
			sp -= 3
			in.tableInit(ins.y, ins.x, uint32(st[sp]), uint32(st[sp+1]), uint32(st[sp+2]))
		case fc + 13:
			in.elems[ins.x] = nil
		case fc + 14: // table.copy
			sp -= 3
			dt, src := in.tables[ins.x], in.tables[ins.y]
			d, s, n := u32(st[sp]), u32(st[sp+1]), u32(st[sp+2])
			if s+n > uint64(len(src.elems)) || d+n > uint64(len(dt.elems)) {
				trap(TrapTable)
			}
			copy(dt.elems[d:d+n], src.elems[s:s+n])
		case fc + 15: // table.grow
			sp--
			st[sp-1] = i32of(in.tables[ins.x].grow(uint32(st[sp]), st[sp-1]))
		case fc + 16:
			st[sp] = uint64(len(in.tables[ins.x].elems))
			sp++
		case fc + 17: // table.fill
			sp -= 3
			t := in.tables[ins.x]
			i, v, n := u32(st[sp]), st[sp+1], u32(st[sp+2])
			if i+n > uint64(len(t.elems)) {
				trap(TrapTable)
			}
			for k := i; k < i+n; k++ {
				t.elems[k] = v
			}
		default:
			trap("unknown internal opcode")
		}
	}
}
