// SPDX-License-Identifier: MIT OR Apache-2.0

package server_test

import (
	"bytes"
	"context"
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
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/paps-jp/pinion/internal/client"
	"github.com/paps-jp/pinion/internal/server"
)

// testLog discards the server logs unless PINION_TEST_LOG=1.
func testLog() *slog.Logger {
	if os.Getenv("PINION_TEST_LOG") == "1" {
		return slog.New(slog.NewTextHandler(os.Stderr, nil))
	}
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// runNodes starts one node per address with the same endpoint list and
// drive groups (the arguments of each pool), in parallel; tune changes the
// configuration of every node.
func runNodes(t *testing.T, ctx context.Context, addrs, eps []string, groups []int, tune ...func(*server.Config)) []*testNode {
	t.Helper()
	nodes := make([]*testNode, len(addrs))
	errs := make([]error, len(addrs))
	var wg sync.WaitGroup
	for i, addr := range addrs {
		var ln net.Listener
		var err error
		if v, ok := reserved.LoadAndDelete(addr); ok {
			ln = v.(net.Listener)
		}
		for try := 0; ln == nil && try < 50; try++ {
			if ln, err = net.Listen("tcp", addr); err == nil {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if err != nil {
			t.Fatalf("listen on %s: %v", addr, err)
		}
		gate := server.NewGate()
		nd := &testNode{url: "http://" + addr, ln: ln, hs: &http.Server{Handler: gate}, eps: eps}
		server.ConfigureHTTP2(nd.hs)
		go nd.hs.Serve(ln)
		nodes[i] = nd
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			cfg := server.Config{Drives: eps, DriveGroups: groups, Address: addr, Gate: gate,
				RootUser: rootUser, RootPassword: rootPass, Region: "us-east-1",
				Log: testLog()}
			for _, f := range tune {
				f(&cfg)
			}
			inst, err := server.New(ctx, cfg)
			if err != nil {
				errs[i] = err
				return
			}
			nodes[i].inst = inst
			gate.Ready(inst.Handler)
			inst.Start(ctx)
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			stopNodes(nodes)
			t.Fatalf("node %s: %v", addrs[i], err)
		}
	}
	return nodes
}

func stopNodes(nodes []*testNode) {
	for _, nd := range nodes {
		if nd.hs != nil {
			nd.hs.Close()
		}
		if nd.inst != nil {
			nd.inst.Close()
		}
		nd.hs, nd.inst = nil, nil
	}
}

// reserved holds the listeners of freeAddrs (address -> net.Listener) until
// runNodes serves on them. Closing them in between let the nodes already
// running take such a port as the source of a connection.
var reserved sync.Map

// freeAddrs reserves n loopback addresses.
func freeAddrs(t *testing.T, n int) []string {
	var out []string
	for i := 0; i < n; i++ {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := ln.Addr().String()
		reserved.Store(addr, ln)
		t.Cleanup(func() {
			if v, ok := reserved.LoadAndDelete(addr); ok {
				v.(net.Listener).Close()
			}
		})
		out = append(out, addr)
	}
	return out
}

func nodeDrives(base, addr string, node, n int) []string {
	var out []string
	for d := 1; d <= n; d++ {
		p := fmt.Sprintf("%s/n%dd%d", base, node, d)
		if !strings.HasPrefix(p, "/") {
			p = "/" + p // C:/... -> /C:/...
		}
		out = append(out, "http://"+addr+p)
	}
	return out
}

// A pool of new nodes is added while the deployment runs: the new nodes wait
// with the endpoint list followed by their drives, and POST /pools adds
// them without a restart.
func TestDistributedPoolAddOnline(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	base := filepath.ToSlash(t.TempDir())
	addrs := freeAddrs(t, 4)
	pool0 := append(nodeDrives(base, addrs[0], 1, 2), nodeDrives(base, addrs[1], 2, 2)...)
	pool1 := append(nodeDrives(base, addrs[2], 3, 2), nodeDrives(base, addrs[3], 4, 2)...)
	eps := append(append([]string(nil), pool0...), pool1...)

	nodes := runNodes(t, ctx, addrs[:2], pool0, []int{4})
	defer func() { stopNodes(nodes) }()
	c0 := s3c(nodes[0].url, rootUser, rootPass)
	if _, err := c0.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("live")}); err != nil {
		t.Fatal(err)
	}
	body := func(i int) []byte { return bytes.Repeat([]byte(fmt.Sprintf("object %d ", i)), 3000) }
	for i := 0; i < 10; i++ {
		if _, err := c0.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("live"), Key: aws.String(fmt.Sprintf("old/%d", i)),
			Body: bytes.NewReader(body(i))}); err != nil {
			t.Fatal(err)
		}
	}
	adm, err := client.New(nodes[0].url, rootUser, rootPass, "us-east-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := adm.Admin(ctx, http.MethodPost, "/users", nil, map[string]any{"accessKey": "dave", "secretKey": "dave-secret-123",
		"policies": []string{"readwrite"}}, nil); err != nil {
		t.Fatal(err)
	}

	// The new nodes start and wait to be added.
	added := make(chan []*testNode, 1)
	go func() { added <- runNodes(t, ctx, addrs[2:], eps, []int{4, 4}) }()

	// Writes keep going while the pool is added.
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	writes := 0
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				writes = i
				return
			default:
			}
			if _, err := s3c(nodes[i%2].url, rootUser, rootPass).PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("live"),
				Key: aws.String(fmt.Sprintf("during/%d", i)), Body: bytes.NewReader(body(i))}); err != nil {
				t.Errorf("put during the addition: %v", err)
				writes = i
				return
			}
		}
	}()
	deadline := time.Now().Add(30 * time.Second)
	for {
		err := adm.Admin(ctx, http.MethodPost, "/pools", nil, map[string]any{"endpoints": pool1}, nil)
		if err == nil {
			break
		}
		if time.Now().After(deadline) || !strings.Contains(err.Error(), "PoolState") {
			t.Fatalf("add the pool: %v", err)
		}
		time.Sleep(200 * time.Millisecond)
	}
	close(stop)
	wg.Wait()
	nodes = append(nodes, <-added...)

	c := make([]*s3.Client, len(nodes))
	for i, nd := range nodes {
		c[i] = s3c(nd.url, rootUser, rootPass)
		a, _ := client.New(nd.url, rootUser, rootPass, "us-east-1")
		var ps struct {
			Pools []struct {
				Index int    `json:"index"`
				State string `json:"state"`
			} `json:"pools"`
		}
		if err := a.Admin(ctx, http.MethodGet, "/pools", nil, nil, &ps); err != nil {
			t.Fatal(err)
		}
		if len(ps.Pools) != 2 || ps.Pools[1].State != "active" {
			t.Fatalf("node %d pools: %+v", i+1, ps.Pools)
		}
	}
	for i := 0; i < writes; i++ {
		if got := get(t, c[(i+2)%4], "live", fmt.Sprintf("during/%d", i)); !bytes.Equal(got, body(i)) {
			t.Fatalf("during/%d differs", i)
		}
	}
	for i := 0; i < 40; i++ {
		if _, err := c[i%4].PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("live"), Key: aws.String(fmt.Sprintf("new/%d", i)),
			Body: bytes.NewReader(body(i))}); err != nil {
			t.Fatalf("put new/%d: %v", i, err)
		}
	}
	total := 10 + writes + 40
	for i := range c {
		seen := map[string]bool{}
		var token *string
		for {
			l, err := c[i].ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String("live"), ContinuationToken: token})
			if err != nil {
				t.Fatal(err)
			}
			for _, o := range l.Contents {
				seen[*o.Key] = true
			}
			if l.NextContinuationToken == nil {
				break
			}
			token = l.NextContinuationToken
		}
		if len(seen) != total {
			var missing []string
			for j := 0; j < writes; j++ {
				if k := fmt.Sprintf("during/%d", j); !seen[k] {
					missing = append(missing, k)
				}
			}
			for j := 0; j < 40; j++ {
				if k := fmt.Sprintf("new/%d", j); !seen[k] {
					missing = append(missing, k)
				}
			}
			t.Fatalf("node %d lists %d objects, want %d; missing %v", i+1, len(seen), total, missing)
		}
	}
	var ps struct {
		Pools []struct {
			Objects int64 `json:"objects"`
		} `json:"pools"`
	}
	if err := adm.Admin(ctx, http.MethodGet, "/pools", nil, nil, &ps); err != nil {
		t.Fatal(err)
	}
	if ps.Pools[1].Objects == 0 {
		t.Fatalf("no object went to the new pool: %+v", ps.Pools)
	}
	dave := s3c(nodes[3].url, "dave", "dave-secret-123")
	for deadline := time.Now().Add(15 * time.Second); ; {
		_, err := dave.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String("live"), Key: aws.String("old/1")})
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("dave on node 4: %v", err)
		}
		time.Sleep(100 * time.Millisecond)
	}

	// A node restarted with the old endpoint list opens the new pool from
	// pools.json.
	stopNodes(nodes[:1])
	restarted := runNodes(t, ctx, addrs[:1], pool0, []int{4})
	nodes[0] = restarted[0]
	l, err := s3c(nodes[0].url, rootUser, rootPass).ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String("live"), Prefix: aws.String("new/")})
	if err != nil || len(l.Contents) != 40 {
		t.Fatalf("node 1 after a restart with the old list: %d objects, %v", len(l.Contents), err)
	}
	for i := 0; i < 40; i += 5 {
		if got := get(t, s3c(nodes[0].url, rootUser, rootPass), "live", fmt.Sprintf("new/%d", i)); !bytes.Equal(got, body(i)) {
			t.Fatalf("new/%d through the restarted node differs", i)
		}
	}
}

