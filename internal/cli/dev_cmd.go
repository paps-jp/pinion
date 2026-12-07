// SPDX-License-Identifier: MIT OR Apache-2.0

package cli

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/paps-jp/pinion/internal/console"
	"github.com/paps-jp/pinion/internal/server"
	"github.com/paps-jp/pinion/internal/version"
)

const devUsage = "dev [--nodes 4] [--drives 4] [--address 127.0.0.1:9000] [--data DIR] [--no-alias]"

// runDev starts a whole multi-node cluster in one process for learning and
// testing: every node has its own port and drives, the nodes talk over the
// internal RPC like real ones, and fault injection (`pinion chaos`) is on.
func runDev(a *App, args []string) error {
	fl := newFlags()
	nodesStr := fl.String("nodes", "4")
	drivesStr := fl.String("drives", "4")
	addr := fl.String("address", "127.0.0.1:9000", "a")
	consoleAddr := fl.String("console-address", "127.0.0.1:9001")
	dataDir := fl.String("data", "")
	noAlias := fl.Bool("no-alias")
	pos, err := fl.Parse(args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return usagef("unexpected argument %q", pos[0])
	}
	nNodes, err := strconv.Atoi(*nodesStr)
	if err != nil || nNodes < 1 || nNodes > 32 {
		return usagef("--nodes must be 1 to 32")
	}
	nDrives, err := strconv.Atoi(*drivesStr)
	if err != nil || nDrives < 1 || nDrives > 16 {
		return usagef("--drives must be 1 to 16")
	}
	if nNodes*nDrives < 2 {
		return usagef("a dev cluster needs at least 2 drives in total")
	}
	base := *dataDir
	if base == "" {
		if base, err = os.MkdirTemp("", "pinion-dev-cluster-"); err != nil {
			return err
		}
		defer os.RemoveAll(base)
	}
	if base, err = filepath.Abs(base); err != nil {
		return err
	}
	log := a.logger("")
	ctx, stop := signal.NotifyContext(a.Ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	type devNode struct {
		ln   net.Listener
		url  string
		gate *server.Gate
		hs   *http.Server
		inst *server.Instance
	}
	nodes := make([]*devNode, nNodes)
	var endpoints []string
	for i := range nodes {
		listen := "127.0.0.1:0"
		if i == 0 {
			listen = *addr
		}
		ln, err := net.Listen("tcp", listen)
		if err != nil {
			for _, n := range nodes[:i] {
				n.ln.Close()
			}
			return fmt.Errorf("listen on %s: %w", listen, err)
		}
		nd := &devNode{ln: ln, url: localURL(ln.Addr().String()), gate: server.NewGate()}
		nodes[i] = nd
		for d := 1; d <= nDrives; d++ {
			p := filepath.ToSlash(filepath.Join(base, fmt.Sprintf("node%d", i+1), fmt.Sprintf("d%d", d)))
			if !strings.HasPrefix(p, "/") {
				p = "/" + p
			}
			endpoints = append(endpoints, nd.url+p)
		}
	}
	errc := make(chan error, nNodes+1)
	for _, nd := range nodes {
		nd.hs = &http.Server{Handler: nd.gate, ReadHeaderTimeout: 30 * time.Second}
		server.ConfigureHTTP2(nd.hs)
		go func(nd *devNode) { errc <- nd.hs.Serve(nd.ln) }(nd)
	}
	defer func() {
		for _, nd := range nodes {
			nd.hs.Close()
			if nd.inst != nil {
				nd.inst.Close()
			}
		}
	}()
	var wg sync.WaitGroup
	startErr := make([]error, nNodes)
	for i, nd := range nodes {
		wg.Add(1)
		go func(i int, nd *devNode) {
			defer wg.Done()
			drives := endpoints
			if nNodes == 1 {
				drives = nil
				for d := 1; d <= nDrives; d++ {
					drives = append(drives, filepath.Join(base, "node1", fmt.Sprintf("d%d", d)))
				}
			}
			inst, err := server.New(ctx, server.Config{
				Drives: drives, Address: nd.ln.Addr().String(), Gate: nd.gate,
				RootUser: devUser, RootPassword: devPassword, Region: "us-east-1",
				Chaos: true, Dev: true, HealInterval: time.Hour, Log: log,
			})
			if err != nil {
				startErr[i] = fmt.Errorf("node%d: %w", i+1, err)
				return
			}
			nd.inst = inst
			nd.gate.Ready(inst.Handler)
			inst.Start(ctx)
		}(i, nd)
	}
	wg.Wait()
	for _, err := range startErr {
		if err != nil {
			return err
		}
	}
	first := nodes[0]
	aliasSet := false
	if !*noAlias {
		if aliasSet, err = a.registerLocalAlias(first.url, devUser, devPassword, ""); err != nil {
			log.Warn("could not register the \"local\" alias", "err", err)
		}
	}
	consoleURL := ""
	if *consoleAddr != "" && *consoleAddr != "off" {
		if cln, err := net.Listen("tcp", *consoleAddr); err == nil {
			consoleURL = localURL(cln.Addr().String())
			first.inst.SetConsoleAddress(cln.Addr().String())
			cs := &http.Server{Handler: console.New(first.inst.Handler, first.inst.IAM, "us-east-1", log), ReadHeaderTimeout: 30 * time.Second}
			go func() { errc <- cs.Serve(cln) }()
			defer cs.Close()
		} else {
			log.Warn("the web console is disabled: its port is in use", "address", *consoleAddr)
		}
	}
	e := first.inst.Erasure
	if a.JSON {
		var urls []string
		for _, nd := range nodes {
			urls = append(urls, nd.url)
		}
		a.printJSON(a.Stdout, map[string]any{"status": "ready", "version": version.Version, "endpoint": first.url, "nodes": urls,
			"drivesPerNode": nDrives, "erasure": e, "console": consoleURL, "rootUser": devUser, "rootPassword": devPassword,
			"alias": map[bool]string{true: "local", false: ""}[aliasSet], "data": base})
	} else {
		w := a.Stdout
		fmt.Fprintf(w, "Pinion %s dev cluster: %d node(s) x %d drive(s), %d set(s) of %d, EC:%d\n", version.Version, nNodes, nDrives, e.Sets, e.SetSize, e.Parity)
		for i, nd := range nodes {
			fmt.Fprintf(w, "  node%-2d     : %s\n", i+1, nd.url)
		}
		if consoleURL != "" {
			fmt.Fprintf(w, "  Console    : %s\n", consoleURL)
		}
		fmt.Fprintf(w, "  Data       : %s%s\n", base, map[bool]string{true: " (kept)", false: " (deleted on exit)"}[*dataDir != ""])
		fmt.Fprintf(w, "  Root user  : %s / %s\n", devUser, devPassword)
		if aliasSet {
			fmt.Fprintln(w, "  Try        : pinion mb local/demo && pinion cp FILE local/demo/")
			fmt.Fprintln(w, "               pinion chaos kill-drive local node2/d1   # then read the file again")
			fmt.Fprintln(w, "               pinion verify local && pinion admin heal local")
		}
	}
	select {
	case <-ctx.Done():
	case err := <-errc:
		if err != nil && err != http.ErrServerClosed {
			return err
		}
	}
	log.Info("shutting down the dev cluster")
	sctx, cancel := context.WithTimeout(context.Background(), server.ShutdownTimeout)
	defer cancel()
	for _, nd := range nodes {
		_ = nd.hs.Shutdown(sctx)
	}
	return nil
}
