// SPDX-License-Identifier: MIT OR Apache-2.0

package plugin

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/paps-jp/pinion/internal/wasm"
)

// WASM plugins (ABI v1, docs/plugins/abi-v1.md): the module exports
// memory, pinion_alloc(size i32) -> ptr i32 and one function per extension
// point taking (ptr, len) of a protobuf request and returning an i64 that
// packs ptr<<32 | len of the protobuf response. Reactor modules
// (_initialize) are initialized once per instance; instances are pooled
// and dropped after a trap.

var wasmExports = map[string]string{
	"BeforeWrite": "pinion_hook",
	"Transform":   "pinion_transform",
	"OnEvents":    "pinion_event",
}

// WASM is a loaded WASM plugin.
type WASM struct {
	manifest *Manifest
	module   *wasm.Module
	cfg      wasm.Config
	timeout  time.Duration
	log      *slog.Logger
	pool     chan *wasm.Instance
	calls    atomic.Int64
	failures atomic.Int64
	lastErr  atomic.Value // string
}

// DefaultMemory, DefaultFuel and DefaultTimeout apply when the manifest sets
// no limits.
const (
	DefaultMemory  = 64 << 20
	DefaultFuel    = 2_000_000_000
	DefaultTimeout = 5 * time.Second
)

func parseSize(s string) int64 {
	if s == "" {
		return 0
	}
	mult := map[string]int64{"KiB": 1 << 10, "MiB": 1 << 20, "GiB": 1 << 30}
	for suf, m := range mult {
		if n, ok := strings.CutSuffix(s, suf); ok {
			v, _ := strconv.ParseInt(n, 10, 64)
			return v * m
		}
	}
	return 0
}

// LoadWASM compiles the plugin's module.
func LoadWASM(m *Manifest, path string, log *slog.Logger) (*WASM, error) {
	bin, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	mod, err := wasm.Decode(bin)
	if err != nil {
		return nil, fmt.Errorf("plugin %s: %w", m.Name, err)
	}
	if _, ok := mod.ExportedFunc("pinion_alloc"); !ok {
		return nil, fmt.Errorf("plugin %s: the module does not export pinion_alloc (see docs/plugins/abi-v1.md)", m.Name)
	}
	memLimit := parseSize(m.Limits.Memory)
	if memLimit <= 0 {
		memLimit = DefaultMemory
	}
	fuel := m.Limits.Fuel
	if fuel <= 0 {
		fuel = DefaultFuel
	}
	timeout := DefaultTimeout
	if d, err := time.ParseDuration(m.Limits.Timeout); err == nil && d > 0 {
		timeout = d
	}
	p := &WASM{manifest: m, module: mod, timeout: timeout, log: log.With("plugin", m.Name),
		cfg:  wasm.Config{MaxMemoryPages: uint32(memLimit / wasm.PageSize), Fuel: fuel},
		pool: make(chan *wasm.Instance, 4)}
	// Instantiate once now so a broken module fails at load time.
	in, err := p.instantiate(context.Background())
	if err != nil {
		return nil, err
	}
	p.pool <- in
	return p, nil
}

// Manifest returns the plugin's manifest.
func (p *WASM) Manifest() *Manifest { return p.manifest }

type logWriter struct {
	log   *slog.Logger
	level slog.Level
	buf   bytes.Buffer
}

func (w *logWriter) Write(b []byte) (int, error) {
	w.buf.Write(b)
	for {
		line, err := w.buf.ReadString('\n')
		if err != nil {
			w.buf.Reset()
			w.buf.WriteString(line)
			if w.buf.Len() > 4096 {
				w.log.Log(context.Background(), w.level, strings.TrimSpace(w.buf.String()))
				w.buf.Reset()
			}
			return len(b), nil
		}
		w.log.Log(context.Background(), w.level, strings.TrimRight(line, "\n"))
	}
}