// A distributed deployment grows by a pool of new nodes: every node is
// restarted with the endpoint list of both pools.
func TestDistributedPoolExpansion(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	base := filepath.ToSlash(t.TempDir())
	addrs := freeAddrs(t, 4)
	var pool0, pool1 []string
	pool0 = append(nodeDrives(base, addrs[0], 1, 2), nodeDrives(base, addrs[1], 2, 2)...)
	pool1 = append(nodeDrives(base, addrs[2], 3, 2), nodeDrives(base, addrs[3], 4, 2)...)

	// Two nodes, one pool.
	nodes := runNodes(t, ctx, addrs[:2], pool0, []int{4})
	c0 := s3c(nodes[0].url, rootUser, rootPass)
	if _, err := c0.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("grow")}); err != nil {
		t.Fatal(err)
	}
	body := func(i int) []byte { return bytes.Repeat([]byte(fmt.Sprintf("object %d ", i)), 3000) }
	for i := 0; i < 10; i++ {
		if _, err := c0.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("grow"), Key: aws.String(fmt.Sprintf("old/%d", i)),
			Body: bytes.NewReader(body(i))}); err != nil {
			t.Fatal(err)
		}
	}
	adm, err := client.New(nodes[0].url, rootUser, rootPass, "us-east-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := adm.Admin(ctx, http.MethodPost, "/users", nil, map[string]any{"accessKey": "carol", "secretKey": "carol-secret-123",
		"policies": []string{"readwrite"}}, nil); err != nil {
		t.Fatal(err)
	}
	stopNodes(nodes)

	// Four nodes, two pools: the new nodes' drives become pool 1.
	eps := append(append([]string(nil), pool0...), pool1...)
	nodes = runNodes(t, ctx, addrs, eps, []int{4, 4})
	defer func() { stopNodes(nodes) }()
	c := make([]*s3.Client, len(nodes))
	for i, nd := range nodes {
		c[i] = s3c(nd.url, rootUser, rootPass)
		if e := nd.inst.Erasure; e == nil || len(e.Pools) != 2 {
			t.Fatalf("node %d pools: %+v", i+1, e)
		}
	}
	// The bucket and the old objects are seen through the new nodes.
	for i := 0; i < 10; i++ {
		if got := get(t, c[3], "grow", fmt.Sprintf("old/%d", i)); !bytes.Equal(got, body(i)) {
			t.Fatalf("old/%d read through node 4 differs", i)
		}
	}
	// A node just started may answer 503 until it has reached the drives
	// of the others (slow on a loaded machine): wait until each writes.
	for i := range c {
		for deadline := time.Now().Add(20 * time.Second); ; {
			_, err := c[i].PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("grow"), Key: aws.String(fmt.Sprintf("probe/%d", i)),
				Body: strings.NewReader("x")})
			if err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("node %d does not take writes: %v", i+1, err)
			}
			time.Sleep(200 * time.Millisecond)
		}
		if _, err := c[i].DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String("grow"), Key: aws.String(fmt.Sprintf("probe/%d", i))}); err != nil {
			t.Fatal(err)
		}
	}
	// New objects go to both pools and are read on every node.
	for i := 0; i < 40; i++ {
		if _, err := c[i%4].PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("grow"), Key: aws.String(fmt.Sprintf("new/%d", i)),
			Body: bytes.NewReader(body(i))}); err != nil {
			t.Fatalf("put new/%d on node %d: %v", i, i%4+1, err)
		}
	}
	for i := 0; i < 40; i++ {
		if got := get(t, c[(i+1)%4], "grow", fmt.Sprintf("new/%d", i)); !bytes.Equal(got, body(i)) {
			t.Fatalf("new/%d read through node %d differs", i, (i+1)%4+1)
		}
	}
	for i := range c {
		l, err := c[i].ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String("grow")})
		if err != nil || len(l.Contents) != 50 {
			t.Fatalf("node %d lists %d objects: %v", i+1, len(l.Contents), err)
		}
	}
	var ps struct {
		Pools []struct {
			Index   int   `json:"index"`
			Objects int64 `json:"objects"`
		} `json:"pools"`
	}
	if err := adm.Admin(ctx, http.MethodGet, "/pools", nil, nil, &ps); err != nil {
		t.Fatal(err)
	}
	if len(ps.Pools) != 2 || ps.Pools[1].Objects == 0 {
		t.Fatalf("pools: %+v", ps.Pools)
	}

	// The new nodes joined the metadata group: IAM reaches them.
	carol := s3c(nodes[3].url, "carol", "carol-secret-123")
	deadline := time.Now().Add(15 * time.Second)
	for {
		_, err := carol.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String("grow"), Key: aws.String("old/1")})
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("carol on node 4: %v", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	for {
		members := 0
		for _, st := range nodes[0].inst.Nodes() {
			if st.Raft != "" {
				members++
			}
		}
		if members == 4 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("metadata members: %+v", nodes[0].inst.Nodes())
		}
		time.Sleep(100 * time.Millisecond)
	}

	// Writers of one key on every node are serialized across pools.
	if _, err := c[0].PutBucketVersioning(ctx, &s3.PutBucketVersioningInput{Bucket: aws.String("grow"),
		VersioningConfiguration: &types.VersioningConfiguration{Status: types.BucketVersioningStatusEnabled}}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range c {
		for j := 0; j < 5; j++ {
			wg.Add(1)
			go func(i, j int) {
				defer wg.Done()
				if _, err := c[i].PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("grow"), Key: aws.String("hot"),
					Body: strings.NewReader(fmt.Sprintf("node %d write %d", i, j))}); err != nil {
					t.Errorf("concurrent put: %v", err)
				}
			}(i, j)
		}
	}
	wg.Wait()
	vs, err := c[2].ListObjectVersions(ctx, &s3.ListObjectVersionsInput{Bucket: aws.String("grow"), Prefix: aws.String("hot")})
	if err != nil || len(vs.Versions) != 20 {
		t.Fatalf("versions after concurrent writes: %d %v", len(vs.Versions), err)
	}

	// A restart keeps both pools.
	stopNodes(nodes)
	nodes = runNodes(t, ctx, addrs, eps, []int{4, 4})
	for i := 0; i < 40; i += 7 {
		if got := get(t, s3c(nodes[i%4].url, rootUser, rootPass), "grow", fmt.Sprintf("new/%d", i)); !bytes.Equal(got, body(i)) {
			t.Fatalf("new/%d after the restart differs", i)
		}
	}
}

