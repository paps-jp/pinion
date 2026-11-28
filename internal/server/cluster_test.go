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
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/paps-jp/pinion/internal/client"
	"github.com/paps-jp/pinion/internal/server"
)

const (
	rootUser = "clusteradmin"
	rootPass = "clusterpassword"
)

type testNode struct {
	url  string
	inst *server.Instance
	hs   *http.Server
	ln   net.Listener
}

// startCluster starts n nodes with drivesPer drives each, in-process.
func startCluster(t *testing.T, n, drivesPer int) []*testNode {
	t.Helper()
	base := filepath.ToSlash(t.TempDir())
	nodes := make([]*testNode, n)
	var endpoints []string
	for i := range nodes {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		nodes[i] = &testNode{ln: ln, url: "http://" + ln.Addr().String()}
		for d := 1; d <= drivesPer; d++ {
			p := fmt.Sprintf("%s/n%dd%d", base, i+1, d)
			if !strings.HasPrefix(p, "/") {
				p = "/" + p // C:/... -> /C:/...
			}
			endpoints = append(endpoints, nodes[i].url+p)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i, nd := range nodes {
		gate := server.NewGate()
		nd.hs = &http.Server{Handler: gate}
		server.ConfigureHTTP2(nd.hs)
		go nd.hs.Serve(nd.ln)
		wg.Add(1)
		go func(i int, nd *testNode) {
			defer wg.Done()
			inst, err := server.New(ctx, server.Config{
				Drives: endpoints, Address: nd.ln.Addr().String(), Gate: gate,
				RootUser: rootUser, RootPassword: rootPass, Region: "us-east-1",
				Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
			})
			if err != nil {
				errs[i] = err
				return
			}
			nd.inst = inst
			gate.Ready(inst.Handler)
			inst.Start(ctx)
		}(i, nd)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("node %d: %v", i+1, err)
		}
	}
	t.Cleanup(func() {
		for _, nd := range nodes {
			nd.hs.Close()
			nd.inst.Close()
		}
	})
	return nodes
}

func s3c(url, ak, sk string) *s3.Client {
	return s3.New(s3.Options{Region: "us-east-1", BaseEndpoint: aws.String(url), UsePathStyle: true,
		Credentials: credentials.NewStaticCredentialsProvider(ak, sk, "")})
}

func get(t *testing.T, c *s3.Client, bucket, key string) []byte {
	t.Helper()
	out, err := c.GetObject(context.Background(), &s3.GetObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)})
	if err != nil {
		t.Fatalf("get %s: %v", key, err)
	}
	defer out.Body.Close()
	b, _ := io.ReadAll(out.Body)
	return b
}

