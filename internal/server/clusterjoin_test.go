// SPDX-License-Identifier: MIT OR Apache-2.0

package server_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/paps-jp/pinion/internal/clusterdir"
	"github.com/paps-jp/pinion/internal/server"
)

func TestClusterInitJoinMutualTLS(t *testing.T) {
	base := filepath.ToSlash(t.TempDir())
	const n = 3
	lns := make([]net.Listener, n)
	urls := make([]string, n)
	var pool []string
	for i := range lns {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		lns[i] = ln
		_, port, _ := net.SplitHostPort(ln.Addr().String())
		urls[i] = "https://localhost:" + port
		for d := 1; d <= 2; d++ {
			p := fmt.Sprintf("%s/n%dd%d", base, i+1, d)
			if !strings.HasPrefix(p, "/") {
				p = "/" + p
			}
			pool = append(pool, urls[i]+p)
		}
	}
	dirs := make([]clusterdir.Dir, n)
	for i := range dirs {
		dirs[i] = clusterdir.Dir{Path: filepath.Join(t.TempDir(), fmt.Sprintf("c%d", i+1))}
	}
	token, err := clusterdir.Init(dirs[0], urls[0], pool)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	insts := make([]*server.Instance, n)
	servers := make([]*http.Server, n)
	var wg sync.WaitGroup
	start := func(i int) {
		cfg, err := dirs[i].Load()
		if err != nil {
			t.Fatal(err)
		}
		stls, err := dirs[i].ServerTLS()
		if err != nil {
			t.Fatal(err)
		}
		ctls, err := dirs[i].ClientTLS()
		if err != nil {
			t.Fatal(err)
		}
		gate := server.NewGate()
		gate.RequireClientCert = true
		hs := &http.Server{Handler: gate, TLSConfig: stls}
		server.ConfigureHTTP2(hs)
		servers[i] = hs
		go hs.ServeTLS(lns[i], "", "")
		wg.Add(1)
		go func() {
			defer wg.Done()
			inst, err := server.New(ctx, server.Config{
				Drives: cfg.Pool, Address: lns[i].Addr().String(), Gate: gate, RPCTLS: ctls,
				ClusterDir: dirs[i].Path, Bootstrap: cfg.Bootstrap,
				RootUser: rootUser, RootPassword: rootPass, Region: "us-east-1",
				Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
			})
			if err != nil {
				t.Errorf("node %d: %v", i+1, err)
				return
			}
			insts[i] = inst
			gate.Ready(inst.Handler)
			inst.Start(ctx)
		}()
	}
	start(0)
	// The first node waits for the pool; the others join it meanwhile.
	for i := 1; i < n; i++ {
		jctx, jcancel := context.WithTimeout(ctx, 20*time.Second)
		var err error
		for {
			if _, err = clusterdir.Join(jctx, dirs[i], token, urls[i]); err == nil || jctx.Err() != nil {
				break
			}
			os.RemoveAll(dirs[i].Path)
			time.Sleep(100 * time.Millisecond) // the metadata leader may not be elected yet
		}
		jcancel()
		if err != nil {
			t.Fatalf("join node %d: %v", i+1, err)
		}
		start(i)
	}
	wg.Wait()
	t.Cleanup(func() {
		for i := range servers {
			servers[i].Close()
			if insts[i] != nil {
				insts[i].Close()
			}
		}
	})
	if t.Failed() {
		return
	}
	// A wrong token is refused.
	other := clusterdir.Dir{Path: filepath.Join(t.TempDir(), "x")}
	bad := strings.TrimSuffix(token, token[len(token)-4:]) + "AAAA"
	if _, err := clusterdir.Join(ctx, other, bad, urls[1]); err == nil {
		t.Fatal("a tampered token was accepted")
	}

	// S3 over TLS with the cluster CA, through every node.
	caPEM, _ := os.ReadFile(dirs[0].CAFile())
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(caPEM)
	hc := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}}}
	cl := func(url string) *s3.Client {
		return s3.New(s3.Options{Region: "us-east-1", BaseEndpoint: aws.String(url), UsePathStyle: true, HTTPClient: hc,
			Credentials: credentials.NewStaticCredentialsProvider(rootUser, rootPass, "")})
	}
	if _, err := cl(urls[2]).CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("secure")}); err != nil {
		t.Fatal(err)
	}
	if _, err := cl(urls[1]).PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("secure"), Key: aws.String("k"), Body: strings.NewReader("over mTLS")}); err != nil {
		t.Fatal(err)
	}
	if got := get(t, cl(urls[0]), "secure", "k"); string(got) != "over mTLS" {
		t.Fatalf("got %q", got)
	}
	// Joined nodes become metadata voters.
	deadline := time.Now().Add(15 * time.Second)
	for {
		voters := 0
		for _, st := range insts[0].Nodes() {
			if st.Raft == "voter" || st.Raft == "leader" {
				voters++
			}
		}
		if voters == n {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("voters: %+v", insts[0].Nodes())
		}
		time.Sleep(100 * time.Millisecond)
	}
	// Internal RPC without a client certificate is refused.
	req, _ := http.NewRequest(http.MethodPost, urls[1]+"/pinion.peer.v1.Peer/Ping", nil)
	req.Header.Set("Content-Type", "application/grpc")
	resp, err := hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("RPC without a client certificate: %d", resp.StatusCode)
	}
}
