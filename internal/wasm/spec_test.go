// SPDX-License-Identifier: MIT OR Apache-2.0

package wasm

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// The WebAssembly 2.0 core test suite (testdata/README.md).

type specValue struct {
	Type  string `json:"type"`
	Value any    `json:"value"`
}

type specAction struct {
	Type   string      `json:"type"`
	Module string      `json:"module"`
	Field  string      `json:"field"`
	Args   []specValue `json:"args"`
}

type specCommand struct {
	Type       string      `json:"type"`
	Line       int         `json:"line"`
	Filename   string      `json:"filename"`
	Name       string      `json:"name"`
	As         string      `json:"as"`
	Action     specAction  `json:"action"`
	Expected   []specValue `json:"expected"`
	Text       string      `json:"text"`
	ModuleType string      `json:"module_type"`
}

type specFile struct {
	Commands []specCommand `json:"commands"`
}

func loadSpec(t *testing.T) map[string]map[string][]byte {
	f, err := os.Open("testdata/spec.tar.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	out := map[string]map[string][]byte{}
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		name := strings.TrimPrefix(h.Name, "./")
		dir, file := path.Split(name)
		dir = strings.TrimSuffix(dir, "/")
		b, _ := io.ReadAll(tr)
		if out[dir] == nil {
			out[dir] = map[string][]byte{}
		}
		out[dir][file] = b
	}
	return out
}

func spectest() Imports {
	print := func(params ...ValType) *HostFunc {
		return &HostFunc{Type: FuncType{Params: params}, Fn: func(*Caller, []uint64) error { return nil }}
	}
	return Imports{"spectest": {
		"print":         print(),
		"print_i32":     print(I32),
		"print_i64":     print(I64),
		"print_f32":     print(F32),
		"print_f64":     print(F64),
		"print_i32_f32": print(I32, F32),
		"print_f64_f64": print(F64, F64),
		"global_i32":    &Global{Type: GlobalType{Type: I32}, Value: 666},
		"global_i64":    &Global{Type: GlobalType{Type: I64}, Value: 666},
		"global_f32":    &Global{Type: GlobalType{Type: F32}, Value: uint64(math.Float32bits(666.6))},
		"global_f64":    &Global{Type: GlobalType{Type: F64}, Value: math.Float64bits(666.6)},
		"table":         NewTable(TableType{Elem: FuncRef, Limits: Limits{Min: 10, Max: 20, HasMax: true}}),
		"memory":        NewMemory(1, 2),
	}}
}

func parseVal(v specValue) (uint64, string) {
	s, _ := v.Value.(string)
	switch {
	case strings.HasPrefix(s, "nan:"):
		return 0, s
	case s == "null":
		return 0, ""
	}
	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return 0, "bad"
	}
	if v.Type == "funcref" || v.Type == "externref" {
		if v.Type == "externref" {
			return n + 1, "" // extern references are their value + 1 (0 is null)
		}
	}
	return n, ""
}

func matches(v specValue, got uint64) bool {
	want, special := parseVal(v)
	switch v.Type {
	case "f32":
		g := uint32(got)
		switch special {
		case "nan:canonical":
			return g&0x7fffffff == 0x7fc00000
		case "nan:arithmetic":
			return g&0x7fc00000 == 0x7fc00000
		}
		return g == uint32(want)
	case "f64":
		switch special {
		case "nan:canonical":
			return got&0x7fffffffffffffff == 0x7ff8000000000000
		case "nan:arithmetic":
			return got&0x7ff8000000000000 == 0x7ff8000000000000
		}
		return got == want
	case "i32":
		return uint32(got) == uint32(want)
	case "funcref":
		if v.Value == "null" {
			return got == 0
		}
		return got != 0
	}
	return got == want
}

// Files known to need features this interpreter does not provide.
var specSkip = map[string]string{
	"simd_address": "SIMD",
}

func TestSpec(t *testing.T) {
	files := loadSpec(t)
	var names []string
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	totals := map[string]int{}
	for _, name := range names {
		if strings.HasPrefix(name, "simd") {
			continue
		}
		if why, ok := specSkip[name]; ok {
			t.Logf("skip %s: %s", name, why)
			continue
		}
		dir := files[name]
		t.Run(name, func(t *testing.T) {
			var sf specFile
			if err := json.Unmarshal(dir[name+".json"], &sf); err != nil {
				t.Fatal(err)
			}
			runSpecFile(t, name, dir, sf, totals)
		})
	}
	t.Logf("spec totals: %v", totals)
}

