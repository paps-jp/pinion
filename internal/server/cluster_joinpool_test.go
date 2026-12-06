// SPDX-License-Identifier: MIT OR Apache-2.0

package server_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/paps-jp/pinion/internal/client"
	"github.com/paps-jp/pinion/internal/clusterdir"
	"github.com/paps-jp/pinion/internal/server"
)

// tlsNode is a node of a deployment created with `pinion cluster init`.
type tlsNode struct {
	url  string
	ln   net.Listener
	hs   *http.Server
	inst *server.Instance
	dir  clusterdir.Dir
	kms  string // PINION_KMS_SECRET_KEY (joined nodes receive it)
	logs *logTail
	// cancel ends the context the node was started with.
	cancel context.CancelFunc
}

// startTLSNode runs a node from its cluster directory, as `pinion server`
// does (it returns once the node serves; a node waiting to be added blocks
// until then, startWait at most).
func startTLSNode(t *testing.T, ctx context.Context, nd *tlsNode) error {
	t.Helper()
	registerNode(t, nd)
	if nd.logs == nil {
		nd.logs = &logTail{}
	}
	cfg, err := nd.dir.Load()
	if err != nil {
		return err
	}
	stls, err := nd.dir.ServerTLS()
	if err != nil {
		return err
	}
	ctls, err := nd.dir.ClientTLS()
	if err != nil {
		return err
	}
	if nd.ln == nil {
		addr := strings.TrimPrefix(nd.url, "https://")
		for i := 0; i < 50; i++ {
			if nd.ln, err = net.Listen("tcp", addr); err == nil {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if err != nil {
			return err
		}
	}
	gate := server.NewGate()
	gate.RequireClientCert = true
	nd.hs = &http.Server{Handler: gate, TLSConfig: stls}
	server.ConfigureHTTP2(nd.hs)
	go nd.hs.ServeTLS(nd.ln, "", "")
	user, pass, kms := rootUser, rootPass, nd.kms
	if s, ok, err := nd.dir.Secrets(); err != nil {
		return err
	} else if ok {
		user, pass = s.RootUser, s.RootPassword
		if kms == "" {
			kms = s.KMSSecretKey
		}
	}
	ctx, nd.cancel = context.WithCancel(ctx)
	var inst *server.Instance
	done := make(chan struct{})
	go func() {
		defer close(done)
		inst, err = server.New(ctx, server.Config{
			Drives: cfg.Pool, DriveGroups: cfg.Groups, Standby: cfg.Drives, Address: nd.ln.Addr().String(), Gate: gate, RPCTLS: ctls,
			ClusterDir: nd.dir.Path, Bootstrap: cfg.Bootstrap, Converted: cfg.Converted, KMSSecretKey: kms,
			RootUser: user, RootPassword: pass, Region: "us-east-1",
			Log: nd.logs.logger().With("node", nd.url),
		})
	}()
	select {
	case <-done:
	case <-time.After(startWait):
		report := clusterReport(t, nd, user, pass)
		nd.cancel()
		<-done
		if inst != nil {
			inst.Close()
		}
		nd.hs.Close()
		nd.hs, nd.ln = nil, nil
		return fmt.Errorf("%s did not serve within %v (a node of a new pool waits until the pool is added):%s", nd.url, startWait, report)
	}
	if err != nil {
		return err
	}
	nd.inst = inst
	gate.Ready(inst.Handler)
	inst.Start(ctx)
	return nil
}

func (nd *tlsNode) stop() {
	if nd.hs != nil {
		nd.hs.Close()
	}
	if nd.inst != nil {
		nd.inst.Close()
	}
	if nd.cancel != nil {
		nd.cancel()
	}
	nd.hs, nd.inst, nd.ln, nd.cancel = nil, nil, nil, nil
}

func drivePath(base string, node, d int) string {
	p := fmt.Sprintf("%s/n%dd%d", base, node, d)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p // C:/... -> /C:/...
	}
	return p
}

// New machines join a deployment created with `pinion cluster init` with a
// pool token: once all of them joined and run, the pool is added.
func TestClusterJoinNewPool(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	base := filepath.ToSlash(t.TempDir())
	nodes := make([]*tlsNode, 4)
	var pool0 []string
	for i := range nodes {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		_, port, _ := net.SplitHostPort(ln.Addr().String())
		nodes[i] = &tlsNode{ln: ln, dir: clusterdir.Dir{Path: filepath.Join(t.TempDir(), fmt.Sprintf("c%d", i+1))}}
		if i < 2 {
			nodes[i].url = "https://localhost:" + port
			for d := 1; d <= 2; d++ {
				pool0 = append(pool0, nodes[i].url+drivePath(base, i+1, d))
			}
		} else {
			nodes[i].url = "https://127.0.0.1:" + port // the address the cluster sees
		}
	}
	defer func() {
		for _, nd := range nodes {
			nd.stop()
		}
	}()
	// Two nodes, created with cluster init/join.
	token, err := clusterdir.Init(nodes[0].dir, nodes[0].url, pool0)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make([]error, 2)
	wg.Add(1)
	go func() { defer wg.Done(); errs[0] = startTLSNode(t, ctx, nodes[0]) }()
	for deadline := time.Now().Add(20 * time.Second); ; {
		if _, err = clusterdir.Join(ctx, nodes[1].dir, token, nodes[1].url); err == nil {
			break
		}
		os.RemoveAll(nodes[1].dir.Path)
		if time.Now().After(deadline) {
			t.Fatalf("join node 2: %v", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	wg.Add(1)
	go func() { defer wg.Done(); errs[1] = startTLSNode(t, ctx, nodes[1]) }()
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("node %d: %v", i+1, err)
		}
	}

	caPEM, _ := os.ReadFile(nodes[0].dir.CAFile())
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(caPEM)
	hc := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}}}
	s3For := func(url string) *s3.Client {
		return s3.New(s3.Options{Region: "us-east-1", BaseEndpoint: aws.String(url), UsePathStyle: true, HTTPClient: hc,
			Credentials: credentials.NewStaticCredentialsProvider(rootUser, rootPass, "")})
	}
	admFor := func(url string) *client.Client {
		c, err := client.New(url, rootUser, rootPass, "us-east-1")
		if err != nil {
			t.Fatal(err)
		}
		c.HTTP = hc
		return c
	}
	if _, err := s3For(nodes[0].url).CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("grow")}); err != nil {
		t.Fatal(err)
	}
	body := func(i int) []byte { return bytes.Repeat([]byte(fmt.Sprintf("object %d ", i)), 2000) }
	for i := 0; i < 5; i++ {
		if _, err := s3For(nodes[1].url).PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("grow"), Key: aws.String(fmt.Sprintf("old/%d", i)),
			Body: bytes.NewReader(body(i))}); err != nil {
			t.Fatal(err)
		}
	}

	// Ask for two new nodes.
	var opened struct {
		Request struct {
			Token  string   `json:"token"`
			Drives []string `json:"drives"`
		} `json:"request"`
	}
	adm := admFor(nodes[1].url)
	for deadline := time.Now().Add(20 * time.Second); ; {
		// The CA reaches the metadata shortly after node 1 starts.
		err := adm.Admin(ctx, http.MethodPost, "/cluster/add", nil, map[string]any{"nodes": 2}, &opened)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("open the pool request: %v", err)
		}
		time.Sleep(200 * time.Millisecond)
	}
	if len(opened.Request.Drives) != 2 || opened.Request.Token == "" {
		t.Fatalf("request: %+v", opened.Request)
	}
	// A wrong secret is refused.
	bad := clusterdir.Dir{Path: filepath.Join(t.TempDir(), "bad")}
	if _, err := clusterdir.JoinPool(ctx, bad, opened.Request.Token[:len(opened.Request.Token)-4]+"AAAA",
		clusterdir.JoinOptions{Port: "1", Drives: []string{drivePath(base, 9, 1), drivePath(base, 9, 2)}}); err == nil {
		t.Fatal("a tampered token was accepted")
	}

	// Each new machine joins with the token alone (its own drive paths here,
	// as they share a disk), then runs and waits.
	added := make(chan error, 2)
	for i := 2; i < 4; i++ {
		_, port, _ := net.SplitHostPort(nodes[i].ln.Addr().String())
		c, err := clusterdir.JoinPool(ctx, nodes[i].dir, opened.Request.Token,
			clusterdir.JoinOptions{Port: port, Drives: []string{drivePath(base, i+1, 1), drivePath(base, i+1, 2)}})
		if err != nil {
			t.Fatalf("join node %d: %v", i+1, err)
		}
		if c.Self != nodes[i].url || len(c.Drives) != 2 {
			t.Fatalf("node %d joined as %s with %v", i+1, c.Self, c.Drives)
		}
		if s, ok, _ := nodes[i].dir.Secrets(); !ok || s.RootUser != rootUser || s.RootPassword != rootPass {
			t.Fatalf("node %d did not receive the root credentials", i+1)
		}
		go func(i int) { added <- startTLSNode(t, ctx, nodes[i]) }(i)
		if i == 2 {
			// Node 3 waits for node 4. It takes the metadata log but gets no
			// vote: elected leader, it would never add its own pool (it runs
			// none of the leader's work until it is added).
			for until := time.Now().Add(4 * time.Second); time.Now().Before(until); {
				var cs struct {
					Metadata struct {
						Voters   []string `json:"voters"`
						Learners []string `json:"learners"`
					} `json:"metadata"`
				}
				if err := adm.Admin(ctx, http.MethodGet, "/cluster", nil, nil, &cs); err != nil {
					t.Fatal(err)
				}
				if slices.Contains(cs.Metadata.Voters, nodes[2].url) {
					t.Fatalf("node 3 votes while it waits to be added: voters %v", cs.Metadata.Voters)
				}
				time.Sleep(200 * time.Millisecond)
			}
		}
	}
	for i := 0; i < 2; i++ {
		if err := <-added; err != nil {
			t.Fatalf("new node: %v", err)
		}
	}

	// Every node runs both pools; the request is closed.
	for i, nd := range nodes {
		var ps struct {
			Pools []struct {
				State string `json:"state"`
			} `json:"pools"`
		}
		for deadline := time.Now().Add(15 * time.Second); ; {
			if err := admFor(nd.url).Admin(ctx, http.MethodGet, "/pools", nil, nil, &ps); err != nil {
				t.Fatal(err)
			}
			if len(ps.Pools) == 2 && ps.Pools[1].State == "active" {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("node %d pools: %+v", i+1, ps.Pools)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	var st struct {
		Request any `json:"request"`
	}
	for deadline := time.Now().Add(10 * time.Second); ; {
		if err := adm.Admin(ctx, http.MethodGet, "/cluster/add", nil, nil, &st); err != nil {
			t.Fatal(err)
		}
		if st.Request == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the pool request is still open: %+v", st.Request)
		}
		time.Sleep(100 * time.Millisecond)
	}
	for i := 0; i < 20; i++ {
		if _, err := s3For(nodes[i%4].url).PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("grow"), Key: aws.String(fmt.Sprintf("new/%d", i)),
			Body: bytes.NewReader(body(i))}); err != nil {
			t.Fatalf("put new/%d: %v", i, err)
		}
	}
	for i := 0; i < 20; i++ {
		if got := get(t, s3For(nodes[(i+1)%4].url), "grow", fmt.Sprintf("new/%d", i)); !bytes.Equal(got, body(i)) {
			t.Fatalf("new/%d differs", i)
		}
	}
	if got := get(t, s3For(nodes[3].url), "grow", "old/3"); !bytes.Equal(got, body(3)) {
		t.Fatal("old/3 through a new node differs")
	}
	// cluster.json lists both pools on every node.
	for i, nd := range nodes {
		c, err := nd.dir.Load()
		if err != nil {
			t.Fatal(err)
		}
		if len(c.Pool) != 8 || len(c.Groups) != 2 || len(c.Drives) != 0 {
			t.Fatalf("node %d cluster.json: pool %d drives, groups %v, waiting drives %v", i+1, len(c.Pool), c.Groups, c.Drives)
		}
	}
	// A new node restarts from its cluster.json alone.
	nodes[3].stop()
	if err := startTLSNode(t, ctx, nodes[3]); err != nil {
		t.Fatalf("restart node 4: %v", err)
	}
	if got := get(t, s3For(nodes[3].url), "grow", "new/7"); !bytes.Equal(got, body(7)) {
		t.Fatal("new/7 after the restart differs")
	}
}
