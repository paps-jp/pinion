// SPDX-License-Identifier: MIT OR Apache-2.0

package wasm

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
)

// PageSize is the size of a memory page.
const PageSize = 65536

// Trap is a runtime error of the guest (out of bounds access, division
// by zero, unreachable, fuel exhausted, ...).
type Trap struct{ Msg string }

func (t *Trap) Error() string { return "wasm trap: " + t.Msg }

func trap(msg string) { panic(&Trap{Msg: msg}) }

// Trap messages (the spec test suite's wording).
const (
	TrapUnreachable      = "unreachable"
	TrapMemory           = "out of bounds memory access"
	TrapTable            = "out of bounds table access"
	TrapDivZero          = "integer divide by zero"
	TrapOverflow         = "integer overflow"
	TrapConversion       = "invalid conversion to integer"
	TrapIndirectType     = "indirect call type mismatch"
	TrapUninitialized    = "uninitialized element"
	TrapUndefined        = "undefined element"
	TrapCallStack        = "call stack exhausted"
	TrapFuel             = "fuel exhausted"
	TrapInterrupted      = "interrupted"
	TrapNullFunctionCall = "uninitialized element"
)

// ErrExit reports proc_exit (WASI) with its code.
type ErrExit struct{ Code uint32 }

func (e *ErrExit) Error() string { return fmt.Sprintf("exit status %d", e.Code) }

// Memory is a linear memory.
type Memory struct {
	data []byte
	max  uint32 // pages
}

// NewMemory creates a memory of min pages that may grow to max.
func NewMemory(min, max uint32) *Memory {
	return &Memory{data: make([]byte, int(min)*PageSize), max: max}
}

// Bytes returns the current contents (valid until the memory grows).
func (m *Memory) Bytes() []byte { return m.data }

// Pages returns the current size in pages.
func (m *Memory) Pages() uint32 { return uint32(len(m.data) / PageSize) }

// Grow adds delta pages and returns the old size, or -1.
func (m *Memory) Grow(delta uint32) int32 {
	old := m.Pages()
	if uint64(old)+uint64(delta) > uint64(m.max) {
		return -1
	}
	if delta > 0 {
		n := make([]byte, int(old+delta)*PageSize)
		copy(n, m.data)
		m.data = n
	}
	return int32(old)
}

// Read copies n bytes at off (false when out of bounds).
func (m *Memory) Read(off, n uint32) ([]byte, bool) {
	if uint64(off)+uint64(n) > uint64(len(m.data)) {
		return nil, false
	}
	return m.data[off : off+n], true
}

// Write stores b at off (false when out of bounds).
func (m *Memory) Write(off uint32, b []byte) bool {
	if uint64(off)+uint64(len(b)) > uint64(len(m.data)) {
		return false
	}
	copy(m.data[off:], b)
	return true
}

// Table is a table of references (0 = null, otherwise function address+1
// in the store, or an extern reference value).
type Table struct {
	elems  []uint64
	max    uint32
	hasMax bool
	typ    ValType
}

// NewTable creates a table.
func NewTable(t TableType) *Table {
	return &Table{elems: make([]uint64, t.Limits.Min), max: t.Limits.Max, hasMax: t.Limits.HasMax, typ: t.Elem}
}

func (t *Table) grow(delta uint32, init uint64) int32 {
	old := uint32(len(t.elems))
	limit := uint64(1<<32 - 1)
	if t.hasMax {
		limit = uint64(t.max)
	}
	if uint64(old)+uint64(delta) > limit || uint64(old)+uint64(delta) > 10_000_000 {
		return -1
	}
	for i := uint32(0); i < delta; i++ {
		t.elems = append(t.elems, init)
	}
	return int32(old)
}

// Global is a global variable.
type Global struct {
	Type  GlobalType
	Value uint64
}

// Caller gives host functions access to the calling instance.
type Caller struct {
	Instance *Instance
	Context  context.Context
}

// Memory returns the instance's memory (nil if none).
func (c *Caller) Memory() *Memory { return c.Instance.mem }

// HostFunc is a function provided by the host. Params are in stack[:n]
// and the results must be written to stack[:m].
type HostFunc struct {
	Type FuncType
	Fn   func(c *Caller, stack []uint64) error
}

// Imports resolves the imports of a module.
type Imports map[string]map[string]any // module -> name -> *HostFunc, *Global, *Memory, *Table or Extern

// Extern is an export of another instance (for linking instances).
type Extern struct {
	Kind  byte
	addr  uint32 // function address
	table *Table
	mem   *Memory
	glob  *Global
	store *Store
}

type funcInst struct {
	typ  FuncType
	key  string
	inst *Instance
	code *compiledFunc
	host *HostFunc
}

// Store holds the functions shared by linked instances.
type Store struct {
	funcs []*funcInst
}

// NewStore returns an empty store.
func NewStore() *Store { return &Store{} }

