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
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/paps-jp/pinion/internal/client"
	"github.com/paps-jp/pinion/internal/server"
	"github.com/paps-jp/pinion/internal/version"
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
	eps  []string // every node's drives (the same list on every node)
	conf func(*server.Config)
}

// startCluster starts n nodes with drivesPer drives each, in-process.
func startCluster(t *testing.T, n, drivesPer int) []*testNode {
	t.Helper()
	return startClusterWith(t, n, drivesPer, nil)
}

// startClusterWith is startCluster with more settings (conf may be nil).
func startClusterWith(t *testing.T, n, drivesPer int, conf func(*server.Config)) []*testNode {
	t.Helper()
	base := filepath.ToSlash(t.TempDir())
	nodes := make([]*testNode, n)
	var endpoints []string
	for i := range nodes {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		nodes[i] = &testNode{ln: ln, url: "http://" + ln.Addr().String(), conf: conf}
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
			cfg := server.Config{
				Drives: endpoints, Address: nd.ln.Addr().String(), Gate: gate,
				RootUser: rootUser, RootPassword: rootPass, Region: "us-east-1",
				Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
			}
			if conf != nil {
				conf(&cfg)
			}
			inst, err := server.New(ctx, cfg)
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
	for _, nd := range nodes {
		nd.eps = endpoints
	}
	t.Cleanup(func() {
		for _, nd := range nodes {
			if nd.hs != nil {
				nd.hs.Close()
			}
			if nd.inst != nil {
				nd.inst.Close()
			}
		}
	})
	return nodes
}

// stopNode shuts a node down (its drives become unreachable for the others).
func stopNode(nd *testNode) {
	nd.hs.Close()
	nd.inst.Close()
	nd.hs, nd.inst = nil, nil
}

// restartNode starts a stopped node again on the same address and drives.
func restartNode(t *testing.T, ctx context.Context, nd *testNode) {
	t.Helper()
	addr := strings.TrimPrefix(nd.url, "http://")
	var ln net.Listener
	var err error
	for i := 0; i < 50; i++ {
		if ln, err = net.Listen("tcp", addr); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("listen again on %s: %v", addr, err)
	}
	gate := server.NewGate()
	nd.ln, nd.hs = ln, &http.Server{Handler: gate}
	server.ConfigureHTTP2(nd.hs)
	go nd.hs.Serve(ln)
	cfg := server.Config{Drives: nd.eps, Address: addr, Gate: gate, RootUser: rootUser, RootPassword: rootPass,
		Region: "us-east-1", Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if nd.conf != nil {
		nd.conf(&cfg)
	}
	inst, err := server.New(ctx, cfg)
	if err != nil {
		t.Fatalf("restart %s: %v", nd.url, err)
	}
	nd.inst = inst
	gate.Ready(inst.Handler)
	inst.Start(ctx)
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
	// Every node reports its version to the others.
	for _, st := range nodes[1].inst.Nodes() {
		if st.Version != version.Version {
			t.Fatalf("node %s reports version %q", st.URL, st.Version)
		}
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

// TestClusterFaultScenario: a 4-node cluster (8 drives, EC:4) keeps
// serving through node failures, refuses writes below the write quorum,
// and heal repairs the restarted nodes and a corrupted shard until verify
// finds nothing.
func TestClusterFaultScenario(t *testing.T) {
	if testing.Short() {
		t.Skip("multi-node scenario")
	}
	nodes := startCluster(t, 4, 2)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c1 := s3c(nodes[0].url, rootUser, rootPass)
	if _, err := c1.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("chaos")}); err != nil {
		t.Fatal(err)
	}
	put := func(c *s3.Client, key string, n int) error {
		_, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("chaos"), Key: aws.String(key), Body: bytes.NewReader(bytes.Repeat([]byte(key[:1]), n))})
		return err
	}
	want := map[string]int{}
	for i := 0; i < 12; i++ {
		k := fmt.Sprintf("a%02d", i)
		want[k] = 1000 + i*40000
		if err := put(c1, k, want[k]); err != nil {
			t.Fatal(err)
		}
	}
	readAll := func(stage string, c *s3.Client) {
		t.Helper()
		for k, n := range want {
			b := get(t, c, "chaos", k)
			if len(b) != n {
				t.Fatalf("%s: %s has %d bytes, want %d", stage, k, len(b), n)
			}
		}
	}

	// One node down (6 of 8 drives): reads and writes go on.
	stopNode(nodes[3])
	time.Sleep(1200 * time.Millisecond)
	for i := 0; i < 4; i++ {
		k := fmt.Sprintf("b%02d", i)
		want[k] = 70000
		var err error
		for try := 0; try < 20; try++ { // the first calls may still wait for the dead node
			if err = put(c1, k, want[k]); err == nil {
				break
			}
			time.Sleep(200 * time.Millisecond)
		}
		if err != nil {
			t.Fatalf("write with one node down: %v", err)
		}
	}
	readAll("one node down", s3c(nodes[1].url, rootUser, rootPass))

	// Two nodes down (4 of 8 drives = the read quorum): reads still work,
	// writes are refused.
	stopNode(nodes[2])
	time.Sleep(1200 * time.Millisecond)
	readAll("two nodes down", c1)
	if err := put(c1, "c00", 10); err == nil {
		t.Fatal("a write succeeded below the write quorum")
	}

	// Both nodes come back; heal repairs what they missed.
	restartNode(t, ctx, nodes[2])
	restartNode(t, ctx, nodes[3])
	adm, _ := client.New(nodes[0].url, rootUser, rootPass, "us-east-1")
	runJob := func(kind string) map[string]int64 {
		t.Helper()
		deadline := time.Now().Add(60 * time.Second)
		for {
			var j struct {
				ID     string
				Counts map[string]int64
			}
			if err := adm.Admin(ctx, http.MethodPost, "/"+kind, nil, nil, &j); err != nil {
				if time.Now().After(deadline) {
					t.Fatalf("%s: %v", kind, err)
				}
				time.Sleep(200 * time.Millisecond)
				continue
			}
			for {
				var st struct {
					ID      string
					Running bool
					Counts  map[string]int64
					Error   string
				}
				if err := adm.Admin(ctx, http.MethodGet, "/heal", nil, nil, &st); err == nil && st.ID == j.ID && !st.Running {
					if st.Error != "" {
						t.Fatalf("%s job: %s", kind, st.Error)
					}
					return st.Counts
				}
				if time.Now().After(deadline) {
					t.Fatalf("%s job did not finish", kind)
				}
				time.Sleep(100 * time.Millisecond)
			}
		}
	}
	// Wait until node 1 sees every drive again (peers re-check unreachable
	// nodes with a backoff), as an operator would before healing.
	allOnline := func() bool {
		var info struct {
			DriveStatus []struct{ Online bool } `json:"driveStatus"`
		}
		if err := adm.Admin(ctx, http.MethodGet, "/info", nil, nil, &info); err != nil || len(info.DriveStatus) != 8 {
			return false
		}
		for _, d := range info.DriveStatus {
			if !d.Online {
				return false
			}
		}
		return true
	}
	for deadline := time.Now().Add(60 * time.Second); !allOnline(); time.Sleep(200 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the restarted nodes' drives did not come back online")
		}
	}
	healed := runJob("heal")
	t.Logf("heal after the restart: %v", healed)
	if healed["failed"] > 0 {
		t.Fatalf("heal failures: %v", healed)
	}
	readAll("after the restart", s3c(nodes[3].url, rootUser, rootPass))

	// Corrupt one shard on node 4's first drive: verify reports it, heal
	// repairs it, verify is clean again.
	drive := strings.TrimPrefix(nodes[3].eps[6], nodes[3].url)
	if strings.HasPrefix(drive, "/") && len(drive) > 2 && drive[2] == ':' {
		drive = drive[1:] // /C:/... on Windows
	}
	corrupted := ""
	filepath.WalkDir(filepath.Join(drive, "buckets", "bkt-chaos"), func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || corrupted != "" || strings.HasSuffix(p, "meta.json") {
			return nil
		}
		if info, _ := d.Info(); info != nil && info.Size() > 200 {
			b, _ := os.ReadFile(p)
			for i := 100; i < 140 && i < len(b); i++ {
				b[i] ^= 0xff
			}
			os.WriteFile(p, b, 0o644)
			corrupted = p
		}
		return nil
	})
	if corrupted == "" {
		t.Fatal("no shard file found to corrupt")
	}
	if v := runJob("verify"); v["damaged"] == 0 {
		t.Fatalf("verify did not find the corrupted shard %s: %v", corrupted, v)
	}
	// A deep heal reads every shard (a plain heal only checks sizes).
	if h := runJob("heal?deep=1"); h["failed"] != 0 {
		t.Fatalf("heal: %v", h)
	}
	if v := runJob("verify"); v["damaged"] != 0 || v["failed"] != 0 {
		t.Fatalf("verify after heal: %v", v)
	}
	readAll("after repairing the shard", c1)
}
