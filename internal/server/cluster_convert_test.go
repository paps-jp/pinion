// SPDX-License-Identifier: MIT OR Apache-2.0

package server_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
	"github.com/paps-jp/pinion/internal/storage/drive"
	"github.com/paps-jp/pinion/internal/storage/erasure"
)

// A server that ran alone with two pools becomes the first node of a cluster
// with `pinion cluster init DIR...`: its objects, bucket settings, users, KMS
// keys and replication targets are all there when it starts as a cluster
// node, and new machines that join see them too.
func TestConvertServerToCluster(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	base := filepath.ToSlash(t.TempDir())
	kmsKey := "main:" + base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	var paths []string
	for d := 1; d <= 6; d++ {
		paths = append(paths, fmt.Sprintf("%s/s%d", base, d))
	}

	// The server, alone: a pool of 4 drives, then restarted with 2 more
	// drives as a second pool.
	startSingle := func(drives []string, groups []int) *server.Instance {
		t.Helper()
		in, err := server.New(ctx, server.Config{Drives: drives, DriveGroups: groups, RootUser: rootUser, RootPassword: rootPass,
			KMSSecretKey: kmsKey, Region: "us-east-1", Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
		if err != nil {
			t.Fatal(err)
		}
		return in
	}
	startSingle(paths[:4], nil).Close()
	single := startSingle(paths, []int{4, 2})
	hs := httptest.NewServer(single.Handler)
	single.Start(ctx)
	s3Plain := s3.New(s3.Options{Region: "us-east-1", BaseEndpoint: aws.String(hs.URL), UsePathStyle: true,
		Credentials: credentials.NewStaticCredentialsProvider(rootUser, rootPass, "")})
	admPlain, err := client.New(hs.URL, rootUser, rootPass, "us-east-1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s3Plain.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("keep")}); err != nil {
		t.Fatal(err)
	}
	if _, err := s3Plain.PutBucketVersioning(ctx, &s3.PutBucketVersioningInput{Bucket: aws.String("keep"),
		VersioningConfiguration: &types.VersioningConfiguration{Status: types.BucketVersioningStatusEnabled}}); err != nil {
		t.Fatal(err)
	}
	body := func(i int) []byte { return bytes.Repeat([]byte(fmt.Sprintf("kept %d ", i)), 3000) }
	for i := 0; i < 12; i++ {
		in := &s3.PutObjectInput{Bucket: aws.String("keep"), Key: aws.String(fmt.Sprintf("old/%d", i)), Body: bytes.NewReader(body(i))}
		if i%3 == 0 {
			in.ServerSideEncryption = types.ServerSideEncryptionAes256
		}
		if _, err := s3Plain.PutObject(ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := single.IAM.AddUser("alice", "alice-secret-key", []string{"readonly"}); err != nil {
		t.Fatal(err)
	}
	if err := admPlain.Admin(ctx, http.MethodPost, "/kms/keys?name=second", nil, nil, nil); err != nil {
		t.Fatalf("create KMS key: %v", err)
	}
	if err := admPlain.Admin(ctx, http.MethodPost, "/replication/targets", nil, map[string]any{"id": "offsite", "endpoint": hs.URL,
		"bucket": "keep", "accessKey": rootUser, "secretKey": rootPass}, nil); err != nil {
		t.Fatalf("add replication target: %v", err)
	}
	hs.Close()
	single.Close()

	// pinion cluster init --advertise https://localhost:PORT DIR...
	var drives []drive.Drive
	for _, p := range paths {
		l, err := drive.NewLocal(p, false)
		if err != nil {
			t.Fatal(err)
		}
		drives = append(drives, l)
	}
	insp, err := erasure.InspectDrives(ctx, drives)
	if err != nil || fmt.Sprint(insp.Groups) != "[4 2]" {
		t.Fatalf("inspect: %+v %v", insp, err)
	}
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
	nodes[0].kms = kmsKey
	defer func() {
		for _, nd := range nodes {
			nd.stop()
		}
	}()
	var pool []string
	for _, p := range paths {
		u := p
		if !strings.HasPrefix(u, "/") {
			u = "/" + u
		}
		pool = append(pool, nodes[0].url+u)
	}
	if _, err := clusterdir.InitWith(nodes[0].dir, nodes[0].url, pool, clusterdir.InitOptions{Groups: insp.Groups, LocalDrives: paths}); err != nil {
		t.Fatal(err)
	}
	if err := startTLSNode(t, ctx, nodes[0]); err != nil {
		t.Fatalf("start node 1: %v", err)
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
	// check reads what the server had through node nd.
	check := func(nd *tlsNode) {
		t.Helper()
		for i := 0; i < 12; i++ {
			if got := get(t, s3For(nd.url), "keep", fmt.Sprintf("old/%d", i)); !bytes.Equal(got, body(i)) {
				t.Fatalf("%s: old/%d differs", nd.url, i)
			}
		}
		v, err := s3For(nd.url).GetBucketVersioning(ctx, &s3.GetBucketVersioningInput{Bucket: aws.String("keep")})
		if err != nil || v.Status != types.BucketVersioningStatusEnabled {
			t.Fatalf("%s: versioning %v %v", nd.url, v, err)
		}
		adm := admFor(nd.url)
		var users struct {
			Users []struct {
				AccessKey string `json:"accessKey"`
			} `json:"users"`
		}
		var keys struct {
			Keys []string `json:"keys"`
		}
		var targets struct {
			Targets []struct {
				ID string `json:"id"`
			} `json:"targets"`
		}
		for deadline := time.Now().Add(20 * time.Second); ; {
			users.Users, keys.Keys, targets.Targets = nil, nil, nil
			_ = adm.Admin(ctx, http.MethodGet, "/users", nil, nil, &users)
			_ = adm.Admin(ctx, http.MethodGet, "/kms", nil, nil, &keys)
			_ = adm.Admin(ctx, http.MethodGet, "/replication/targets", nil, nil, &targets)
			ok := len(users.Users) == 1 && users.Users[0].AccessKey == "alice" &&
				strings.Contains(strings.Join(keys.Keys, ","), "second") &&
				len(targets.Targets) == 1 && targets.Targets[0].ID == "offsite"
			if ok {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: users %+v, KMS keys %v, replication targets %+v", nd.url, users.Users, keys.Keys, targets.Targets)
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	check(nodes[0])

	// Two machines join as a new pool, once the configuration is moved.
	var opened struct {
		Request struct {
			Token string `json:"token"`
		} `json:"request"`
	}
	adm := admFor(nodes[0].url)
	for deadline := time.Now().Add(30 * time.Second); ; {
		err := adm.Admin(ctx, http.MethodPost, "/cluster/add", nil, map[string]any{"nodes": 2, "drives": []string{"/data1", "/data2"}}, &opened)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("open the pool request: %v", err)
		}
		time.Sleep(200 * time.Millisecond)
	}
	added := make(chan error, 2)
	for i := 1; i < 3; i++ {
		_, port, _ := net.SplitHostPort(nodes[i].ln.Addr().String())
		if _, err := clusterdir.JoinPool(ctx, nodes[i].dir, opened.Request.Token,
			clusterdir.JoinOptions{Port: port, Drives: []string{drivePath(base, i+1, 1), drivePath(base, i+1, 2)}}); err != nil {
			t.Fatalf("join node %d: %v", i+1, err)
		}
		go func(i int) { added <- startTLSNode(t, ctx, nodes[i]) }(i)
	}
	for i := 0; i < 2; i++ {
		select {
		case err := <-added:
			if err != nil {
				t.Fatalf("new node: %v", err)
			}
		case <-time.After(90 * time.Second):
			t.Fatal("the pool was not added")
		}
	}
	check(nodes[2])
	for i := 0; i < 10; i++ {
		if _, err := s3For(nodes[i%3].url).PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("keep"), Key: aws.String(fmt.Sprintf("new/%d", i)),
			Body: bytes.NewReader(body(100 + i))}); err != nil {
			t.Fatalf("put new/%d: %v", i, err)
		}
	}

	// Node 1 restarts as a cluster node; the import is not redone.
	nodes[0].stop()
	if err := startTLSNode(t, ctx, nodes[0]); err != nil {
		t.Fatalf("restart node 1: %v", err)
	}
	check(nodes[0])
	for i := 0; i < 10; i++ {
		if got := get(t, s3For(nodes[(i+1)%3].url), "keep", fmt.Sprintf("new/%d", i)); !bytes.Equal(got, body(100+i)) {
			t.Fatalf("new/%d differs", i)
		}
	}
	if c, err := nodes[0].dir.Load(); err != nil || len(c.Pool) != 10 || fmt.Sprint(c.Groups) != "[4 2 4]" || !c.Converted {
		t.Fatalf("node 1 cluster.json: %+v %v", c, err)
	}
}