// Config limits an instance.
type Config struct {
	// MaxMemoryPages caps memory growth (default: the module's maximum, at
	// most 65536 pages = 4 GiB).
	MaxMemoryPages uint32
	// Fuel is the number of instructions one call may execute (0 =
	// unlimited).
	Fuel int64
	// MaxCallDepth bounds recursion (default 10000).
	MaxCallDepth int
}

// Instance is an instantiated module.
type Instance struct {
	store       *Store
	module      *Module
	cfg         Config
	funcs       []uint32
	tables      []*Table
	mem         *Memory
	globals     []*Global
	elems       [][]uint64
	dataDropped []bool
	exports     map[string]Extern
	interrupt   atomic.Bool
	m           *machine
	// FuelUsed reports the instructions run by the last call.
	FuelUsed int64
}

// Module returns the instance's module.
func (in *Instance) Module() *Module { return in.module }

// Memory returns the instance's memory (nil if none).
func (in *Instance) Memory() *Memory { return in.mem }

// Export returns an export for linking.
func (in *Instance) Export(name string) (Extern, bool) {
	e, ok := in.exports[name]
	return e, ok
}

// Global returns an exported global.
func (in *Instance) Global(name string) (*Global, bool) {
	e, ok := in.exports[name]
	if !ok || e.Kind != ExternGlobal {
		return nil, false
	}
	return e.glob, true
}

// ErrLink reports an unresolved or incompatible import.
var ErrLink = errors.New("wasm: link error")

func linkErr(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrLink, fmt.Sprintf(format, args...))
}

// Instantiate links and initializes a module. A trap during
// initialization (segments out of bounds, start function) is returned as
// *Trap together with the partially initialized instance.
func (s *Store) Instantiate(ctx context.Context, m *Module, imports Imports, cfg Config) (in *Instance, err error) {
	if cfg.MaxCallDepth <= 0 {
		cfg.MaxCallDepth = 10000
	}
	in = &Instance{store: s, module: m, cfg: cfg, exports: map[string]Extern{}}
	for _, im := range m.Imports {
		v, ok := imports[im.Module][im.Name]
		if !ok {
			return nil, linkErr("unknown import %s.%s", im.Module, im.Name)
		}
		switch im.Kind {
		case ExternFunc:
			want := m.Types[im.Func]
			switch f := v.(type) {
			case *HostFunc:
				if !f.Type.equal(want) {
					return nil, linkErr("incompatible import type for %s.%s: %v, want %v", im.Module, im.Name, f.Type, want)
				}
				s.funcs = append(s.funcs, &funcInst{typ: f.Type, key: f.Type.key(), host: f})
				in.funcs = append(in.funcs, uint32(len(s.funcs)-1))
			case Extern:
				if f.Kind != ExternFunc || f.store != s {
					return nil, linkErr("incompatible import type for %s.%s", im.Module, im.Name)
				}
				if !s.funcs[f.addr].typ.equal(want) {
					return nil, linkErr("incompatible import type for %s.%s", im.Module, im.Name)
				}
				in.funcs = append(in.funcs, f.addr)
			default:
				return nil, linkErr("incompatible import type for %s.%s", im.Module, im.Name)
			}
		case ExternTable:
			var t *Table
			switch x := v.(type) {
			case *Table:
				t = x
			case Extern:
				t = x.table
			}
			if t == nil || t.typ != im.Table.Elem || uint32(len(t.elems)) < im.Table.Limits.Min ||
				(im.Table.Limits.HasMax && (!t.hasMax || t.max > im.Table.Limits.Max)) {
				return nil, linkErr("incompatible import type for %s.%s", im.Module, im.Name)
			}
			in.tables = append(in.tables, t)
		case ExternMemory:
			var mem *Memory
			switch x := v.(type) {
			case *Memory:
				mem = x
			case Extern:
				mem = x.mem
			}
			if mem == nil || mem.Pages() < im.Memory.Min || (im.Memory.HasMax && mem.max > im.Memory.Max) {
				return nil, linkErr("incompatible import type for %s.%s", im.Module, im.Name)
			}
			in.mem = mem
		case ExternGlobal:
			var g *Global
			switch x := v.(type) {
			case *Global:
				g = x
			case Extern:
				g = x.glob
			}
			if g == nil || g.Type != im.Global {
				return nil, linkErr("incompatible import type for %s.%s", im.Module, im.Name)
			}
			in.globals = append(in.globals, g)
		}
	}
	for i, ti := range m.Funcs {
		ft := m.Types[ti]
		s.funcs = append(s.funcs, &funcInst{typ: ft, key: ft.key(), inst: in, code: m.compiled[i]})
		in.funcs = append(in.funcs, uint32(len(s.funcs)-1))
	}
	for _, t := range m.Tables {
		in.tables = append(in.tables, NewTable(t))
	}
	for _, l := range m.Memories {
		max := uint32(65536)
		if l.HasMax {
			max = l.Max
		}
		if cfg.MaxMemoryPages > 0 && cfg.MaxMemoryPages < max {
			max = cfg.MaxMemoryPages
		}
		if l.Min > max {
			return nil, linkErr("the module needs %d memory pages, more than the limit of %d", l.Min, max)
		}
		in.mem = NewMemory(l.Min, max)
	}
	for _, g := range m.Globals {
		in.globals = append(in.globals, &Global{Type: g.Type, Value: in.evalConst(g.Init)})
	}
	for _, e := range m.Exports {
		x := Extern{Kind: e.Kind, store: s}
		switch e.Kind {
		case ExternFunc:
			x.addr = in.funcs[e.Index]
		case ExternTable:
			x.table = in.tables[e.Index]
		case ExternMemory:
			x.mem = in.mem
		case ExternGlobal:
			x.glob = in.globals[e.Index]
		}
		in.exports[e.Name] = x
	}
	in.elems = make([][]uint64, len(m.Elems))
	for i, seg := range m.Elems {
		vals := make([]uint64, len(seg.Init))
		for j, e := range seg.Init {
			vals[j] = in.evalConst(e)
		}
		in.elems[i] = vals
	}
	in.dataDropped = make([]bool, len(m.Datas))
	in.m = &machine{in: in}
	err = in.protect(func() {
		for i, seg := range m.Elems {
			switch seg.Mode {
			case segActive:
				off := uint32(in.evalConst(seg.Offset))
				in.tableInit(seg.Table, uint32(i), off, 0, uint32(len(in.elems[i])))
				in.elems[i] = nil
			case segDeclarative:
				in.elems[i] = nil
			}
		}
		for i, seg := range m.Datas {
			if seg.Mode == segActive {
				off := uint32(in.evalConst(seg.Offset))
				in.memInit(uint32(i), off, 0, uint32(len(seg.Init)))
				in.dataDropped[i] = true
			}
		}
	})
	if err != nil {
		return in, err
	}
	if m.Start != nil {
		if _, err := in.call(ctx, in.funcs[*m.Start], nil); err != nil {
			return in, err
		}
	}
	return in, nil
}

