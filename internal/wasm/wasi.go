// SPDX-License-Identifier: MIT OR Apache-2.0

package wasm

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"io"
	"time"
)

// WASI preview 1 (wasi_snapshot_preview1), the parts plugins need: args,
// environment, clocks, random numbers, stdout/stderr (to a log), an empty
// stdin, sleeping through poll_oneoff and proc_exit. There is no file
// system and no network: every other WASI function returns ENOSYS.

// WASIModule is the import module name of WASI preview 1.
const WASIModule = "wasi_snapshot_preview1"

// WASI errno values.
const (
	errnoSuccess = 0
	errnoBadf    = 8
	errnoFault   = 21
	errnoInval   = 28
	errnoNosys   = 52
	errnoSpipe   = 70
	errnoNotcap  = 76
)

// WASIConfig configures the WASI functions of an instance.
type WASIConfig struct {
	Args   []string
	Env    []string // KEY=value
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	// MaxSleep caps one poll_oneoff sleep (default 1s).
	MaxSleep time.Duration
	// Now overrides the clock (tests).
	Now func() time.Time
}

type wasi struct {
	cfg   WASIConfig
	start time.Time
}

func (w *wasi) now() time.Time {
	if w.cfg.Now != nil {
		return w.cfg.Now()
	}
	return time.Now()
}

func mem(c *Caller) []byte {
	if m := c.Memory(); m != nil {
		return m.data
	}
	return nil
}

func put32(b []byte, off uint32, v uint32) bool {
	if uint64(off)+4 > uint64(len(b)) {
		return false
	}
	binary.LittleEndian.PutUint32(b[off:], v)
	return true
}

func put64(b []byte, off uint32, v uint64) bool {
	if uint64(off)+8 > uint64(len(b)) {
		return false
	}
	binary.LittleEndian.PutUint64(b[off:], v)
	return true
}

func get32(b []byte, off uint32) (uint32, bool) {
	if uint64(off)+4 > uint64(len(b)) {
		return 0, false
	}
	return binary.LittleEndian.Uint32(b[off:]), true
}

// writeStrings implements args_get / environ_get.
func writeStrings(c *Caller, list []string, ptrs, buf uint32) uint64 {
	b := mem(c)
	for _, s := range list {
		if !put32(b, ptrs, buf) {
			return errnoFault
		}
		ptrs += 4
		if uint64(buf)+uint64(len(s))+1 > uint64(len(b)) {
			return errnoFault
		}
		copy(b[buf:], s)
		b[buf+uint32(len(s))] = 0
		buf += uint32(len(s)) + 1
	}
	return errnoSuccess
}

func sizes(c *Caller, list []string, countPtr, sizePtr uint32) uint64 {
	n := 0
	for _, s := range list {
		n += len(s) + 1
	}
	b := mem(c)
	if !put32(b, countPtr, uint32(len(list))) || !put32(b, sizePtr, uint32(n)) {
		return errnoFault
	}
	return errnoSuccess
}

func fn(params []ValType, results []ValType, f func(c *Caller, s []uint64) error) *HostFunc {
	return &HostFunc{Type: FuncType{Params: params, Results: results}, Fn: f}
}

var (
	i32x1 = []ValType{I32}
	i32x2 = []ValType{I32, I32}
	i32x4 = []ValType{I32, I32, I32, I32}
)