// The first pool of a distributed deployment is decommissioned: its data
// moves to the other pool, the lock service and the metadata group move to
// the other nodes, and the remaining nodes run without the old ones.
func TestDistributedDecommission(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	base := filepath.ToSlash(t.TempDir())
	addrs := freeAddrs(t, 4)
	pool0 := append(nodeDrives(base, addrs[0], 1, 2), nodeDrives(base, addrs[1], 2, 2)...)
	pool1 := append(nodeDrives(base, addrs[2], 3, 2), nodeDrives(base, addrs[3], 4, 2)...)
	nodes := runNodes(t, ctx, addrs[:2], pool0, []int{4})
	defer func() { stopNodes(nodes) }()
	c0 := s3c(nodes[0].url, rootUser, rootPass)
	if _, err := c0.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("move")}); err != nil {
		t.Fatal(err)
	}
	body := func(i int) []byte { return bytes.Repeat([]byte(fmt.Sprintf("object %d ", i)), 3000) }
	for i := 0; i < 30; i++ {
		if _, err := c0.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("move"), Key: aws.String(fmt.Sprintf("k/%d", i)),
			Body: bytes.NewReader(body(i))}); err != nil {
			t.Fatal(err)
		}
	}
	stopNodes(nodes)
	eps := append(append([]string(nil), pool0...), pool1...)
	nodes = runNodes(t, ctx, addrs, eps, []int{4, 4})

	// Decommission pool 0 through a node of pool 1 (forwarded to the
	// metadata leader).
	adm, _ := client.New(nodes[2].url, rootUser, rootPass, "us-east-1")
	var ps struct {
		Pools []struct {
			Index   int    `json:"index"`
			State   string `json:"state"`
			Objects int64  `json:"objects"`
		} `json:"pools"`
	}
	// Started and canceled at once, the pool takes data again (the keys it
	// shares with another pool settled first); then it starts for good.
	if err := adm.Admin(ctx, http.MethodPost, "/pools/0/decommission", nil, nil, nil); err != nil {
		t.Fatalf("decommission: %v", err)
	}
	if err := adm.Admin(ctx, http.MethodPost, "/pools/0/cancel", nil, nil, nil); err == nil {
		canceled := time.Now()
		for deadline := time.Now().Add(20 * time.Second); ; { // the other nodes learn it shortly
			if err := adm.Admin(ctx, http.MethodGet, "/pools", nil, nil, &ps); err != nil {
				t.Fatal(err)
			}
			if ps.Pools[0].State == "active" {
				t.Logf("the cancel reached node 3 in %v", time.Since(canceled).Round(time.Millisecond))
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("pool 0 after the cancel: %+v", ps.Pools)
			}
			time.Sleep(200 * time.Millisecond)
		}
		if err := adm.Admin(ctx, http.MethodPost, "/pools/0/decommission", nil, nil, nil); err != nil {
			t.Fatalf("decommission again: %v", err)
		}
	} else if !strings.Contains(err.Error(), "not being decommissioned") {
		t.Fatalf("cancel: %v", err) // (the drain may have finished already)
	}
	// Writes go on meanwhile.
	for i := 30; i < 40; i++ {
		if _, err := s3c(nodes[i%4].url, rootUser, rootPass).PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("move"),
			Key: aws.String(fmt.Sprintf("k/%d", i)), Body: bytes.NewReader(body(i))}); err != nil {
			t.Fatalf("put during the decommission: %v", err)
		}
	}
	drainFrom := time.Now()
	for deadline := time.Now().Add(90 * time.Second); ; {
		if err := adm.Admin(ctx, http.MethodGet, "/pools", nil, nil, &ps); err != nil {
			t.Fatal(err)
		}
		if len(ps.Pools) == 2 && ps.Pools[0].State == "decommissioned" {
			t.Logf("pool 0 decommissioned in %v", time.Since(drainFrom).Round(time.Millisecond))
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("pools: %+v", ps.Pools)
		}
		time.Sleep(200 * time.Millisecond)
	}
	// The nodes of pool 0 leave the metadata group.
	for deadline := time.Now().Add(30 * time.Second); ; {
		members := 0
		for _, st := range nodes[2].inst.Nodes() {
			if st.Raft != "" {
				members++
			}
		}
		if members == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("members: %+v", nodes[2].inst.Nodes())
		}
		time.Sleep(200 * time.Millisecond)
	}

	// The old nodes stop: the others keep reading, writing and changing IAM.
	stopNodes(nodes[:2])
	c3 := s3c(nodes[3].url, rootUser, rootPass)
	for i := 0; i < 40; i++ {
		if got := get(t, s3c(nodes[2+i%2].url, rootUser, rootPass), "move", fmt.Sprintf("k/%d", i)); !bytes.Equal(got, body(i)) {
			t.Fatalf("k/%d after the decommission differs", i)
		}
	}
	if _, err := c3.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("move"), Key: aws.String("after"), Body: strings.NewReader("x")}); err != nil {
		t.Fatalf("write without the old nodes: %v", err)
	}
	if err := adm.Admin(ctx, http.MethodPost, "/users", nil, map[string]any{"accessKey": "erin", "secretKey": "erin-secret-123",
		"policies": []string{"readwrite"}}, nil); err != nil {
		t.Fatalf("IAM change without the old nodes: %v", err)
	}

	// They restart without pool 0.
	stopNodes(nodes[2:])
	nodes = runNodes(t, ctx, addrs[2:], pool1, []int{4})
	if got := get(t, s3c(nodes[0].url, rootUser, rootPass), "move", "k/17"); !bytes.Equal(got, body(17)) {
		t.Fatal("k/17 after the restart differs")
	}
	l, err := s3c(nodes[1].url, rootUser, rootPass).ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String("move")})
	if err != nil || len(l.Contents) != 41 {
		t.Fatalf("listing after the restart: %d objects, %v", len(l.Contents), err)
	}
}