func (in *Instance) evalConst(e constExpr) uint64 {
	switch e.op {
	case 0x23:
		return in.globals[e.value].Value
	case 0xd0:
		return 0
	case 0xd2:
		return uint64(in.funcs[e.value]) + 1
	}
	return e.value
}

func (in *Instance) tableInit(ti, ei, dst, src, n uint32) {
	t := in.tables[ti]
	seg := in.elems[ei]
	if uint64(src)+uint64(n) > uint64(len(seg)) || uint64(dst)+uint64(n) > uint64(len(t.elems)) {
		trap(TrapTable)
	}
	copy(t.elems[dst:dst+n], seg[src:src+n])
}

func (in *Instance) memInit(di, dst, src, n uint32) {
	var seg []byte
	if !in.dataDropped[di] {
		seg = in.module.Datas[di].Init
	}
	if in.mem == nil || uint64(src)+uint64(n) > uint64(len(seg)) || uint64(dst)+uint64(n) > uint64(len(in.mem.data)) {
		trap(TrapMemory)
	}
	copy(in.mem.data[dst:dst+n], seg[src:src+n])
}

// protect runs f and converts a trap into an error.
func (in *Instance) protect(f func()) (err error) {
	defer func() {
		if p := recover(); p != nil {
			switch x := p.(type) {
			case *Trap:
				err = x
			case *ErrExit:
				err = x
			case hostError:
				err = x.err
			default:
				// A runtime error inside the interpreter (an index out of
				// range on malformed but accepted input) must not crash the
				// server: report it as a trap.
				err = &Trap{Msg: fmt.Sprintf("internal error: %v", p)}
			}
		}
	}()
	f()
	return nil
}

type hostError struct{ err error }

// Call invokes an exported function.
func (in *Instance) Call(ctx context.Context, name string, args ...uint64) ([]uint64, error) {
	e, ok := in.exports[name]
	if !ok || e.Kind != ExternFunc {
		return nil, fmt.Errorf("wasm: no exported function %q", name)
	}
	return in.call(ctx, e.addr, args)
}

func (in *Instance) call(ctx context.Context, addr uint32, args []uint64) ([]uint64, error) {
	f := in.store.funcs[addr]
	if len(args) != len(f.typ.Params) {
		return nil, fmt.Errorf("wasm: %d arguments, want %d", len(args), len(f.typ.Params))
	}
	m := in.m
	if m.busy {
		m = &machine{in: in}
	}
	m.busy = true
	defer func() { m.busy = false }()
	in.interrupt.Store(false)
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		stop := context.AfterFunc(ctx, func() { in.interrupt.Store(true) })
		defer stop()
	}
	var out []uint64
	err := in.protect(func() {
		m.reset(in.cfg.Fuel)
		copy(m.stack, args)
		n := m.invoke(ctx, f, len(args))
		out = append([]uint64(nil), m.stack[:n]...)
	})
	in.FuelUsed = m.used()
	if err != nil {
		if t, ok := err.(*Trap); ok && t.Msg == TrapInterrupted && ctx != nil && ctx.Err() != nil {
			return nil, fmt.Errorf("%w: %v", t, ctx.Err())
		}
		return nil, err
	}
	return out, nil
}
