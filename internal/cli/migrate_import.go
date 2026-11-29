// SPDX-License-Identifier: MIT OR Apache-2.0

package cli

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/paps-jp/pinion/internal/client"
	"github.com/paps-jp/pinion/internal/migrate"
	"github.com/paps-jp/pinion/internal/minioformat"
	"github.com/paps-jp/pinion/internal/server"
	"github.com/paps-jp/pinion/internal/topology"
)

type importOptions struct {
	plan       bool
	sample     int
	maxObjects int64
	run        migrate.RunOptions
	state      stateOptions
	verbose    bool
	retry      bool
}

// runImport implements `pinion migrate import DRIVE... TARGET`: the drives of
// a stopped MinIO deployment are opened read-only and served by an
// in-process S3 server on the loopback interface, which `migrate plan` or
// `migrate run` then read like any other source.
func (a *App) runImport(args []string, o importOptions) error {
	if len(args) < 2 {
		return usagef("migrate import needs the MinIO drive directories and a TARGET alias")
	}
	dirs, err := topology.ExpandEllipses(args[:len(args)-1])
	if err != nil {
		return usagef("%v", err)
	}
	dst, err := a.parseTarget(args[len(args)-1], true)
	if err != nil {
		return err
	}
	if dst.Key != "" {
		return usagef("TARGET must be ALIAS or ALIAS/BUCKET")
	}
	if dst.Bucket != "" {
		o.run.Buckets = []string{dst.Bucket}
	}
	dep, err := minioformat.Open(dirs)
	if err != nil {
		return fmt.Errorf("open the MinIO drives: %w", err)
	}
	missing := 0
	for _, s := range dep.Sets {
		for _, d := range s.Drives {
			if d == "" {
				missing++
			}
		}
	}
	fmt.Fprintf(a.Stderr, "MinIO deployment %s: %d erasure set(s), %d drive(s) opened read-only", dep.ID, len(dep.Sets), len(dirs))
	if missing > 0 {
		fmt.Fprintf(a.Stderr, ", %d missing (rebuilt from parity)", missing)
	}
	fmt.Fprintln(a.Stderr, ". Stop MinIO before importing: files that change while they are read fail their ETag check.")

	src, stop, err := serveDeployment(a, dep)
	if err != nil {
		return err
	}
	defer stop()
	if o.plan {
		p, err := migrate.MakePlan(a.Ctx, src, dst.c, migrate.PlanOptions{Buckets: o.run.Buckets, Sample: o.sample, MaxObjects: o.maxObjects,
			Progress: a.planProgress(), ProgressInterval: 5 * time.Second})
		if err != nil {
			return err
		}
		if a.JSON {
			a.printJSON(a.Stdout, p)
			return nil
		}
		printPlan(a.Stdout, p, "minio-drives", dst.Alias, "pinion migrate import "+strings.Join(args, " ")+" --versions all")
		return nil
	}
	// The loopback endpoint changes on every run: the state is keyed by the
	// MinIO deployment instead.
	o.run.SourceID, o.run.TargetID = "minio-deployment:"+dep.ID, dst.c.Endpoint.String()
	if err := a.setState(&o.run, o.state, "import"); err != nil {
		return err
	}
	return a.runMigration(src, dst.c, o.run, o.verbose, o.retry)
}

// serveDeployment starts a read-only S3 server for dep on 127.0.0.1 with
// random root credentials and returns a client for it.
func serveDeployment(a *App, dep *minioformat.Deployment) (*client.Client, func(), error) {
	state, err := os.MkdirTemp("", "pinion-import-")
	if err != nil {
		return nil, nil, err
	}
	key := make([]byte, 24)
	rand.Read(key)
	user, pass := "import-"+hex.EncodeToString(key[:6]), hex.EncodeToString(key[6:])
	plugins := filepath.Join(state, "plugins")
	os.MkdirAll(plugins, 0o755)
	inst, err := server.New(a.Ctx, server.Config{
		Drives: []string{filepath.Join(state, "state")}, Backend: minioformat.NewBackend(dep),
		RootUser: user, RootPassword: pass, Region: "us-east-1", PluginsDir: plugins,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		os.RemoveAll(state)
		return nil, nil, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		inst.Close()
		os.RemoveAll(state)
		return nil, nil, err
	}
	hs := &http.Server{Handler: inst.Handler, ReadHeaderTimeout: 30 * time.Second}
	go hs.Serve(ln)
	stop := func() {
		hs.Close()
		inst.Close()
		os.RemoveAll(state)
	}
	c, err := client.New("http://"+ln.Addr().String(), user, pass, "us-east-1")
	if err != nil {
		stop()
		return nil, nil, err
	}
	return c, stop, nil
}