func (p *WASM) instantiate(ctx context.Context) (*wasm.Instance, error) {
	host := wasm.Imports{"pinion": {
		"log": &wasm.HostFunc{Type: wasm.FuncType{Params: []wasm.ValType{wasm.I32, wasm.I32, wasm.I32}},
			Fn: func(c *wasm.Caller, s []uint64) error {
				b, ok := c.Memory().Read(uint32(s[1]), min(uint32(s[2]), 4096))
				if !ok {
					return &wasm.Trap{Msg: wasm.TrapMemory}
				}
				lvl := []slog.Level{slog.LevelDebug, slog.LevelInfo, slog.LevelWarn, slog.LevelError}[min(int(uint32(s[0])), 3)]
				p.log.Log(c.Context, lvl, string(b))
				return nil
			}},
	}}
	env := []string{"PINION_PLUGIN=" + p.manifest.Name}
	imports := wasm.Merge(wasm.WASI(p.module, wasm.WASIConfig{
		Args: []string{p.manifest.Name}, Env: env,
		Stdout: &logWriter{log: p.log, level: slog.LevelInfo}, Stderr: &logWriter{log: p.log, level: slog.LevelWarn},
	}), host)
	ctx, cancel := context.WithTimeout(ctx, max(p.timeout, 10*time.Second))
	defer cancel()
	in, err := wasm.NewStore().Instantiate(ctx, p.module, imports, p.cfg)
	if err != nil {
		return nil, fmt.Errorf("plugin %s: %w", p.manifest.Name, err)
	}
	if _, ok := p.module.ExportedFunc("_initialize"); ok {
		if _, err := in.Call(ctx, "_initialize"); err != nil {
			return nil, fmt.Errorf("plugin %s: _initialize: %w", p.manifest.Name, err)
		}
	}
	return in, nil
}

// ErrNotProvided reports an extension point the plugin does not implement.
var ErrNotProvided = errors.New("the plugin does not implement this extension point")

// Call runs one extension point function (BeforeWrite, Transform,
// OnEvents) with a protobuf request.
func (p *WASM) Call(ctx context.Context, method string, req []byte) ([]byte, error) {
	export, ok := wasmExports[method]
	if !ok {
		return nil, fmt.Errorf("%w: %s (WASM plugins provide hook/v1, transform/v1 and event-target/v1)", ErrNotProvided, method)
	}
	if _, ok := p.module.ExportedFunc(export); !ok {
		return nil, fmt.Errorf("%w: the module does not export %s", ErrNotProvided, export)
	}
	p.calls.Add(1)
	out, err := p.call(ctx, export, req)
	if err != nil {
		p.failures.Add(1)
		p.lastErr.Store(err.Error())
	}
	return out, err
}

func (p *WASM) call(ctx context.Context, export string, req []byte) ([]byte, error) {
	var in *wasm.Instance
	select {
	case in = <-p.pool:
	default:
		var err error
		if in, err = p.instantiate(ctx); err != nil {
			return nil, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	res, err := p.invoke(ctx, in, export, req)
	if err != nil {
		return nil, fmt.Errorf("plugin %s: %w", p.manifest.Name, err) // the instance is dropped
	}
	select {
	case p.pool <- in:
	default:
	}
	return res, nil
}

func (p *WASM) invoke(ctx context.Context, in *wasm.Instance, export string, req []byte) ([]byte, error) {
	r, err := in.Call(ctx, "pinion_alloc", uint64(len(req)))
	if err != nil {
		return nil, err
	}
	ptr := uint32(r[0])
	if in.Memory() == nil || !in.Memory().Write(ptr, req) {
		return nil, errors.New("pinion_alloc returned memory out of bounds")
	}
	r, err = in.Call(ctx, export, uint64(ptr), uint64(len(req)))
	if err != nil {
		return nil, err
	}
	optr, olen := uint32(r[0]>>32), uint32(r[0])
	out, ok := in.Memory().Read(optr, olen)
	if !ok {
		return nil, fmt.Errorf("%s returned memory out of bounds", export)
	}
	return bytes.Clone(out), nil
}

// Status describes the plugin.
func (p *WASM) Status() Status {
	s := Status{Name: p.manifest.Name, Version: p.manifest.Version, API: p.manifest.API, Runtime: "wasm",
		State: "ready", Calls: p.calls.Load(), Failures: p.failures.Load()}
	if v, ok := p.lastErr.Load().(string); ok {
		s.LastError = v
	}
	return s
}

// Close releases the instances.
func (p *WASM) Close() error {
	for {
		select {
		case <-p.pool:
		default:
			return nil
		}
	}
}

// Status describes a loaded plugin.
type Status struct {
	Name      string   `json:"name"`
	Version   string   `json:"version"`
	API       string   `json:"api"`
	Runtime   string   `json:"runtime"`
	State     string   `json:"state"` // ready, starting, failing, circuit-open, stopped
	Calls     int64    `json:"calls"`
	Failures  int64    `json:"failures"`
	LastError string   `json:"lastError,omitempty"`
	Restarts  int64    `json:"restarts,omitempty"`
	Buckets   []string `json:"buckets,omitempty"`
}
