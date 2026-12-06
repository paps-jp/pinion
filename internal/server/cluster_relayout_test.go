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
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/paps-jp/pinion/internal/client"
	"github.com/paps-jp/pinion/internal/clusterdir"
	"github.com/paps-jp/pinion/internal/server"
)

// Two machines, each with its own pool (as `pinion cluster add` makes them),
// are laid out again as one pool over both: every object then has shards on
// both machines, and one machine stopping loses nothing.
func TestRelayoutOverMachines(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	base := filepath.ToSlash(t.TempDir())
	nodes := make([]*tlsNode, 2)
	for i := range nodes {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		_, port, _ := net.SplitHostPort(ln.Addr().String())
		nodes[i] = &tlsNode{ln: ln, url: "https://127.0.0.1:" + port, dir: clusterdir.Dir{Path: filepath.Join(t.TempDir(), fmt.Sprintf("c%d", i+1))}}
	}
	nodes[0].url = strings.Replace(nodes[0].url, "127.0.0.1", "localhost", 1)
	defer func() {
		for _, nd := range nodes {
			nd.stop()
		}
	}()
	var pool0 []string
	for d := 1; d <= 4; d++ {
		pool0 = append(pool0, nodes[0].url+drivePath(base, 1, d))
	}
	if _, err := clusterdir.Init(nodes[0].dir, nodes[0].url, pool0); err != nil {
		t.Fatal(err)
	}
	if err := startTLSNode(t, ctx, nodes[0]); err != nil {
		t.Fatal(err)
	}
	caPEM, _ := os.ReadFile(nodes[0].dir.CAFile())
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(caPEM)
	hc := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}}}
	s3For := func(url string) *s3.Client {
		return s3.New(s3.Options{Region: "us-east-1", BaseEndpoint: aws.String(url), UsePathStyle: true, HTTPClient: hc,
			Credentials: credentials.NewStaticCredentialsProvider(rootUser, rootPass, ""), RetryMaxAttempts: 1})
	}
	admFor := func(url string) *client.Client {
		c, err := client.New(url, rootUser, rootPass, "us-east-1")
		if err != nil {
			t.Fatal(err)
		}
		c.HTTP = hc
		return c
	}
	adm := admFor(nodes[0].url)
	if _, err := s3For(nodes[0].url).CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("data")}); err != nil {
		t.Fatal(err)
	}
	body := func(i int) []byte { return bytes.Repeat([]byte(fmt.Sprintf("relayout %d ", i)), 1500) }
	put := func(url string, from, to int) {
		t.Helper()
		for i := from; i < to; i++ {
			if _, err := s3For(url).PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("data"), Key: aws.String(fmt.Sprintf("k/%03d", i)),
				Body: bytes.NewReader(body(i))}); err != nil {
				t.Fatalf("put k/%03d: %v", i, err)
			}
		}
	}
	put(nodes[0].url, 0, 20)

	// The second machine joins as a pool of its own.
	var opened struct {
		Request struct {
			Token string `json:"token"`
		} `json:"request"`
	}
	for deadline := time.Now().Add(30 * time.Second); ; {
		err := adm.Admin(ctx, http.MethodPost, "/cluster/add", nil, map[string]any{"nodes": 1}, &opened)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("open the pool request: %v", err)
		}
		time.Sleep(200 * time.Millisecond)
	}
	_, port, _ := net.SplitHostPort(nodes[1].ln.Addr().String())
	var own []string
	for d := 1; d <= 4; d++ {
		own = append(own, drivePath(base, 2, d))
	}
	if _, err := clusterdir.JoinPool(ctx, nodes[1].dir, opened.Request.Token, clusterdir.JoinOptions{Port: port, Drives: own}); err != nil {
		t.Fatal(err)
	}
	if err := startTLSNode(t, ctx, nodes[1]); err != nil {
		t.Fatal(err)
	}
	put(nodes[1].url, 20, 40)

	// The plan: 8 drives, both machines, EC:4.
	var st struct {
		Plan struct {
			Drives    int      `json:"drives"`
			SetSize   int      `json:"setSize"`
			Parity    int      `json:"parity"`
			Pools     []int    `json:"pools"`
			Problems  []string `json:"problems"`
			Survives  string   `json:"survives"`
			AtRisk    int64    `json:"atRisk"`
			Endpoints []string `json:"endpoints"`
		} `json:"plan"`
		Relayout *struct {
			Phase string `json:"phase"`
			Pool  int    `json:"pool"`
			Error string `json:"error"`
		} `json:"relayout"`
	}
	for deadline := time.Now().Add(20 * time.Second); ; {
		st.Plan.Problems = nil
		if err := adm.Admin(ctx, http.MethodGet, "/cluster/relayout", nil, nil, &st); err != nil {
			t.Fatal(err)
		}
		if len(st.Plan.Problems) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("plan problems: %v", st.Plan.Problems)
		}
		time.Sleep(200 * time.Millisecond)
	}
	if st.Plan.Drives != 8 || st.Plan.SetSize != 8 || st.Plan.Parity != 4 || len(st.Plan.Pools) != 2 || st.Plan.Survives != "data" || st.Plan.AtRisk == 0 {
		t.Fatalf("plan: %+v", st.Plan)
	}
	if !strings.Contains(st.Plan.Endpoints[0], "/.pinion-pool2") || !strings.HasPrefix(st.Plan.Endpoints[1], nodes[1].url) {
		t.Fatalf("new drives: %v", st.Plan.Endpoints)
	}

	// Run it while writes go on.
	if err := adm.Admin(ctx, http.MethodPost, "/cluster/relayout", nil, map[string]any{"cleanTrash": true}, nil); err != nil {
		t.Fatalf("start: %v", err)
	}
	put(nodes[0].url, 40, 50)
	for deadline := time.Now().Add(120 * time.Second); ; {
		if err := adm.Admin(ctx, http.MethodGet, "/cluster/relayout", nil, nil, &st); err != nil {
			t.Fatal(err)
		}
		if st.Relayout != nil && st.Relayout.Phase == "done" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("re-layout: %+v", st.Relayout)
		}
		time.Sleep(300 * time.Millisecond)
	}
	if st.Plan.AtRisk != 0 {
		t.Fatalf("data at risk after the re-layout: %d", st.Plan.AtRisk)
	}
	// Laid out already: a second re-layout would only rewrite the same pool.
	if len(st.Plan.Problems) != 1 || !strings.Contains(st.Plan.Problems[0], "nothing to re-lay out") {
		t.Fatalf("plan after the re-layout: %v", st.Plan.Problems)
	}
	if err := adm.Admin(ctx, http.MethodPost, "/cluster/relayout", nil, map[string]any{}, nil); err == nil {
		t.Fatal("a second re-layout started")
	}
	check := func(url string) {
		t.Helper()
		for i := 0; i < 50; i++ {
			if got := get(t, s3For(url), "data", fmt.Sprintf("k/%03d", i)); !bytes.Equal(got, body(i)) {
				t.Fatalf("%s: k/%03d differs", url, i)
			}
		}
	}
	check(nodes[1].url)
	var pools struct {
		Pools []struct {
			Index int    `json:"index"`
			State string `json:"state"`
			// The drained pools' disks hold the new pool: keep them.
			KeepDrives bool `json:"keepDrives"`
		} `json:"pools"`
	}
	if err := adm.Admin(ctx, http.MethodGet, "/pools", nil, nil, &pools); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(pools.Pools) != "[{0 decommissioned true} {1 decommissioned true} {2 active false}]" {
		t.Fatalf("pools: %+v", pools.Pools)
	}

	// The machines restart one at a time: a restarted node leaves the
	// decommissioned pools out while the other still has them, and the
	// metadata log stayed where it was.
	list := func(url string) int {
		t.Helper()
		n := 0
		p := s3.NewListObjectsV2Paginator(s3For(url), &s3.ListObjectsV2Input{Bucket: aws.String("data")})
		for p.HasMorePages() {
			page, err := p.NextPage(ctx)
			if err != nil {
				t.Fatalf("list through %s: %v", url, err)
			}
			n += len(page.Contents)
		}
		return n
	}
	for _, i := range []int{1, 0} {
		nodes[i].stop()
		if err := startTLSNode(t, ctx, nodes[i]); err != nil {
			t.Fatalf("restart node %d: %v", i+1, err)
		}
		for _, nd := range nodes {
			if n := list(nd.url); n != 50 {
				t.Fatalf("after node %d restarted, %s lists %d keys", i+1, nd.url, n)
			}
		}
		check(nodes[1-i].url)
	}
	check(nodes[0].url)

	// A witness joins (a third machine with no drive).
	var wreq struct {
		Request struct {
			Token string `json:"token"`
		} `json:"request"`
	}
	adm = admFor(nodes[0].url)
	if err := adm.Admin(ctx, http.MethodPost, "/cluster/add", nil, map[string]any{"witness": true}, &wreq); err != nil {
		t.Fatalf("witness request: %v", err)
	}
	wln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, wport, _ := net.SplitHostPort(wln.Addr().String())
	wdir := clusterdir.Dir{Path: filepath.Join(t.TempDir(), "witness")}
	wcfg, err := clusterdir.JoinPool(ctx, wdir, wreq.Request.Token, clusterdir.JoinOptions{Port: wport})
	if err != nil || !wcfg.Witness || len(wcfg.Drives) != 0 {
		t.Fatalf("witness join: %+v %v", wcfg, err)
	}
	wit, whs := startWitness(t, ctx, wdir, wln)
	defer func() { whs.Close(); wit.Close() }()
	// It becomes a voter and the lock service takes it in.
	for deadline := time.Now().Add(30 * time.Second); ; {
		var cs struct {
			Locks [][]string `json:"lockNodes"`
			Nodes []struct {
				URL  string `json:"url"`
				Raft string `json:"raft"`
			} `json:"nodes"`
		}
		_ = adm.Admin(ctx, http.MethodGet, "/cluster", nil, nil, &cs)
		voter := slices.Contains(wit.Status().Config.Voters, wcfg.Self)
		if voter && len(cs.Locks) == 1 && slices.Contains(cs.Locks[0], wcfg.Self) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("witness: voter %v, lock groups %v", voter, cs.Locks)
		}
		time.Sleep(300 * time.Millisecond)
	}

	// One machine stops: its data is still there, the metadata takes
	// changes, object writes wait for it.
	nodes[1].stop()
	check(nodes[0].url)
	for deadline := time.Now().Add(30 * time.Second); ; {
		err := adm.Admin(ctx, http.MethodPost, "/users", nil, map[string]any{"accessKey": "during-outage", "secretKey": "during-outage-secret"}, nil)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("a user change while a machine is down: %v", err)
		}
		time.Sleep(500 * time.Millisecond)
	}
	wctx, wcancel := context.WithTimeout(ctx, 20*time.Second)
	_, err = s3For(nodes[0].url).PutObject(wctx, &s3.PutObjectInput{Bucket: aws.String("data"), Key: aws.String("while-down"), Body: bytes.NewReader(body(1))})
	wcancel()
	if err == nil {
		t.Fatal("a write succeeded with half of the drives")
	}
	if err := startTLSNode(t, ctx, nodes[1]); err != nil {
		t.Fatalf("restart node 2: %v", err)
	}
	for deadline := time.Now().Add(30 * time.Second); ; {
		_, err := s3For(nodes[0].url).PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("data"), Key: aws.String("after"), Body: bytes.NewReader(body(2))})
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("write after node 2 is back: %v", err)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// startWitness runs a witness from its cluster directory, as `pinion
// server` does.
func startWitness(t *testing.T, ctx context.Context, dir clusterdir.Dir, ln net.Listener) (*server.Witness, *http.Server) {
	t.Helper()
	cfg, err := dir.Load()
	if err != nil {
		t.Fatal(err)
	}
	stls, err := dir.ServerTLS()
	if err != nil {
		t.Fatal(err)
	}
	ctls, err := dir.ClientTLS()
	if err != nil {
		t.Fatal(err)
	}
	s, _, _ := dir.Secrets()
	gate := server.NewGate()
	gate.RequireClientCert = true
	hs := &http.Server{Handler: gate, TLSConfig: stls}
	server.ConfigureHTTP2(hs)
	go hs.ServeTLS(ln, "", "")
	w, err := server.NewWitness(ctx, server.Config{Drives: cfg.Pool, DriveGroups: cfg.Groups, Witness: cfg.Self, Address: ln.Addr().String(),
		Gate: gate, RPCTLS: ctls, ClusterDir: dir.Path, RootUser: s.RootUser, RootPassword: s.RootPassword, Log: testLog().With("node", cfg.Self)})
	if err != nil {
		t.Fatal(err)
	}
	return w, hs
}

