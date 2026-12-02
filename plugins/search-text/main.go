// SPDX-License-Identifier: MIT OR Apache-2.0

// Command pinion-search-text is Pinion's bundled text search plugin
// (search/v1): Pinion starts it as a gRPC plugin and sends it the contents
// of the buckets where text search is enabled; people run it as
// `pinion search-text enable|disable|status`.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"time"
	_ "time/tzdata" // time zones for counts by day, also where the system has none

	"github.com/paps-jp/pinion/plugins/search-text/cli"
	"github.com/paps-jp/pinion/plugins/search-text/extract"
	"github.com/paps-jp/pinion/plugins/search-text/index"
	"github.com/paps-jp/pinion/plugins/search-text/sandbox"
	"github.com/paps-jp/pinion/plugins/search-text/server"
	"github.com/paps-jp/pinion/sdk/go/plugin"
)

// Version is set at build time (-ldflags "-X main.Version=...").
var Version = "0.1.0"

// workerEnv marks the extraction worker the plugin starts (sandbox).
const workerEnv = "PINION_SEARCH_TEXT_WORKER"

func main() {
	if os.Getenv(workerEnv) == "1" {
		// The extraction worker: reads Office and PDF files for the plugin.
		if err := sandbox.Serve(os.Stdin, os.Stdout, extract.Extract, sandbox.DefaultMemoryLimit); err != nil {
			fmt.Fprintln(os.Stderr, "pinion-search-text extract worker:", err)
			os.Exit(1)
		}
		return
	}
	if os.Getenv("PINION_PLUGIN_PROTOCOL") == "1" {
		serve()
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	interactive := false
	if st, err := os.Stdin.Stat(); err == nil && st.Mode()&os.ModeCharDevice != 0 {
		interactive = true
	}
	app := &cli.App{Ctx: ctx, Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr, Getenv: os.Getenv, Interactive: interactive}
	code := app.Run(os.Args[1:])
	stop()
	os.Exit(code)
}

func serve() {
	// The server logs the plugin's stderr; only problems are written.
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	dir := os.Getenv("PINION_PLUGIN_DATA_DIR")
	if dir == "" {
		fmt.Fprintln(os.Stderr, "pinion-search-text: PINION_PLUGIN_DATA_DIR is not set (Pinion sets it for the plugins it starts)")
		os.Exit(1)
	}
	store, err := index.Open(filepath.Join(dir, "index"), log)
	if err != nil {
		fmt.Fprintln(os.Stderr, "pinion-search-text:", err)
		os.Exit(1)
	}
	go func() {
		for range time.Tick(time.Hour) {
			store.Maintain()
		}
	}()
	// Office and PDF files are read by a worker process.
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, "pinion-search-text:", err)
		os.Exit(1)
	}
	pool := &sandbox.Pool{Log: log, Command: func() *exec.Cmd {
		cmd := exec.Command(exe)
		cmd.Env = workerEnviron()
		return cmd
	}}
	defer pool.Close()
	index.Extractor = pool.Extract
	plugin.SetInfo("search-text", Version)
	plugin.HandleSearch(&server.Handler{Store: store, Log: log})
	plugin.Main()
}

// workerEnviron is the plugin's environment without the plugin protocol
// variables (the worker needs no token), plus the worker mark.
func workerEnviron() []string {
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "PINION_PLUGIN_") {
			env = append(env, kv)
		}
	}
	return append(env, workerEnv+"=1")
}
