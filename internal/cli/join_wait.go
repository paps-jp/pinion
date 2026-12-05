// SPDX-License-Identifier: MIT OR Apache-2.0

package cli

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/paps-jp/pinion/internal/discover"
	"github.com/paps-jp/pinion/internal/topology"
	"github.com/paps-jp/pinion/internal/version"
)

// waitForAdoption makes this machine wait to be added from a cluster's
// Console (`pinion join` without a token): it announces itself on the
// network, serves the pairing endpoint on the server's port and prints the
// code to enter. It returns the join token a cluster delivered.
func (a *App) waitForAdoption(drives []string, addr string) (string, error) {
	if addr == "" {
		addr = ":9000"
	}
	if len(drives) == 0 {
		drives = candidateDrives()
	} else {
		exp, err := topology.ExpandEllipses(drives)
		if err != nil {
			return "", usagef("--drives: %v", err)
		}
		drives = exp
	}
	id, err := discover.LoadIdentity(filepath.Join(a.configDir(), "pairing"))
	if err != nil {
		return "", fmt.Errorf("pairing key: %w", err)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return "", fmt.Errorf("listen on %s: %w", addr, err)
	}
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	host, _ := os.Hostname()
	w := discover.NewWaiter(id, discover.Beacon{URL: "https://" + net.JoinHostPort(localIP(), port), Name: host, Drives: drives, Version: version.Version})
	hs := &http.Server{Handler: w, ReadHeaderTimeout: 10 * time.Second, TLSConfig: &tls.Config{Certificates: []tls.Certificate{id.Cert}, MinVersion: tls.VersionTLS12}}
	go hs.ServeTLS(ln, "", "")
	ctx, cancel := context.WithCancel(a.Ctx)
	defer cancel()
	go discover.Announce(ctx, w.Beacon, 2*time.Second, a.logger("info"))
	what := "no drive: it can join as a witness"
	if len(drives) > 0 {
		what = fmt.Sprintf("%d drive(s): %s", len(drives), strings.Join(drives, " "))
	}
	where := "this machine's address"
	if ips := discover.Addresses(); len(ips) > 0 {
		where = "an address of this machine (" + strings.Join(ips, ", ") + ")"
	}
	fmt.Fprintf(a.Stderr, "Waiting to be added to a cluster (%s).\n"+
		"In the cluster's Console, open Cluster → New servers, choose %q and enter the code:  %s\n"+
		"(Not listed? Use \"Find by address\" with %s, port %s; a firewall must let TCP %s in.)\n",
		what, host, discover.FormatCode(id.Code()), where, port, port)
	tok, err := w.Wait(ctx)
	sctx, scancel := context.WithTimeout(context.Background(), 5*time.Second)
	_ = hs.Shutdown(sctx) // the server takes the port next
	scancel()
	if err != nil {
		return "", errors.New("stopped before a cluster added this server")
	}
	fmt.Fprintln(a.Stderr, "A cluster is adding this server.")
	return tok, nil
}

// candidateDrives finds the drives a new server offers when none are given:
// empty directories /data, /data1 ... and /mnt/disk1 ... (Linux and macOS).
func candidateDrives() []string {
	if runtime.GOOS == "windows" {
		return nil
	}
	var out []string
	ok := func(p string) bool {
		st, err := os.Stat(p)
		if err != nil || !st.IsDir() {
			return false
		}
		if _, err := os.Stat(filepath.Join(p, ".pinion.sys", "format.json")); err == nil {
			return false // holds Pinion data already
		}
		return true
	}
	if ok("/data") && !ok("/data1") {
		return []string{"/data"}
	}
	for _, prefix := range []string{"/data", "/mnt/disk"} {
		for i := 1; i <= 64; i++ {
			p := prefix + strconv.Itoa(i)
			if !ok(p) {
				break
			}
			out = append(out, p)
		}
		if len(out) > 0 {
			return out
		}
	}
	return out
}

// localIP guesses an address of this machine on the LAN (the cluster takes
// the address the announcement comes from anyway).
func localIP() string {
	addrs, err := net.InterfaceAddrs()
	if err == nil {
		for _, ad := range addrs {
			if ip, ok := ad.(*net.IPNet); ok && ip.IP.To4() != nil && !ip.IP.IsLoopback() && !ip.IP.IsLinkLocalUnicast() {
				return ip.IP.String()
			}
		}
	}
	return "127.0.0.1"
}