func TestDistributedCluster(t *testing.T) {
	nodes := startCluster(t, 4, 2) // 8 drives: one set, EC:4
	ctx := context.Background()
	c := make([]*s3.Client, len(nodes))
	for i, nd := range nodes {
		c[i] = s3c(nd.url, rootUser, rootPass)
	}
	if e := nodes[2].inst.Erasure; e == nil || e.SetSize != 8 || e.Parity != 4 {
		t.Fatalf("erasure: %+v", e)
	}

	// A bucket created on node 1 is visible everywhere.
	if _, err := c[0].CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("shared")}); err != nil {
		t.Fatal(err)
	}
	for i := range c {
		if _, err := c[i].HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String("shared")}); err != nil {
			t.Fatalf("node %d does not see the bucket: %v", i+1, err)
		}
	}
	// Write on node 2, read and list on the others.
	body := bytes.Repeat([]byte("distributed "), 50000)
	if _, err := c[1].PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("shared"), Key: aws.String("a/obj"), Body: bytes.NewReader(body)}); err != nil {
		t.Fatal(err)
	}
	for i := range c {
		if got := get(t, c[i], "shared", "a/obj"); !bytes.Equal(got, body) {
			t.Fatalf("node %d read different data", i+1)
		}
		l, err := c[i].ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String("shared")})
		if err != nil || len(l.Contents) != 1 {
			t.Fatalf("node %d listing: %v %v", i+1, l, err)
		}
	}

	// Multipart upload spread over all nodes.
	mp, err := c[0].CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: aws.String("shared"), Key: aws.String("mp")})
	if err != nil {
		t.Fatal(err)
	}
	p1 := bytes.Repeat([]byte{1}, 5<<20)
	p2 := []byte("tail")
	var parts []types.CompletedPart
	for i, data := range [][]byte{p1, p2} {
		up, err := c[i+1].UploadPart(ctx, &s3.UploadPartInput{Bucket: aws.String("shared"), Key: aws.String("mp"),
			UploadId: mp.UploadId, PartNumber: aws.Int32(int32(i + 1)), Body: bytes.NewReader(data)})
		if err != nil {
			t.Fatalf("part %d on node %d: %v", i+1, i+2, err)
		}
		parts = append(parts, types.CompletedPart{ETag: up.ETag, PartNumber: aws.Int32(int32(i + 1))})
	}
	ups, err := c[2].ListMultipartUploads(ctx, &s3.ListMultipartUploadsInput{Bucket: aws.String("shared")})
	if err != nil || len(ups.Uploads) != 1 {
		t.Fatalf("uploads seen by node 3: %v %v", ups, err)
	}
	if _, err := c[3].CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{Bucket: aws.String("shared"), Key: aws.String("mp"),
		UploadId: mp.UploadId, MultipartUpload: &types.CompletedMultipartUpload{Parts: parts}}); err != nil {
		t.Fatalf("complete on node 4: %v", err)
	}
	if got := get(t, c[0], "shared", "mp"); !bytes.Equal(got, append(append([]byte(nil), p1...), p2...)) {
		t.Fatal("multipart object differs")
	}

	// IAM changes reach every node.
	adm, err := client.New(nodes[0].url, rootUser, rootPass, "us-east-1")
	if err != nil {
		t.Fatal(err)
	}
	var u struct {
		AccessKey, SecretKey string
	}
	if err := adm.Admin(ctx, http.MethodPost, "/users", nil, map[string]any{"accessKey": "alice", "secretKey": "alice-secret-123", "policies": []string{"readwrite"}}, &u); err != nil {
		t.Fatal(err)
	}
	// IAM is replicated through the metadata Raft log.
	alice := s3c(nodes[3].url, "alice", "alice-secret-123")
	deadline := time.Now().Add(10 * time.Second)
	for {
		_, err := alice.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String("shared"), Key: aws.String("a/obj")})
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("alice on node 4: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	leaders := 0
	for _, st := range nodes[1].inst.Nodes() {
		if st.Raft == "leader" {
			leaders++
		}
		if st.Raft == "" {
			t.Fatalf("node %s is not a Raft member", st.URL)
		}
	}
	if leaders != 1 {
		t.Fatalf("%d metadata leaders", leaders)
	}

	// Concurrent writers on different nodes are serialized by the
	// distributed lock: with versioning on, every write is a version.
	if _, err := c[0].PutBucketVersioning(ctx, &s3.PutBucketVersioningInput{Bucket: aws.String("shared"),
		VersioningConfiguration: &types.VersioningConfiguration{Status: types.BucketVersioningStatusEnabled}}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range c {
		for j := 0; j < 5; j++ {
			wg.Add(1)
			go func(i, j int) {
				defer wg.Done()
				if _, err := c[i].PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("shared"), Key: aws.String("hot"),
					Body: strings.NewReader(fmt.Sprintf("node %d write %d", i, j))}); err != nil {
					t.Errorf("concurrent put: %v", err)
				}
			}(i, j)
		}
	}
	wg.Wait()
	vs, err := c[2].ListObjectVersions(ctx, &s3.ListObjectVersionsInput{Bucket: aws.String("shared"), Prefix: aws.String("hot")})
	if err != nil || len(vs.Versions) != 20 {
		t.Fatalf("versions after concurrent writes: %d %v", len(vs.Versions), err)
	}

	// Node 4 goes down: the others keep serving reads and writes.
	nodes[3].hs.Close()
	time.Sleep(200 * time.Millisecond)
	if got := get(t, c[0], "shared", "a/obj"); !bytes.Equal(got, body) {
		t.Fatal("read with a node down")
	}
	if _, err := c[1].PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("shared"), Key: aws.String("while-down"), Body: strings.NewReader("x")}); err != nil {
		t.Fatalf("write with a node down: %v", err)
	}
	if got := get(t, c[2], "shared", "while-down"); string(got) != "x" {
		t.Fatal("read of a write made while a node was down")
	}
}

