// SPDX-License-Identifier: MIT OR Apache-2.0

package server_test

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/paps-jp/pinion/internal/client"
	"github.com/paps-jp/pinion/internal/server"
)

// buildSearchText builds the bundled text search plugin into a plugins
// directory laid out like a release (plugins/search-text/).
func buildSearchText(t *testing.T) string {
	t.Helper()
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not found")
	}
	if testing.Short() {
		t.Skip("builds the text search plugin")
	}
	bundled := filepath.Join(t.TempDir(), "plugins")
	dir := filepath.Join(bundled, "search-text")
	os.MkdirAll(dir, 0o755)
	src := filepath.Join("..", "..", "plugins", "search-text")
	exe := "pinion-search-text"
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	cmd := exec.Command(gobin, "build", "-o", filepath.Join(dir, exe), ".")
	cmd.Dir = src
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOFLAGS=-p=1", "GOMAXPROCS=1")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build search-text: %v\n%s", err, b)
	}
	man, err := os.ReadFile(filepath.Join(src, "pinion-plugin.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "pinion-plugin.yaml"), man, 0o644)
	return bundled
}

// leader returns the index of the node that leads the cluster metadata.
func leader(t *testing.T, nodes []*testNode) int {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		for i, nd := range nodes {
			if nd.inst == nil {
				continue
			}
			for _, st := range nd.inst.Nodes() {
				if st.Self && st.Raft == "leader" {
					return i
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("no metadata leader")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// The first pool of a cluster with text search is decommissioned: its keys
// move to the other pool, and its nodes leave the metadata group, so the
// leader, which holds the index, moves to a node of the other pool. The
// index is built again there, and every document stays found, the ones
// written meanwhile included, also once the old nodes stop.
func TestTextSearchSurvivesDecommission(t *testing.T) {
	bundled := buildSearchText(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	base := filepath.ToSlash(t.TempDir())
	addrs := freeAddrs(t, 4)
	pool0 := append(nodeDrives(base, addrs[0], 1, 2), nodeDrives(base, addrs[1], 2, 2)...)
	pool1 := append(nodeDrives(base, addrs[2], 3, 2), nodeDrives(base, addrs[3], 4, 2)...)
	tune := func(c *server.Config) {
		c.BundledPluginsDir = bundled
		c.NotifyBackoff = 20 * time.Millisecond
	}
	// Pool 0 first, then both pools (the nodes of pool 1 added).
	first := runNodes(t, ctx, addrs[:2], pool0, []int{4}, tune)
	stopNodes(first)
	nodes := runNodes(t, ctx, addrs, append(append([]string(nil), pool0...), pool1...), []int{4, 4}, tune)
	defer func() { stopNodes(nodes) }()
	adm := func(i int) *client.Client {
		c, _ := client.New(nodes[i].url, rootUser, rootPass, "us-east-1")
		return c
	}
	if err := adm(2).MakeBucket(ctx, "docs"); err != nil {
		t.Fatal(err)
	}
	put := func(i int, key, body string) {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); ; {
			_, err := s3c(nodes[i].url, rootUser, rootPass).PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("docs"), Key: aws.String(key),
				Body: strings.NewReader(body), ContentType: aws.String("text/plain")})
			if err == nil {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("put %s on node %d: %v", key, i+1, err)
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	var want []string
	for i := 0; i < 12; i++ {
		key := fmt.Sprintf("bill-%02d.txt", i)
		put(i%4, key, fmt.Sprintf("請求書 %d", i))
		want = append(want, key)
	}
	for deadline := time.Now().Add(60 * time.Second); ; {
		err := adm(0).Admin(ctx, http.MethodPut, "/text-index/docs", nil, nil, nil)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("enable: %v", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	find := func(i int) {
		t.Helper()
		sort.Strings(want)
		wantS := strings.Join(want, ",")
		deadline := time.Now().Add(90 * time.Second)
		var got string
		for {
			res, err := adm(i).Search(ctx, "docs", "text:請求書", 0, "")
			if err == nil {
				var ks []string
				for _, o := range res.Objects {
					ks = append(ks, o.Key)
				}
				sort.Strings(ks)
				if got = strings.Join(ks, ","); got == wantS {
					return
				}
			} else {
				got = err.Error()
			}
			if time.Now().After(deadline) {
				t.Fatalf("search on node %d: %s, want %s", i+1, got, wantS)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	for i := range nodes {
		find(i)
	}

	// Pool 0 goes: its keys move, its nodes leave the metadata group.
	before := leader(t, nodes)
	if err := adm(2).Admin(ctx, http.MethodPost, "/pools/0/decommission", nil, nil, nil); err != nil {
		t.Fatalf("decommission: %v", err)
	}
	put(3, "bill-during.txt", "請求書 の 写し")
	want = append(want, "bill-during.txt")
	var ps struct {
		Pools []struct {
			State string `json:"state"`
		} `json:"pools"`
	}
	for deadline := time.Now().Add(90 * time.Second); ; {
		if err := adm(2).Admin(ctx, http.MethodGet, "/pools", nil, nil, &ps); err != nil {
			t.Fatal(err)
		}
		if len(ps.Pools) == 2 && ps.Pools[0].State == "decommissioned" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("pools: %+v", ps.Pools)
		}
		time.Sleep(200 * time.Millisecond)
	}
	for deadline := time.Now().Add(60 * time.Second); ; {
		lead := leader(t, nodes)
		if lead >= 2 {
			t.Logf("the metadata leader (the text index) was node %d, is node %d", before+1, lead+1)
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("node %d of the decommissioned pool still leads", lead+1)
		}
		time.Sleep(200 * time.Millisecond)
	}
	put(2, "bill-after.txt", "請求書 の 控え")
	want = append(want, "bill-after.txt")
	find(2)
	find(3)

	// The old nodes stop: the index is on the remaining ones.
	stopNodes(nodes[:2])
	nodes[0].inst, nodes[1].inst = nil, nil
	find(2)
	find(3)
}

// In a cluster, the metadata leader holds the text index and every node
// indexes, searches and reports through it. When it stops, the next leader
// takes the index over and builds it again, the objects written meanwhile
// included; a node that no longer holds it drops its copy.
func TestClusterTextSearch(t *testing.T) {
	bundled := buildSearchText(t)
	nodes := startClusterWith(t, 3, 2, func(c *server.Config) {
		c.BundledPluginsDir = bundled
		c.NotifyBackoff = 20 * time.Millisecond
		c.KMSSecretKey = "pinion-test:" + "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=" // 32 bytes
	})
	ctx := context.Background()
	adm := func(i int) *client.Client {
		c, _ := client.New(nodes[i].url, rootUser, rootPass, "us-east-1")
		return c
	}
	lead := leader(t, nodes)
	other := (lead + 1) % 3
	third := (lead + 2) % 3
	if err := adm(other).MakeBucket(ctx, "docs"); err != nil {
		t.Fatal(err)
	}
	putIn := func(i int, bucket, key, body string) {
		t.Helper()
		c := s3c(nodes[i].url, rootUser, rootPass)
		if _, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(bucket), Key: aws.String(key),
			Body: strings.NewReader(body), ContentType: aws.String("text/plain")}); err != nil {
			t.Fatalf("put %s on node %d: %v", key, i+1, err)
		}
	}
	put := func(i int, key, body string) { t.Helper(); putIn(i, "docs", key, body) }
	put(other, "before.txt", "今月の請求書です") // indexed by the backfill
	deadline := time.Now().Add(60 * time.Second)
	// A bucket with default encryption: its index is encrypted with a key
	// each node derives from the KMS.
	vault := s3c(nodes[other].url, rootUser, rootPass)
	if _, err := vault.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("vault")}); err != nil {
		t.Fatal(err)
	}
	if _, err := vault.PutBucketEncryption(ctx, &s3.PutBucketEncryptionInput{Bucket: aws.String("vault"), ServerSideEncryptionConfiguration: &types.ServerSideEncryptionConfiguration{
		Rules: []types.ServerSideEncryptionRule{{ApplyServerSideEncryptionByDefault: &types.ServerSideEncryptionByDefault{SSEAlgorithm: types.ServerSideEncryptionAes256}}}}}); err != nil {
		t.Fatal(err)
	}
	putIn(third, "vault", "secret.txt", "請求書の秘密")
	for { // enabled on a node that does not hold the index
		err := adm(third).Admin(ctx, http.MethodPut, "/text-index/docs", nil, nil, nil)
		if err == nil {
			err = adm(other).Admin(ctx, http.MethodPut, "/text-index/vault", nil, nil, nil)
		}
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("enable on node %d: %v", third+1, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	put(third, "after.txt", "請求書の控え") // indexed from node 3's queue
	var findIn func(i int, bucket, want string)
	find := func(i int, want string) { t.Helper(); findIn(i, "docs", want) }
	findIn = func(i int, bucket, want string) {
		t.Helper()
		deadline := time.Now().Add(90 * time.Second)
		var got string
		for {
			res, err := adm(i).Search(ctx, bucket, "text:請求書", 0, "")
			if err == nil {
				var ks []string
				for _, o := range res.Objects {
					ks = append(ks, o.Key)
				}
				sort.Strings(ks)
				if got = strings.Join(ks, ","); got == want {
					return
				}
			} else {
				got = err.Error()
			}
			if time.Now().After(deadline) {
				t.Fatalf("search %s on node %d: %s, want %s", bucket, i+1, got, want)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	for i := range nodes {
		find(i, "after.txt,before.txt")
		findIn(i, "vault", "secret.txt")
	}
	var st struct {
		Duty    string `json:"duty"`
		Buckets []struct {
			Bucket  string `json:"bucket"`
			Objects int64  `json:"objects"`
		} `json:"buckets"`
	}
	if err := adm(other).Admin(ctx, http.MethodGet, "/text-index/docs", nil, nil, &st); err != nil || st.Duty != nodes[lead].url ||
		len(st.Buckets) != 1 || st.Buckets[0].Objects != 2 {
		t.Fatalf("status on node %d: %+v %v", other+1, st, err)
	}
	// Only the leader keeps an index.
	indexDir := func(i int) string {
		p := strings.TrimPrefix(nodes[i].eps[i*2][len(nodes[i].url):], "/")
		if runtime.GOOS != "windows" {
			p = "/" + p
		}
		return filepath.Join(filepath.FromSlash(p), ".pinion.sys", "plugin-data", "search-text", "index", "b-docs")
	}
	hasIndex := func(i int) bool {
		ents, err := os.ReadDir(indexDir(i))
		if err != nil {
			return false
		}
		for _, e := range ents {
			if strings.HasSuffix(e.Name(), ".ngp") {
				return true
			}
		}
		return false
	}
	if !hasIndex(lead) || hasIndex(other) || hasIndex(third) {
		t.Fatalf("indexes: leader %v, others %v %v", hasIndex(lead), hasIndex(other), hasIndex(third))
	}

	// The leader stops: the next one takes the index over.
	stopNode(nodes[lead])
	put(other, "during.txt", "請求書の写し")
	find(third, "after.txt,before.txt,during.txt")
	find(other, "after.txt,before.txt,during.txt")
	findIn(other, "vault", "secret.txt")
	next := leader(t, nodes)
	if !hasIndex(next) {
		t.Fatalf("node %d leads and has no index", next+1)
	}
	// The former leader comes back as a follower and drops its copy.
	cctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	restartNode(t, cctx, nodes[lead])
	deadline = time.Now().Add(60 * time.Second)
	for hasIndex(lead) {
		if time.Now().After(deadline) {
			t.Fatalf("node %d still has its index", lead+1)
		}
		time.Sleep(100 * time.Millisecond)
	}
	find(lead, "after.txt,before.txt,during.txt")
}