// WASI returns the WASI imports for a module: the implemented functions,
// and ENOSYS stubs for every other wasi_snapshot_preview1 import.
func WASI(m *Module, cfg WASIConfig) Imports {
	w := &wasi{cfg: cfg, start: time.Now()}
	if w.cfg.MaxSleep <= 0 {
		w.cfg.MaxSleep = time.Second
	}
	impl := map[string]*HostFunc{
		"args_get": fn(i32x2, i32x1, func(c *Caller, s []uint64) error {
			s[0] = writeStrings(c, w.cfg.Args, uint32(s[0]), uint32(s[1]))
			return nil
		}),
		"args_sizes_get": fn(i32x2, i32x1, func(c *Caller, s []uint64) error {
			s[0] = sizes(c, w.cfg.Args, uint32(s[0]), uint32(s[1]))
			return nil
		}),
		"environ_get": fn(i32x2, i32x1, func(c *Caller, s []uint64) error {
			s[0] = writeStrings(c, w.cfg.Env, uint32(s[0]), uint32(s[1]))
			return nil
		}),
		"environ_sizes_get": fn(i32x2, i32x1, func(c *Caller, s []uint64) error {
			s[0] = sizes(c, w.cfg.Env, uint32(s[0]), uint32(s[1]))
			return nil
		}),
		"clock_res_get": fn(i32x2, i32x1, func(c *Caller, s []uint64) error {
			if !put64(mem(c), uint32(s[1]), 1000) {
				s[0] = errnoFault
			} else {
				s[0] = errnoSuccess
			}
			return nil
		}),
		"clock_time_get": fn([]ValType{I32, I64, I32}, i32x1, func(c *Caller, s []uint64) error {
			var t uint64
			switch uint32(s[0]) {
			case 0: // realtime
				t = uint64(w.now().UnixNano())
			case 1, 2, 3: // monotonic, process and thread CPU time
				t = uint64(time.Since(w.start).Nanoseconds()) + 1
			default:
				s[0] = errnoInval
				return nil
			}
			if !put64(mem(c), uint32(s[2]), t) {
				s[0] = errnoFault
				return nil
			}
			s[0] = errnoSuccess
			return nil
		}),
		"random_get": fn(i32x2, i32x1, func(c *Caller, s []uint64) error {
			b := mem(c)
			off, n := uint32(s[0]), uint32(s[1])
			if uint64(off)+uint64(n) > uint64(len(b)) {
				s[0] = errnoFault
				return nil
			}
			_, _ = rand.Read(b[off : off+n])
			s[0] = errnoSuccess
			return nil
		}),
		"fd_write": fn(i32x4, i32x1, func(c *Caller, s []uint64) error {
			s[0] = w.rw(c, uint32(s[0]), uint32(s[1]), uint32(s[2]), uint32(s[3]), true)
			return nil
		}),
		"fd_read": fn(i32x4, i32x1, func(c *Caller, s []uint64) error {
			s[0] = w.rw(c, uint32(s[0]), uint32(s[1]), uint32(s[2]), uint32(s[3]), false)
			return nil
		}),
		"fd_close": fn(i32x1, i32x1, func(c *Caller, s []uint64) error {
			if uint32(s[0]) <= 2 {
				s[0] = errnoSuccess
			} else {
				s[0] = errnoBadf
			}
			return nil
		}),
		"fd_fdstat_get": fn(i32x2, i32x1, func(c *Caller, s []uint64) error {
			fd, p := uint32(s[0]), uint32(s[1])
			if fd > 2 {
				s[0] = errnoBadf
				return nil
			}
			b := mem(c)
			if uint64(p)+24 > uint64(len(b)) {
				s[0] = errnoFault
				return nil
			}
			clear(b[p : p+24])
			b[p] = 2 // character device
			binary.LittleEndian.PutUint64(b[p+8:], ^uint64(0))
			binary.LittleEndian.PutUint64(b[p+16:], ^uint64(0))
			s[0] = errnoSuccess
			return nil
		}),
		"fd_fdstat_set_flags": fn(i32x2, i32x1, func(c *Caller, s []uint64) error {
			if uint32(s[0]) <= 2 {
				s[0] = errnoSuccess
			} else {
				s[0] = errnoBadf
			}
			return nil
		}),
		"fd_prestat_get": fn(i32x2, i32x1, func(c *Caller, s []uint64) error {
			s[0] = errnoBadf // no preopened directories
			return nil
		}),
		"fd_prestat_dir_name": fn([]ValType{I32, I32, I32}, i32x1, func(c *Caller, s []uint64) error {
			s[0] = errnoBadf
			return nil
		}),
		"fd_seek": fn([]ValType{I32, I64, I32, I32}, i32x1, func(c *Caller, s []uint64) error {
			if uint32(s[0]) <= 2 {
				s[0] = errnoSpipe
			} else {
				s[0] = errnoBadf
			}
			return nil
		}),
		"path_open": fn([]ValType{I32, I32, I32, I32, I32, I64, I64, I32, I32}, i32x1, func(c *Caller, s []uint64) error {
			s[0] = errnoNotcap
			return nil
		}),
		"sched_yield": fn(nil, i32x1, func(c *Caller, s []uint64) error {
			s[0] = errnoSuccess
			return nil
		}),
		"proc_exit": fn(i32x1, nil, func(c *Caller, s []uint64) error {
			return &ErrExit{Code: uint32(s[0])}
		}),
		"poll_oneoff": fn(i32x4, i32x1, func(c *Caller, s []uint64) error {
			s[0] = w.poll(c, uint32(s[0]), uint32(s[1]), uint32(s[2]), uint32(s[3]))
			return nil
		}),
	}
	mod := map[string]any{}
	for _, im := range m.Imports {
		if im.Module != WASIModule || im.Kind != ExternFunc {
			continue
		}
		want := m.Types[im.Func]
		if f, ok := impl[im.Name]; ok && f.Type.equal(want) {
			mod[im.Name] = f
			continue
		}
		// Not provided: answer ENOSYS when the signature allows it.
		ft := want
		mod[im.Name] = &HostFunc{Type: ft, Fn: func(c *Caller, s []uint64) error {
			if len(ft.Results) == 1 && ft.Results[0] == I32 {
				s[0] = errnoNosys
				return nil
			}
			return &Trap{Msg: "WASI function " + im.Name + " is not available"}
		}}
	}
	return Imports{WASIModule: mod}
}