// TestClusterApprovalsAndSearch: an approval requested on one node is
// decided on another (Raft metadata), and search sees writes made on any
// node.
func TestClusterApprovalsAndSearch(t *testing.T) {
	nodes := startCluster(t, 3, 2)
	ctx := context.Background()
	adm := func(i int) *client.Client {
		c, _ := client.New(nodes[i].url, rootUser, rootPass, "us-east-1")
		return c
	}
	if err := adm(0).MakeBucket(ctx, "work"); err != nil {
		t.Fatal(err)
	}
	var u struct{ AccessKey, SecretKey string }
	if err := adm(0).Admin(ctx, http.MethodPost, "/users", nil, map[string]any{"accessKey": "agent", "policies": []string{"readwrite"}}, &u); err != nil {
		t.Fatal(err)
	}
	var agent *client.Client
	deadline := time.Now().Add(30 * time.Second) // generous: the whole suite runs in parallel
	var a client.Approval
	for {
		agent, _ = client.New(nodes[1].url, u.AccessKey, u.SecretKey, "us-east-1")
		var err error
		a, err = agent.RequestApproval(ctx, "put_object_text", []byte(`{"bucket":"work","key":"plan.txt","text":"go"}`), "")
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("request on node 2: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	var list []client.Approval
	for time.Now().Before(deadline) {
		list, _ = adm(2).Approvals(ctx, "pending")
		if len(list) == 1 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if len(list) != 1 || list[0].ID != a.ID {
		t.Fatalf("node 3 does not see the request: %v", list)
	}
	if d, err := adm(2).DecideApproval(ctx, a.ID, true); err != nil || d.Status != "done" {
		t.Fatalf("approve on node 3: %+v %v", d, err)
	}
	for { // followers apply the Raft log a little later
		got, _ := agent.GetApproval(ctx, a.ID)
		if got.Status == "done" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("status on node 2: %+v", got)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := adm(1).PutTags(ctx, "work", "plan.txt", map[string]string{"state": "approved"}); err != nil {
		t.Fatal(err)
	}
	for {
		res, err := adm(0).Search(ctx, "work", "tag.state=approved", 0, "")
		if err == nil && len(res.Objects) == 1 && res.Objects[0].Key == "plan.txt" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("search on node 1: %+v %v", res, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TestClusterIAMConcurrentChanges: users created at the same time on every
// node are either committed everywhere or refused with 409 (never lost).
func TestClusterIAMConcurrentChanges(t *testing.T) {
	nodes := startCluster(t, 3, 2)
	ctx := context.Background()
	var mu sync.Mutex
	created := map[string]bool{}
	conflicts := 0
	var wg sync.WaitGroup
	for n := range nodes {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			c, _ := client.New(nodes[n].url, rootUser, rootPass, "us-east-1")
			for i := 0; i < 8; i++ {
				name := fmt.Sprintf("u%d-%d", n, i)
				err := c.Admin(ctx, http.MethodPost, "/users", nil, map[string]any{"accessKey": name, "policies": []string{"readonly"}}, nil)
				mu.Lock()
				switch {
				case err == nil:
					created[name] = true
				case strings.Contains(err.Error(), "ConcurrentChange"):
					conflicts++
				default:
					t.Errorf("create %s on node %d: %v", name, n+1, err)
				}
				mu.Unlock()
			}
		}(n)
	}
	wg.Wait()
	t.Logf("%d users created, %d conflicts", len(created), conflicts)
	if len(created) == 0 {
		t.Fatal("no user was created")
	}
	deadline := time.Now().Add(30 * time.Second)
	for n := range nodes {
		c, _ := client.New(nodes[n].url, rootUser, rootPass, "us-east-1")
		for {
			var out struct {
				Users []struct{ AccessKey string } `json:"users"`
			}
			err := c.Admin(ctx, http.MethodGet, "/users", nil, nil, &out)
			have := map[string]bool{}
			for _, u := range out.Users {
				have[u.AccessKey] = true
			}
			missing := 0
			for name := range created {
				if !have[name] {
					missing++
				}
			}
			if err == nil && missing == 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("node %d lacks %d acknowledged users (%v)", n+1, missing, err)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
}
