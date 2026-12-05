// SPDX-License-Identifier: MIT OR Apache-2.0

package plugin

import (
	"context"
	"encoding/base64"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// conform builds a plugin directory with its manifest's build command and
// runs the conformance checks.
func conform(t *testing.T, dir string) {
	t.Helper()
	man, err := Load(filepath.Join(dir, ManifestFile))
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if err := RunBuild(ctx, dir, man, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	res, err := Conformance(ctx, dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range res {
		if !r.Pass {
			t.Errorf("%s: %s: %s", man.Name, r.Name, r.Message)
		} else {
			t.Logf("%s: PASS %s (%v)", man.Name, r.Name, r.Duration.Round(time.Millisecond))
		}
	}
}

func copyDir(t *testing.T, src, dst string) {
	t.Helper()
	filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if info.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dst, rel), b, 0o644)
	})
}

// TestGoSDKExamples builds the Go SDK samples (as WASM and gRPC plugins)
// and checks them against the contract.
func TestGoSDKExamples(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain not found")
	}
	if testing.Short() {
		t.Skip("builds plugins")
	}
	t.Setenv("KMS_FILE_MASTER_KEY", base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef")))
	root := filepath.Join("..", "..", "sdk", "go", "examples")
	ents, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		t.Run(e.Name(), func(t *testing.T) {
			src := filepath.Join(root, e.Name())
			// Build in a copy so the repository stays clean.
			dir := filepath.Join(t.TempDir(), e.Name())
			copyDir(t, src, dir)
			// The copy is outside the SDK module: point it back with a go.mod.
			abs, _ := filepath.Abs(filepath.Join("..", "..", "sdk", "go"))
			gomod := "module example.com/" + e.Name() + "\n\ngo 1.24\n\nrequire github.com/paps-jp/pinion/sdk/go v0.0.0\n\nreplace github.com/paps-jp/pinion/sdk/go => " + filepath.ToSlash(abs) + "\n"
			os.WriteFile(filepath.Join(dir, "go.mod"), []byte(gomod), 0o644)
			conform(t, dir)
		})
	}
}

// TestTSSDKExamples runs the Node.js SDK samples (gRPC plugins) in place.
func TestTSSDKExamples(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not found")
	}
	// The first Node.js start on a cold CI runner (Windows in particular)
	// can take longer than the production deadline.
	defer func(d time.Duration) { handshakeDeadline = d }(handshakeDeadline)
	handshakeDeadline = 90 * time.Second
	root := filepath.Join("..", "..", "sdk", "ts", "examples")
	ents, _ := os.ReadDir(root)
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		t.Run(e.Name(), func(t *testing.T) {
			dir := filepath.Join(root, e.Name())
			if man, err := Load(filepath.Join(dir, ManifestFile)); err == nil && man.Build != nil && os.Getenv("PINION_TEST_ASC") != "1" {
				t.Skip("builds with the AssemblyScript compiler (set PINION_TEST_ASC=1; downloads it with npx)")
			}
			conform(t, dir)
		})
	}
}

// TestRustSDKExamples builds the Rust SDK samples for wasm32-wasip1 (when
// PINION_TEST_RUST=1 and cargo with that target are available).
func TestRustSDKExamples(t *testing.T) {
	if os.Getenv("PINION_TEST_RUST") != "1" {
		t.Skip("set PINION_TEST_RUST=1 (needs cargo and the wasm32-wasip1 target)")
	}
	root := filepath.Join("..", "..", "sdk", "rust", "examples")
	ents, _ := os.ReadDir(root)
	for _, e := range ents {
		if e.IsDir() {
			t.Run(e.Name(), func(t *testing.T) { conform(t, filepath.Join(root, e.Name())) })
		}
	}
}

// TestSearchTextPlugin builds the bundled text search plugin and checks it
// against the search/v1 contract (what `pinion plugin test` runs).
func TestSearchTextPlugin(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain not found")
	}
	if testing.Short() {
		t.Skip("builds a plugin")
	}
	// Built in place: the module refers to the Go SDK by a relative path.
	// One compile at a time: other packages' tests are timing-sensitive.
	t.Setenv("GOFLAGS", "-p=1")
	t.Setenv("GOMAXPROCS", "1")
	dir := filepath.Join("..", "..", "plugins", "search-text")
	conform(t, dir)
}
