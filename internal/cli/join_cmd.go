// SPDX-License-Identifier: MIT OR Apache-2.0

package cli

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/paps-jp/pinion/internal/clusterdir"
	"github.com/paps-jp/pinion/internal/topology"
)

const joinUsage = "join [TOKEN] [--drives /data{1...4}] [--advertise https://HOST:PORT] [--address :PORT] [--cluster-dir DIR]"

// runJoin adds this machine to a running cluster as a node of a new pool and
// runs the server: the token comes from `pinion cluster add` or the
// Console. The pool is added once all its nodes joined and run.
func runJoin(a *App, args []string) error {
	fl := newFlags()
	drives := fl.String("drives", a.env("PINION_JOIN_DRIVES"))
	advertise := fl.String("advertise", a.env("PINION_ADVERTISE"))
	addr := fl.String("address", a.env("PINION_ADDRESS"))
	dirFlag := fl.String("cluster-dir", a.env("PINION_CLUSTER_DIR"))
	pos, err := fl.Parse(args)
	if err != nil {
		return err
	}
	if len(pos) > 1 {
		return usagef("expected `pinion %s`", joinUsage)
	}
	d := a.clusterDir(*dirFlag)
	if len(pos) == 0 && !d.Exists() {
		// No token: wait to be found and added from a cluster's Console.
		tok, err := a.waitForAdoption(splitList(*drives), *addr)
		if err != nil {
			return err
		}
		pos = []string{tok}
	}
	if d.Exists() {
		// Joined before (a container that restarts runs `join` again).
		c, err := d.Load()
		if err != nil {
			return err
		}
		fmt.Fprintf(a.Stderr, "This machine already joined cluster %s as %s; starting the server.\n", c.ClusterID, c.Self)
	} else if err := a.joinPool(d, pos[0], splitList(*drives), *advertise, *addr); err != nil {
		return err
	}
	serverArgs := []string{"--cluster-dir", d.Path}
	if *addr != "" {
		serverArgs = append(serverArgs, "--address", *addr)
	}
	return runServer(a, serverArgs)
}

// joinPool enrolls this machine with a pool token and records the cluster
// in d.
func (a *App) joinPool(d clusterdir.Dir, tok string, drives []string, advertise, addr string) error {
	info, err := clusterdir.InspectToken(tok)
	if err != nil {
		return err
	}
	if info.Request == "" {
		return errors.New("this token is for a node of the initial pool: run `pinion cluster join TOKEN --advertise https://HOST:PORT`, then `pinion server`")
	}
	port := ""
	if addr != "" {
		_, p, err := net.SplitHostPort(addr)
		if err != nil {
			return usagef("--address %q: %v", addr, err)
		}
		port = p
	}
	if info.Witness {
		fmt.Fprintf(a.Stderr, "Joining the cluster at %s as a witness (no drive)...\n", strings.Join(info.URLs, ", "))
		c, err := clusterdir.JoinPool(a.Ctx, d, tok, clusterdir.JoinOptions{Self: advertise, Port: port})
		if err != nil {
			return err
		}
		fmt.Fprintf(a.Stderr, "Joined cluster %s as the witness %s. Next time, start it with `pinion server`.\n", c.ClusterID, c.Self)
		return nil
	}
	if len(drives) == 0 {
		drives = info.Drives
	}
	if drives, err = topology.ExpandEllipses(drives); err != nil {
		return usagef("--drives: %v", err)
	}
	for i, p := range drives {
		if len(p) >= 3 && p[0] == '/' && p[2] == ':' {
			p = p[1:] // the token's /C:/data -> C:/data (Windows)
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			return err
		}
		if _, err := os.Stat(filepath.Join(abs, ".pinion.sys", "format.json")); err == nil {
			return fmt.Errorf("%s already holds Pinion data; a new node needs empty drives", abs)
		}
		if err := os.MkdirAll(abs, 0o755); err != nil {
			return fmt.Errorf("create drive %s: %w", abs, err)
		}
		drives[i] = filepath.ToSlash(abs)
	}
	fmt.Fprintf(a.Stderr, "Joining the cluster at %s with %d drives...\n", strings.Join(info.URLs, ", "), len(drives))
	c, err := clusterdir.JoinPool(a.Ctx, d, tok, clusterdir.JoinOptions{Self: advertise, Port: port, Drives: drives})
	if err != nil {
		return err
	}
	fmt.Fprintf(a.Stderr, "Joined cluster %s as %s. The new pool is added once all its nodes joined and run;\n"+
		"this node waits until then. Next time, start it with `pinion server`.\n", c.ClusterID, c.Self)
	return nil
}