// rw implements fd_write and fd_read on the standard streams.
func (w *wasi) rw(c *Caller, fd, iovs, n, resPtr uint32, write bool) uint64 {
	var f any
	switch {
	case write && fd == 1:
		f = w.cfg.Stdout
	case write && fd == 2:
		f = w.cfg.Stderr
	case !write && fd == 0:
		f = w.cfg.Stdin
	default:
		return errnoBadf
	}
	b := mem(c)
	total := uint32(0)
	for i := uint32(0); i < n; i++ {
		p, ok1 := get32(b, iovs+8*i)
		l, ok2 := get32(b, iovs+8*i+4)
		if !ok1 || !ok2 || uint64(p)+uint64(l) > uint64(len(b)) {
			return errnoFault
		}
		buf := b[p : p+l]
		if write {
			if wr, ok := f.(io.Writer); ok && wr != nil {
				_, _ = wr.Write(buf)
			}
			total += l
			continue
		}
		r, ok := f.(io.Reader)
		if !ok || r == nil {
			break
		}
		k, _ := r.Read(buf)
		total += uint32(k)
		if uint32(k) < l {
			break
		}
	}
	if !put32(b, resPtr, total) {
		return errnoFault
	}
	return errnoSuccess
}

// poll waits for clock subscriptions (up to MaxSleep) and reports every
// subscription as ready.
func (w *wasi) poll(c *Caller, in, out, nsubs, neventsPtr uint32) uint64 {
	b := mem(c)
	if nsubs == 0 {
		return errnoInval
	}
	if uint64(in)+48*uint64(nsubs) > uint64(len(b)) || uint64(out)+32*uint64(nsubs) > uint64(len(b)) {
		return errnoFault
	}
	sleep := time.Duration(-1)
	for i := uint32(0); i < nsubs; i++ {
		sub := b[in+48*i:]
		if sub[8] == 0 { // clock
			timeout := time.Duration(binary.LittleEndian.Uint64(sub[24:]))
			if binary.LittleEndian.Uint16(sub[40:])&1 != 0 { // absolute time
				timeout -= time.Since(w.start)
			}
			if sleep < 0 || timeout < sleep {
				sleep = timeout
			}
		} else {
			sleep = 0
		}
	}
	if sleep > w.cfg.MaxSleep {
		sleep = w.cfg.MaxSleep
	}
	if sleep > 0 {
		ctx := c.Context
		if ctx == nil {
			ctx = context.Background()
		}
		t := time.NewTimer(sleep)
		select {
		case <-t.C:
		case <-ctx.Done():
			t.Stop()
		}
	}
	for i := uint32(0); i < nsubs; i++ {
		sub := b[in+48*i:]
		ev := b[out+32*i : out+32*i+32]
		clear(ev)
		copy(ev[0:8], sub[0:8]) // userdata
		ev[10] = sub[8]         // type
	}
	if !put32(b, neventsPtr, nsubs) {
		return errnoFault
	}
	return errnoSuccess
}

// Merge combines import sets (later ones win).
func Merge(sets ...Imports) Imports {
	out := Imports{}
	for _, s := range sets {
		for mod, names := range s {
			if out[mod] == nil {
				out[mod] = map[string]any{}
			}
			for k, v := range names {
				out[mod][k] = v
			}
		}
	}
	return out
}