func runSpecFile(t *testing.T, name string, dir map[string][]byte, sf specFile, totals map[string]int) {
	store := NewStore()
	imports := spectest()
	named := map[string]*Instance{}
	var cur *Instance
	ctx := context.Background()
	cfg := Config{MaxCallDepth: 2000}
	instantiate := func(file string) (*Instance, error) {
		m, err := Decode(dir[file])
		if err != nil {
			return nil, err
		}
		return store.Instantiate(ctx, m, imports, cfg)
	}
	do := func(a specAction) ([]uint64, error) {
		in := cur
		if a.Module != "" {
			in = named[a.Module]
		}
		if in == nil {
			return nil, fmt.Errorf("no module")
		}
		switch a.Type {
		case "invoke":
			var args []uint64
			for _, v := range a.Args {
				x, _ := parseVal(v)
				args = append(args, x)
			}
			return in.Call(ctx, a.Field, args...)
		case "get":
			g, ok := in.Global(a.Field)
			if !ok {
				return nil, fmt.Errorf("no global %s", a.Field)
			}
			return []uint64{g.Value}, nil
		}
		return nil, fmt.Errorf("unknown action %s", a.Type)
	}
	failures := 0
	fail := func(c specCommand, format string, args ...any) {
		failures++
		if failures <= 15 {
			t.Errorf("%s:%d %s: %s", name, c.Line, c.Type, fmt.Sprintf(format, args...))
		}
	}
	for _, c := range sf.Commands {
		totals[c.Type]++
		switch c.Type {
		case "module":
			in, err := instantiate(c.Filename)
			if err != nil {
				fail(c, "%v", err)
				cur = nil
				continue
			}
			cur = in
			if c.Name != "" {
				named[c.Name] = in
			}
		case "register":
			in := cur
			if c.Name != "" {
				in = named[c.Name]
			}
			if in == nil {
				fail(c, "nothing to register")
				continue
			}
			ex := map[string]any{}
			for k, v := range in.exports {
				ex[k] = v
			}
			imports[c.As] = ex
		case "action":
			if _, err := do(c.Action); err != nil {
				fail(c, "%v", err)
			}
		case "assert_return":
			got, err := do(c.Action)
			if err != nil {
				fail(c, "%s: %v", c.Action.Field, err)
				continue
			}
			if len(got) != len(c.Expected) {
				fail(c, "%s: %d results, want %d", c.Action.Field, len(got), len(c.Expected))
				continue
			}
			for i, e := range c.Expected {
				if !matches(e, got[i]) {
					fail(c, "%s%v: result %d = %d (0x%x), want %v %v", c.Action.Field, c.Action.Args, i, got[i], got[i], e.Type, e.Value)
				}
			}
		case "assert_trap", "assert_exhaustion":
			if c.Filename != "" { // module that traps during instantiation
				_, err := instantiate(c.Filename)
				var tr *Trap
				if !errors.As(err, &tr) {
					fail(c, "instantiation: want trap %q, got %v", c.Text, err)
				}
				continue
			}
			_, err := do(c.Action)
			var tr *Trap
			if !errors.As(err, &tr) {
				fail(c, "%s: want trap %q, got %v", c.Action.Field, c.Text, err)
			} else if !strings.Contains(tr.Msg, c.Text) && !(c.Type == "assert_exhaustion" && tr.Msg == TrapCallStack) {
				fail(c, "%s: trap %q, want %q", c.Action.Field, tr.Msg, c.Text)
			}
		case "assert_invalid", "assert_malformed":
			if c.ModuleType == "text" {
				totals["skipped-text"]++
				continue
			}
			if _, err := Decode(dir[c.Filename]); err == nil {
				fail(c, "accepted a module that should be rejected (%s)", c.Text)
			}
		case "assert_unlinkable":
			m, err := Decode(dir[c.Filename])
			if err != nil {
				fail(c, "decode: %v", err)
				continue
			}
			if _, err := store.Instantiate(ctx, m, imports, cfg); !errors.Is(err, ErrLink) {
				fail(c, "want link error %q, got %v", c.Text, err)
			}
		case "assert_uninstantiable":
			_, err := instantiate(c.Filename)
			var tr *Trap
			if !errors.As(err, &tr) {
				fail(c, "want trap at instantiation, got %v", err)
			}
		}
	}
	if failures > 15 {
		t.Errorf("%s: %d failures in total", name, failures)
	}
}
