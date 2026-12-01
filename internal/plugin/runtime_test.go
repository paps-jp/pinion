// SPDX-License-Identifier: MIT OR Apache-2.0

package plugin

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/paps-jp/pinion/internal/ext"
)

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// build compiles testdata/<dir> (wasm: GOOS=wasip1 c-shared) into out.
func build(t *testing.T, dir, out string, wasmTarget bool) {
	t.Helper()
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not found")
	}
	args := []string{"build", "-o", out}
	if wasmTarget {
		args = append(args, "-buildmode=c-shared")
	}
	cmd := exec.Command(gobin, append(args, ".")...)
	cmd.Dir = filepath.Join("testdata", dir)
	cmd.Env = os.Environ()
	if wasmTarget {
		cmd.Env = append(cmd.Env, "GOOS=wasip1", "GOARCH=wasm", "CGO_ENABLED=0")
	}
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build %s: %v\n%s", dir, err, b)
	}
}

var (
	guestOnce sync.Once
	guestWASM string
	guestGRPC string
)

func guests(t *testing.T) (string, string) {
	guestOnce.Do(func() {
		dir, _ := os.MkdirTemp("", "pinion-plugin-guests")
		guestWASM = filepath.Join(dir, "guest.wasm")
		guestGRPC = filepath.Join(dir, "grpcguest")
		if runtime.GOOS == "windows" {
			guestGRPC += ".exe"
		}
		build(t, "wasmguest", guestWASM, true)
		build(t, "grpcguest", guestGRPC, false)
	})
	if _, err := os.Stat(guestWASM); err != nil {
		t.Skip("guests not built")
	}
	return guestWASM, guestGRPC
}

func writePlugin(t *testing.T, root, name, manifest, binSrc, binName string) {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(binSrc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, binName), raw, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ManifestFile), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestWASMPlugins(t *testing.T) {
	wasmBin, _ := guests(t)
	root := t.TempDir()
	writePlugin(t, root, "guard", `name: guard
version: 1.0.0
api: hook/v1
runtime: wasm
entry: guest.wasm
on_error: fail-closed
config:
  max: "xx"
permissions:
  buckets: ["uploads", "media/in/*"]
limits:
  timeout: 2s
  fuel: 500000000
`, wasmBin, "guest.wasm")
	writePlugin(t, root, "upper", `name: upper
version: 1.0.0
api: transform/v1
runtime: wasm
entry: guest.wasm
on_error: fail-closed
`, wasmBin, "guest.wasm")
	writePlugin(t, root, "events", `name: events
version: 1.0.0
api: event-target/v1
runtime: wasm
entry: guest.wasm
on_error: fail-open
`, wasmBin, "guest.wasm")
	writePlugin(t, root, "broken", "name: broken\nversion: 1.0.0\napi: hook/v1\nruntime: wasm\nentry: guest.wasm\n", filepath.Join(root, "guard", ManifestFile), "guest.wasm")
	var logs syncBuf
	m := NewManager(root, slog.New(slog.NewTextHandler(&logs, nil)))
	defer m.Close()
	start := time.Now()
	if err := m.Load(); err != nil {
		t.Fatal(err)
	}
	t.Logf("loaded 3 Go WASM plugins in %v", time.Since(start))
	st := m.Status()
	if len(st) != 4 || st[0].Name != "broken" || st[0].State != "error" || st[2].Name != "guard" || st[2].State != "ready" {
		t.Fatalf("status: %+v", st)
	}
	h := m.Hook()
	ctx := context.Background()
	if !h.Applies("uploads", "a.txt") || !h.Applies("media", "in/x.png") || h.Applies("media", "out/x.png") || h.Applies("other", "a") {
		t.Fatal("bucket scope")
	}
	for key, want := range map[string]bool{"a.txt": true, "tool.exe": false} {
		d, err := h.BeforeWrite(ctx, ext.WriteRequest{Operation: "PutObject", Bucket: "uploads", Key: key, Size: 10})
		if err != nil || d.Allow != want {
			t.Fatalf("hook %s: %+v %v", key, d, err)
		}
	}
	if d, _ := h.BeforeWrite(ctx, ext.WriteRequest{Bucket: "uploads", Key: "big.bin", Size: 500}); d.Allow || !strings.Contains(d.Reason, "too large") {
		t.Fatalf("config-based limit: %+v", d)
	}
	// An endless loop runs out of fuel or time; fail-closed denies.
	start = time.Now()
	d, _ := h.BeforeWrite(ctx, ext.WriteRequest{Bucket: "uploads", Key: "loop.txt"})
	if d.Allow || !strings.Contains(d.Reason, "guard failed") {
		t.Fatalf("endless loop: %+v", d)
	}
	t.Logf("endless loop stopped after %v", time.Since(start))
	// The plugin still works afterwards (the trapped instance was dropped).
	if d, _ := h.BeforeWrite(ctx, ext.WriteRequest{Bucket: "uploads", Key: "ok.txt"}); !d.Allow {
		t.Fatalf("after a trap: %+v", d)
	}
	// Concurrent calls.
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if d, err := h.BeforeWrite(ctx, ext.WriteRequest{Bucket: "uploads", Key: "c.txt"}); err != nil || !d.Allow {
				t.Errorf("concurrent: %+v %v", d, err)
			}
		}()
	}
	wg.Wait()
	// transform/v1
	if _, err := m.TransformLimit("upper", "b", "k"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.TransformLimit("guard", "b", "k"); err == nil {
		t.Fatal("a hook is not a transform")
	}
	tr, err := m.Transform(ctx, "upper", TransformRequest{Bucket: "b", Key: "k", Body: []byte("hello"), Params: map[string]string{"suffix": "!"}})
	if err != nil || string(tr.Body) != "HELLO!" || tr.ContentType != "text/plain; charset=utf-8" {
		t.Fatalf("transform: %+v %v", tr, err)
	}
	// event-target/v1
	targets := m.EventTargets()
	if len(targets) != 1 || targets[0].ID != "events" {
		t.Fatalf("event targets: %+v", targets)
	}
	// Records carry keys URL-escaped, S3 style; the plugin gets the object
	// key itself. A key that does not unescape is passed through as is.
	payload := `{"Records":[{"eventName":"ObjectCreated:Put","s3":{"bucket":{"name":"b"},"object":{"key":"photo.jpg","size":3}}},` +
		`{"eventName":"ObjectCreated:Put","s3":{"bucket":{"name":"b"},"object":{"key":"dir/name+with+space+%E8%AB%8B%E6%B1%82.txt","size":3}}},` +
		`{"eventName":"ObjectCreated:Put","s3":{"bucket":{"name":"b"},"object":{"key":"bad%zz.txt","size":3}}}]}`
	if err := targets[0].Deliver(ctx, []byte(payload)); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"event photo.jpg", "event dir/name with space 請求.txt", "event bad%zz.txt", "hook a.txt"} {
		if !strings.Contains(logs.String(), want) {
			t.Fatalf("plugin logs lack %q: %s", want, logs.String())
		}
	}
	if strings.Contains(logs.String(), "name+with") {
		t.Fatalf("plugin logs: %s", logs.String())
	}
}

