// SPDX-License-Identifier: MIT OR Apache-2.0

package wasm

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

var (
	goGuestOnce sync.Once
	goGuest     []byte
	goGuestErr  error
)

// buildGuest compiles testdata/<dir> for GOOS=wasip1.
func buildGuest(t *testing.T, dir string, extra ...string) []byte {
	t.Helper()
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not found")
	}
	out := filepath.Join(t.TempDir(), "guest.wasm")
	args := append([]string{"build", "-o", out}, extra...)
	cmd := exec.Command(gobin, append(args, ".")...)
	cmd.Dir = filepath.Join("testdata", dir)
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm", "CGO_ENABLED=0")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build %s: %v\n%s", dir, err, b)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func runCommand(t *testing.T, bin []byte, args []string, cfg Config) (string, string, error) {
	m, err := Decode(bin)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	var stdout, stderr bytes.Buffer
	imports := WASI(m, WASIConfig{Args: append([]string{"guest"}, args...), Env: []string{"PLUGIN=yes"}, Stdout: &stdout, Stderr: &stderr})
	in, err := NewStore().Instantiate(context.Background(), m, imports, cfg)
	if err != nil {
		t.Fatalf("instantiate: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	_, err = in.Call(ctx, "_start")
	return stdout.String(), stderr.String(), err
}

func TestGoWASIP1Program(t *testing.T) {
	goGuestOnce.Do(func() {})
	bin := buildGuest(t, "goguest")
	start := time.Now()
	out, errOut, err := runCommand(t, bin, []string{"a", "b"}, Config{})
	var exit *ErrExit
	if err != nil && !(errors.As(err, &exit) && exit.Code == 0) {
		t.Fatalf("run: %v\nstdout: %s\nstderr: %s", err, out, errOut)
	}
	t.Logf("Go program ran in %v", time.Since(start))
	want := "results=[0 5000 9999 15000 19999 24997 29997 35000] keys=[brown dog end fox jumps lazy over quick the] the=3 slept=true sha=2b0bd4a5 args=[a b] env=yes\n"
	if !strings.HasPrefix(out, "results=") || !strings.Contains(out, "keys=[brown dog end fox jumps lazy over quick the] the=3 slept=true") ||
		!strings.Contains(out, "args=[a b] env=yes") {
		t.Fatalf("stdout = %q, want like %q", out, want)
	}
	if errOut != "to stderr\n" {
		t.Fatalf("stderr = %q", errOut)
	}
	// os.Exit(3) becomes ErrExit.
	_, _, err = runCommand(t, bin, []string{"fail"}, Config{})
	if !errors.As(err, &exit) || exit.Code != 3 {
		t.Fatalf("exit: %v", err)
	}
	// Fuel stops a guest.
	_, _, err = runCommand(t, bin, nil, Config{Fuel: 100000})
	var tr *Trap
	if !errors.As(err, &tr) || tr.Msg != TrapFuel {
		t.Fatalf("fuel: %v", err)
	}
}