// clusterAdd asks a running cluster for the nodes of a new pool:
//
//	pinion cluster add ALIAS [--nodes N] [--drives /data{1...4}]
//	pinion cluster add ALIAS --status | --cancel
func (a *App) clusterAdd(alias string, nodes int, drives string, status, cancel, witness bool) error {
	c, err := a.adminClient(alias)
	if err != nil {
		return err
	}
	var out struct {
		Request *struct {
			Nodes   int      `json:"nodes"`
			Drives  []string `json:"drives"`
			Token   string   `json:"token"`
			Command string   `json:"command"`
			Docker  string   `json:"docker"`
			Witness bool     `json:"witness"`
			Joined  []struct {
				Node   string `json:"node"`
				Online bool   `json:"online"`
			} `json:"joined"`
			LastError string `json:"lastError"`
		} `json:"request"`
	}
	switch {
	case cancel:
		if err := c.Admin(a.Ctx, http.MethodDelete, "/cluster/add", nil, nil, nil); err != nil {
			return err
		}
		a.emit(map[string]any{"canceled": true}, "The request for new nodes is canceled; the nodes that joined left the cluster metadata.")
		return nil
	case status:
		if err := c.Admin(a.Ctx, http.MethodGet, "/cluster/add", nil, nil, &out); err != nil {
			return err
		}
	case witness:
		if err := c.Admin(a.Ctx, http.MethodPost, "/cluster/add", nil, map[string]any{"witness": true}, &out); err != nil {
			return err
		}
	default:
		if nodes < 1 {
			return usagef("--nodes N: how many machines form the new pool (or --witness for a witness)")
		}
		body := map[string]any{"nodes": nodes}
		if drives != "" {
			body["drives"] = strings.Fields(strings.ReplaceAll(drives, ",", " "))
		}
		if err := c.Admin(a.Ctx, http.MethodPost, "/cluster/add", nil, body, &out); err != nil {
			return err
		}
	}
	if a.JSON {
		a.printJSON(a.Stdout, out.Request)
		return nil
	}
	r := out.Request
	if r == nil {
		fmt.Fprintln(a.Stdout, "No request for new nodes is open. Open one with `pinion cluster add ALIAS --nodes N`.")
		return nil
	}
	if r.Witness {
		fmt.Fprintf(a.Stdout, "Witness: a machine with no drive that votes in the cluster metadata and holds locks,\n"+
			"so that one of two machines keeps a majority when the other stops (a small VM or a Raspberry Pi is enough).\n\n"+
			"On the witness machine, run:\n\n  %s\n\nor with Docker:\n\n  %s\n\n"+
			"The token gives the machine the root credentials: keep it secret.\n", r.Command, r.Docker)
		return nil
	}
	fmt.Fprintf(a.Stdout, "New pool: %d nodes with %d drives each (%s).\n\n", r.Nodes, len(r.Drives), strings.Join(r.Drives, " "))
	fmt.Fprintf(a.Stdout, "On each new machine, run:\n\n  %s\n\n", r.Command)
	// The server's line names the image of the cluster's version.
	docker := r.Docker
	if docker == "" {
		docker = clusterdir.DockerJoin(r.Token, r.Drives)
	}
	fmt.Fprintf(a.Stdout, "or with Docker:\n\n  %s\n\n", docker)
	fmt.Fprintf(a.Stdout, "Joined: %d of %d\n", len(r.Joined), r.Nodes)
	for _, j := range r.Joined {
		state := "running"
		if !j.Online {
			state = "not answering"
		}
		fmt.Fprintf(a.Stdout, "  %s  %s\n", j.Node, state)
	}
	if r.LastError != "" {
		fmt.Fprintf(a.Stdout, "\nNot added yet: %s\n", r.LastError)
	}
	fmt.Fprintln(a.Stdout, "\nThe token gives a new machine the root credentials: keep it secret. The pool is added once all nodes joined and run.")
	return nil
}
