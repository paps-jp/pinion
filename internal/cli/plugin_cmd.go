// SPDX-License-Identifier: MIT OR Apache-2.0

package cli

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/paps-jp/pinion/internal/plugin"
	"github.com/paps-jp/pinion/internal/server"
)

// `pinion plugin test|dev|new`: the plugin development loop.

func pluginDir(pos []string) (string, error) {
	dir := "."
	if len(pos) > 0 {
		dir = pos[0]
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(filepath.Join(abs, plugin.ManifestFile)); err != nil {
		return "", usagef("%s has no %s (create a plugin with `pinion plugin new NAME`)", abs, plugin.ManifestFile)
	}
	return abs, nil
}

func runPluginTest(a *App, args []string) error {
	fl := newFlags()
	noBuild := fl.Bool("no-build")
	pos, err := fl.Parse(args)
	if err != nil {
		return err
	}
	dir, err := pluginDir(pos)
	if err != nil {
		return err
	}
	man, err := plugin.Load(filepath.Join(dir, plugin.ManifestFile))
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(a.Ctx, 10*time.Minute)
	defer cancel()
	if !*noBuild && man.Build != nil {
		if !a.JSON {
			fmt.Fprintf(a.Stderr, "building %s: %s\n", man.Name, strings.Join(man.Build.Command, " "))
		}
		if err := plugin.RunBuild(ctx, dir, man, a.Stderr); err != nil {
			return err
		}
	}
	res, err := plugin.Conformance(ctx, dir, slog.New(slog.NewTextHandler(a.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})))
	if err != nil {
		return err
	}
	failed := 0
	for _, r := range res {
		status := "PASS"
		if !r.Pass {
			status = "FAIL"
			failed++
		}
		line := fmt.Sprintf("%s  %-48s %6s", status, r.Name, r.Duration.Round(time.Millisecond))
		if r.Message != "" {
			line += "\n      " + r.Message
		}
		a.emit(r, line)
	}
	if failed > 0 {
		return fmt.Errorf("%d of %d checks failed", failed, len(res))
	}
	if !a.JSON {
		fmt.Fprintf(a.Stdout, "%s %s (%s, %s): all %d checks passed.\n", man.Name, man.Version, man.API, man.Runtime, len(res))
	}
	return nil
}

// sourceStamp returns the newest modification time of the plugin's
// sources (build outputs excluded).
func sourceStamp(dir string, man *plugin.Manifest) time.Time {
	var newest time.Time
	skip := map[string]bool{"target": true, "node_modules": true, ".git": true}
	entry := filepath.Clean(filepath.Join(dir, man.Entry))
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if skip[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if filepath.Clean(p) == entry || strings.HasSuffix(p, ".wasm") || strings.HasSuffix(p, ".exe") {
			return nil
		}
		if info, err := d.Info(); err == nil && info.ModTime().After(newest) {
			newest = info.ModTime()
		}
		return nil
	})
	return newest
}

func runPluginDev(a *App, args []string) error {
	fl := newFlags()
	addr := fl.String("address", "127.0.0.1:9000")
	noBuild := fl.Bool("no-build")
	pos, err := fl.Parse(args)
	if err != nil {
		return err
	}
	dir, err := pluginDir(pos)
	if err != nil {
		return err
	}
	man, err := plugin.Load(filepath.Join(dir, plugin.ManifestFile))
	if err != nil {
		return err
	}
	ctx := a.Ctx
	build := func() error {
		if *noBuild || man.Build == nil {
			return nil
		}
		fmt.Fprintf(a.Stderr, "building %s: %s\n", man.Name, strings.Join(man.Build.Command, " "))
		return plugin.RunBuild(ctx, dir, man, a.Stderr)
	}
	if err := build(); err != nil {
		return err
	}
	base, err := os.MkdirTemp("", "pinion-plugin-dev-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(base)
	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w (choose another port with --address)", *addr, err)
	}
	log := slog.New(slog.NewTextHandler(a.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	emptyPlugins := filepath.Join(base, "plugins")
	os.MkdirAll(emptyPlugins, 0o755)
	inst, err := server.New(ctx, server.Config{Drives: []string{filepath.Join(base, "data")}, Address: ln.Addr().String(),
		RootUser: devUser, RootPassword: devPassword, Region: "us-east-1", Dev: true, Log: log, PluginsDir: emptyPlugins,
		NotifyTargets: nil})
	if err != nil {
		ln.Close()
		return err
	}
	defer inst.Close()
	if err := inst.Plugins.LoadPlugin(dir); err != nil {
		fmt.Fprintf(a.Stderr, "the plugin did not load: %v (fix it; it is reloaded when the files change)\n", err)
	}
	inst.Start(ctx)
	hs := &http.Server{Handler: inst.Handler, ReadHeaderTimeout: 30 * time.Second}
	go hs.Serve(ln)
	defer hs.Close()
	url := localURL(ln.Addr().String())
	fmt.Fprintf(a.Stdout, "Plugin dev server for %s (%s) at %s\n  credentials: %s / %s\n  try: pinion alias set dev %s %s %s\n", man.Name, man.API, url, devUser, devPassword, url, devUser, devPassword)
	switch man.API {
	case "hook/v1":
		fmt.Fprintln(a.Stdout, "  then: pinion mb dev/test && pinion cp FILE dev/test/  (the hook decides)")
	case "transform/v1":
		fmt.Fprintf(a.Stdout, "  then: GET %s/BUCKET/KEY?x-pinion-transform=%s (signed, e.g. a presigned URL)\n", url, man.Name)
	case "event-target/v1":
		fmt.Fprintf(a.Stdout, "  then: pinion events add dev/BUCKET arn:pinion:sqs::%s:plugin --event put\n", man.Name)
	}
	fmt.Fprintln(a.Stdout, "Watching for changes (Ctrl+C to stop).")
	stamp := sourceStamp(dir, man)
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
			s := sourceStamp(dir, man)
			if !s.After(stamp) {
				continue
			}
			stamp = s
			if m2, err := plugin.Load(filepath.Join(dir, plugin.ManifestFile)); err == nil {
				man = m2
			}
			if err := build(); err != nil {
				fmt.Fprintf(a.Stderr, "build failed: %v\n", err)
				continue
			}
			if err := inst.Plugins.LoadPlugin(dir); err != nil {
				fmt.Fprintf(a.Stderr, "reload failed: %v\n", err)
				continue
			}
			fmt.Fprintf(a.Stdout, "%s reloaded\n", time.Now().Format(time.TimeOnly))
		}
	}
}