func TestGRPCPlugin(t *testing.T) {
	_, grpcBin := guests(t)
	root := t.TempDir()
	name := "grpcguest"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	writePlugin(t, root, "policy", `name: policy
version: 1.0.0
api: hook/v1
runtime: grpc
entry: ./`+name+`
on_error: fail-closed
config:
  team: infra
`, grpcBin, name)
	t.Setenv("PINION_ROOT_PASSWORD", "must-not-leak")
	m := NewManager(root, slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer m.Close()
	if err := m.Load(); err != nil {
		t.Fatal(err)
	}
	if st := m.Status(); len(st) != 1 || st[0].State != "ready" {
		t.Fatalf("status: %+v", st)
	}
	h := m.Hook()
	ctx := context.Background()
	if d, err := h.BeforeWrite(ctx, ext.WriteRequest{Bucket: "b", Key: "ok.txt"}); err != nil || !d.Allow {
		t.Fatalf("allow: %+v %v", d, err)
	}
	if d, _ := h.BeforeWrite(ctx, ext.WriteRequest{Bucket: "b", Key: "my-secret.txt"}); d.Allow || !strings.Contains(d.Reason, "no secrets (infra)") {
		t.Fatalf("deny: %+v", d)
	}
	// The process crashes: the write is denied (fail-closed) and the plugin
	// is restarted.
	if d, _ := h.BeforeWrite(ctx, ext.WriteRequest{Bucket: "b", Key: "crash"}); d.Allow {
		t.Fatal("crash allowed the write")
	}
	deadline := time.Now().Add(15 * time.Second)
	for {
		d, _ := h.BeforeWrite(ctx, ext.WriteRequest{Bucket: "b", Key: "ok.txt"})
		if d.Allow {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("not restarted: %+v %+v", d, m.Status())
		}
		time.Sleep(200 * time.Millisecond)
	}
	if st := m.Status(); st[0].Restarts < 1 {
		t.Fatalf("restarts: %+v", st)
	}
	// Repeated failures open the circuit breaker.
	for i := 0; i < breakerThreshold; i++ {
		h.BeforeWrite(ctx, ext.WriteRequest{Bucket: "b", Key: "fail"})
	}
	d, _ := h.BeforeWrite(ctx, ext.WriteRequest{Bucket: "b", Key: "ok.txt"})
	if d.Allow || !strings.Contains(d.Reason, "circuit open") || m.Status()[0].State != "circuit-open" {
		t.Fatalf("breaker: %+v %+v", d, m.Status())
	}
}
