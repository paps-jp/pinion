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
	"os/signal"
	"path/filepath"
	"time"

	"github.com/paps-jp/pinion/plugins/search-text/cli"
	"github.com/paps-jp/pinion/plugins/search-text/index"
	"github.com/paps-jp/pinion/plugins/search-text/server"
	"github.com/paps-jp/pinion/sdk/go/plugin"
)

// Version is set at build time (-ldflags "-X main.Version=...").
var Version = "0.1.0"

func main() {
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
	plugin.SetInfo("search-text", Version)
	plugin.HandleSearch(&server.Handler{Store: store, Log: log})
	plugin.Main()
}
