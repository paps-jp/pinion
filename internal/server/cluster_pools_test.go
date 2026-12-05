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

// runNodes starts one node per address with the same endpoint list and
// drive groups (the arguments of each pool), in parallel.
func runNodes(t *testing.T, ctx context.Context, addrs, eps []string, groups []int) []*testNode {
	t.Helper()
	nodes := make([]*testNode, len(addrs))
	errs := make([]error, len(addrs))
	var wg sync.WaitGroup
	for i, addr := range addrs {
		var ln net.Listener
		var err error
		for try := 0; try < 50; try++ {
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
			inst, err := server.New(ctx, server.Config{Drives: eps, DriveGroups: groups, Address: addr, Gate: gate,
				RootUser: rootUser, RootPassword: rootPass, Region: "us-east-1",
				Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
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

// freeAddrs reserves n loopback addresses.
func freeAddrs(t *testing.T, n int) []string {
	var out []string
	for i := 0; i < n; i++ {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, ln.Addr().String())
		ln.Close()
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
	// Decommissioning is not supported in a distributed deployment yet.
	adm, _ = client.New(nodes[1].url, rootUser, rootPass, "us-east-1")
	if err := adm.Admin(ctx, http.MethodPost, "/pools/0/decommission", nil, nil, nil); err == nil {
		t.Fatal("decommission of a distributed pool was accepted")
	}
}