// After a re-layout, one machine restarted (it runs without the drained
// pools) and the other did not yet (it still lists them). A new machine
// joins as a pool meanwhile: it has no pools.json of its own to tell the
// drained pools from, so the peers name them.
func TestJoinAfterRelayoutBeforeRestart(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	base := filepath.ToSlash(t.TempDir())
	nodes := make([]*tlsNode, 3)
	for i := range nodes {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		_, port, _ := net.SplitHostPort(ln.Addr().String())
		nodes[i] = &tlsNode{ln: ln, url: "https://127.0.0.1:" + port, dir: clusterdir.Dir{Path: filepath.Join(t.TempDir(), fmt.Sprintf("c%d", i+1))}}
	}
	nodes[0].url = strings.Replace(nodes[0].url, "127.0.0.1", "localhost", 1)
	defer func() {
		for _, nd := range nodes {
			nd.stop()
		}
	}()
	var pool0 []string
	for d := 1; d <= 4; d++ {
		pool0 = append(pool0, nodes[0].url+drivePath(base, 1, d))
	}
	if _, err := clusterdir.Init(nodes[0].dir, nodes[0].url, pool0); err != nil {
		t.Fatal(err)
	}
	if err := startTLSNode(t, ctx, nodes[0]); err != nil {
		t.Fatal(err)
	}
	caPEM, _ := os.ReadFile(nodes[0].dir.CAFile())
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(caPEM)
	hc := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}}}
	adm, err := client.New(nodes[0].url, rootUser, rootPass, "us-east-1")
	if err != nil {
		t.Fatal(err)
	}
	adm.HTTP = hc
	s3c0 := s3.New(s3.Options{Region: "us-east-1", BaseEndpoint: aws.String(nodes[0].url), UsePathStyle: true, HTTPClient: hc,
		Credentials: credentials.NewStaticCredentialsProvider(rootUser, rootPass, ""), RetryMaxAttempts: 1})
	if _, err := s3c0.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("data")}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		if _, err := s3c0.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("data"), Key: aws.String(fmt.Sprintf("k/%d", i)),
			Body: bytes.NewReader([]byte(fmt.Sprintf("body %d", i)))}); err != nil {
			t.Fatal(err)
		}
	}
	join := func(i int) {
		t.Helper()
		var opened struct {
			Request struct {
				Token string `json:"token"`
			} `json:"request"`
		}
		for deadline := time.Now().Add(30 * time.Second); ; {
			err := adm.Admin(ctx, http.MethodPost, "/cluster/add", nil, map[string]any{"nodes": 1}, &opened)
			if err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("open the pool request: %v", err)
			}
			time.Sleep(200 * time.Millisecond)
		}
		_, port, _ := net.SplitHostPort(nodes[i].ln.Addr().String())
		var own []string
		for d := 1; d <= 4; d++ {
			own = append(own, drivePath(base, i+1, d))
		}
		if _, err := clusterdir.JoinPool(ctx, nodes[i].dir, opened.Request.Token, clusterdir.JoinOptions{Port: port, Drives: own}); err != nil {
			t.Fatal(err)
		}
		if err := startTLSNode(t, ctx, nodes[i]); err != nil {
			t.Fatalf("node %d: %v", i+1, err)
		}
		for deadline := time.Now().Add(30 * time.Second); ; {
			var st struct {
				Request any `json:"request"`
			}
			if err := adm.Admin(ctx, http.MethodGet, "/cluster/add", nil, nil, &st); err == nil && st.Request == nil {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("node %d did not finish joining", i+1)
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	join(1)

	// relayout lays the pools out again over every machine and returns how
	// long it took; no key may fail on the way.
	relayout := func() time.Duration {
		t.Helper()
		start := time.Now()
		if err := adm.Admin(ctx, http.MethodPost, "/cluster/relayout", nil, map[string]any{}, nil); err != nil {
			t.Fatalf("start the re-layout: %v", err)
		}
		for deadline := time.Now().Add(90 * time.Second); ; {
			var st struct {
				Relayout *struct {
					Phase string `json:"phase"`
					Error string `json:"error"`
				} `json:"relayout"`
			}
			if err := adm.Admin(ctx, http.MethodGet, "/cluster/relayout", nil, nil, &st); err != nil {
				t.Fatal(err)
			}
			if st.Relayout != nil && st.Relayout.Phase == "done" {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("re-layout: %+v", st.Relayout)
			}
			time.Sleep(200 * time.Millisecond)
		}
		var ps struct {
			Pools []struct {
				Index        int `json:"index"`
				Decommission *struct {
					LastError string `json:"lastError"`
				} `json:"decommission"`
			} `json:"pools"`
		}
		if err := adm.Admin(ctx, http.MethodGet, "/pools", nil, nil, &ps); err != nil {
			t.Fatal(err)
		}
		for _, p := range ps.Pools {
			if p.Decommission != nil && p.Decommission.LastError != "" {
				t.Errorf("pool %d: %s", p.Index, p.Decommission.LastError)
			}
		}
		return time.Since(start)
	}
	relayout()

	// The second machine restarts; the first keeps running with the old
	// list (its sets are numbered with the drained pools still in). A key
	// written through the second shows through the first.
	nodes[1].stop()
	if err := startTLSNode(t, ctx, nodes[1]); err != nil {
		t.Fatalf("restart node 2: %v", err)
	}
	s3c1 := s3.New(s3.Options{Region: "us-east-1", BaseEndpoint: aws.String(nodes[1].url), UsePathStyle: true, HTTPClient: hc,
		Credentials: credentials.NewStaticCredentialsProvider(rootUser, rootPass, ""), RetryMaxAttempts: 1})
	if _, err := s3c1.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("data"), Key: aws.String("late"), Body: strings.NewReader("x")}); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); ; {
		out, err := s3c0.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String("data")})
		if err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(out.Contents, func(o types.Object) bool { return aws.ToString(o.Key) == "late" }) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("a key written through the restarted node is not listed through the other: %d keys", len(out.Contents))
		}
		time.Sleep(200 * time.Millisecond)
	}

	// A third machine joins, and the pools are laid out over the three:
	// the lock service moves to the three machines on the way.
	join(2)
	if d := relayout(); d > 20*time.Second {
		t.Errorf("the re-layout over three machines took %v", d)
	}
	for i := 0; i < 10; i++ {
		o, err := s3c0.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("data"), Key: aws.String(fmt.Sprintf("k/%d", i))})
		if err != nil {
			t.Fatalf("k/%d: %v", i, err)
		}
		o.Body.Close()
	}
}
