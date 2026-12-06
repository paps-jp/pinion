// SPDX-License-Identifier: MIT OR Apache-2.0

package server_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/paps-jp/pinion/internal/client"
	"github.com/paps-jp/pinion/internal/clusterdir"
	"github.com/paps-jp/pinion/internal/discover"
	"github.com/paps-jp/pinion/internal/version"
)

// A new server waiting with `pinion join` and no token is found by address
// from a cluster, added with the code it shows, and joins as a pool; another
// one joins as a witness. A wrong code is refused.
func TestDiscoverAndAdopt(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	base := filepath.ToSlash(t.TempDir())
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	node := &tlsNode{ln: ln, url: "https://localhost:" + port, dir: clusterdir.Dir{Path: filepath.Join(t.TempDir(), "c1")}}
	defer node.stop()
	var pool0 []string
	for d := 1; d <= 2; d++ {
		pool0 = append(pool0, node.url+drivePath(base, 1, d))
	}
	if _, err := clusterdir.Init(node.dir, node.url, pool0); err != nil {
		t.Fatal(err)
	}
	if err := startTLSNode(t, ctx, node); err != nil {
		t.Fatal(err)
	}
	caPEM, _ := os.ReadFile(node.dir.CAFile())
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(caPEM)
	adm, err := client.New(node.url, rootUser, rootPass, "us-east-1")
	if err != nil {
		t.Fatal(err)
	}
	adm.HTTP = &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}}}

	// wait runs a server waiting to be added, as `pinion join` does.
	wait := func(name string, drives []string) (*discover.Waiter, net.Listener, *http.Server) {
		t.Helper()
		id, err := discover.LoadIdentity(filepath.Join(t.TempDir(), name))
		if err != nil {
			t.Fatal(err)
		}
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		w := discover.NewWaiter(id, discover.Beacon{URL: "https://" + l.Addr().String(), Name: name, Drives: drives, Version: version.Version})
		hs := &http.Server{Handler: w, TLSConfig: &tls.Config{Certificates: []tls.Certificate{id.Cert}}}
		go hs.ServeTLS(l, "", "")
		return w, l, hs
	}
	newDrives := []string{drivePath(base, 2, 1), drivePath(base, 2, 2)}
	w, wl, whs := wait("new-box", newDrives)

	var found struct {
		ID         string `json:"id"`
		Name       string `json:"name"`
		Compatible bool   `json:"compatible"`
	}
	for deadline := time.Now().Add(20 * time.Second); ; {
		// (the cluster CA reaches the metadata shortly after the node starts)
		err := adm.Admin(ctx, http.MethodPost, "/cluster/discover/probe", nil, map[string]any{"address": wl.Addr().String()}, &found)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("probe: %v", err)
		}
		time.Sleep(200 * time.Millisecond)
	}
	if found.Name != "new-box" || !found.Compatible {
		t.Fatalf("found: %+v", found)
	}
	var list struct {
		Servers []struct {
			ID string `json:"id"`
		} `json:"servers"`
	}
	if err := adm.Admin(ctx, http.MethodGet, "/cluster/discover", nil, nil, &list); err != nil || len(list.Servers) != 1 || list.Servers[0].ID != found.ID {
		t.Fatalf("list: %+v %v", list, err)
	}
	code := w.ID.Code()
	wrong := fmt.Sprintf("%06d", (mustAtoi(code)+1)%1000000)
	if err := adm.Admin(ctx, http.MethodPost, "/cluster/discover/adopt", nil, map[string]any{"machines": []map[string]string{{"id": found.ID, "code": wrong}}}, nil); err == nil ||
		!strings.Contains(err.Error(), "WrongCode") || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("a wrong code: %v", err)
	}
	var adopted struct {
		Request struct {
			Nodes int `json:"nodes"`
		} `json:"request"`
	}
	for deadline := time.Now().Add(20 * time.Second); ; {
		err := adm.Admin(ctx, http.MethodPost, "/cluster/discover/adopt", nil,
			map[string]any{"machines": []map[string]string{{"id": found.ID, "code": discover.FormatCode(code)}}, "as": "pool"}, &adopted)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("adopt: %v", err)
		}
		time.Sleep(200 * time.Millisecond)
	}
	if adopted.Request.Nodes != 1 {
		t.Fatalf("request: %+v", adopted)
	}
	wctx, wcancel := context.WithTimeout(ctx, 10*time.Second)
	tok, err := w.Wait(wctx)
	wcancel()
	if err != nil {
		t.Fatalf("the new server received no token: %v", err)
	}
	whs.Close()
	// The new server joins with the token, as `pinion join` goes on to do,
	// on the port it waited on.
	_, nport, _ := net.SplitHostPort(wl.Addr().String())
	newNode := &tlsNode{url: "https://127.0.0.1:" + nport, dir: clusterdir.Dir{Path: filepath.Join(t.TempDir(), "c2")}}
	defer newNode.stop()
	if _, err := clusterdir.JoinPool(ctx, newNode.dir, tok, clusterdir.JoinOptions{Port: nport}); err != nil {
		t.Fatalf("join: %v", err)
	}
	if err := startTLSNode(t, ctx, newNode); err != nil {
		t.Fatalf("start the new node: %v", err)
	}
	var pools struct {
		Pools []struct {
			State string `json:"state"`
		} `json:"pools"`
	}
	for deadline := time.Now().Add(30 * time.Second); ; {
		_ = adm.Admin(ctx, http.MethodGet, "/pools", nil, nil, &pools)
		if len(pools.Pools) == 2 && pools.Pools[1].State == "active" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("pools: %+v", pools.Pools)
		}
		time.Sleep(200 * time.Millisecond)
	}

	for deadline := time.Now().Add(20 * time.Second); ; {
		var st struct {
			Request any `json:"request"`
		}
		_ = adm.Admin(ctx, http.MethodGet, "/cluster/add", nil, nil, &st)
		if st.Request == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the request for the new pool is still open")
		}
		time.Sleep(200 * time.Millisecond)
	}

	// A server with no drive joins as a witness.
	w2, wl2, whs2 := wait("small-box", nil)
	defer whs2.Close()
	if err := adm.Admin(ctx, http.MethodPost, "/cluster/discover/probe", nil, map[string]any{"address": wl2.Addr().String()}, &found); err != nil {
		t.Fatal(err)
	}
	if err := adm.Admin(ctx, http.MethodPost, "/cluster/discover/adopt", nil,
		map[string]any{"machines": []map[string]string{{"id": found.ID, "code": w2.ID.Code()}}, "as": "pool"}, nil); err == nil || !strings.Contains(err.Error(), "no drive") {
		t.Fatalf("a server with no drive as a pool: %v", err)
	}
	if err := adm.Admin(ctx, http.MethodPost, "/cluster/discover/adopt", nil,
		map[string]any{"machines": []map[string]string{{"id": found.ID, "code": w2.ID.Code()}}, "as": "witness"}, nil); err != nil {
		t.Fatalf("adopt as a witness: %v", err)
	}
	wctx, wcancel = context.WithTimeout(ctx, 10*time.Second)
	tok2, err := w2.Wait(wctx)
	wcancel()
	if err != nil {
		t.Fatal(err)
	}
	if info, err := clusterdir.InspectToken(tok2); err != nil || !info.Witness {
		t.Fatalf("witness token: %+v %v", info, err)
	}
}

func mustAtoi(s string) int {
	n := 0
	for _, r := range s {
		n = n*10 + int(r-'0')
	}
	return n
}
