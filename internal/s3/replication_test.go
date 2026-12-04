// SPDX-License-Identifier: MIT OR Apache-2.0

package s3_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/paps-jp/pinion/internal/lifecycle"
	"github.com/paps-jp/pinion/internal/server"
)

// flakyHandler answers 503 while down is set.
type flakyHandler struct {
	h    http.Handler
	down atomic.Bool
}

func (f *flakyHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if f.down.Load() {
		http.Error(w, "down", http.StatusServiceUnavailable)
		return
	}
	f.h.ServeHTTP(w, r)
}

func waitStatus(t *testing.T, c *s3.Client, bucket, key, want string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		h, err := c.HeadObject(context.Background(), &s3.HeadObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)})
		if err == nil && string(h.ReplicationStatus) == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: replication status %v (%v), want %s", key, h, err, want)
		}
		time.Sleep(30 * time.Millisecond)
	}
}

func TestReplication(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// Destination (a plain single-drive Pinion behind a switch).
	dstInst, err := server.New(ctx, server.Config{Drives: []string{t.TempDir()}, RootUser: "dstadmin", RootPassword: "dstpassword1",
		Region: "us-east-1", Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	fh := &flakyHandler{h: dstInst.Handler}
	dst := httptest.NewServer(fh)
	defer dst.Close()
	dc := userClient(dst.URL, "dstadmin", "dstpassword1")
	if _, err := dc.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("offsite")}); err != nil {
		t.Fatal(err)
	}

	// Source: an erasure pool with a KMS key, background workers running.
	base := t.TempDir()
	var drives []string
	for i := 1; i <= 4; i++ {
		drives = append(drives, filepath.Join(base, fmt.Sprintf("d%d", i)))
	}
	src, err := server.New(ctx, server.Config{Drives: drives, RootUser: testAK, RootPassword: testSK, Region: "us-east-1",
		KMSSecretKey: testKMSKey, ReplicationBackoff: 50 * time.Millisecond, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	src.Start(ctx)
	ts := httptest.NewServer(src.Handler)
	defer ts.Close()
	c := awsClient(t, ts.URL)
	if _, err := c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("prod")}); err != nil {
		t.Fatal(err)
	}
	// Written before replication is configured: only resync copies it.
	c.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("prod"), Key: aws.String("old.txt"), Body: strings.NewReader("old")})

	adm := rootAdmin(t, ts.URL)
	if err := adm.Admin(ctx, http.MethodPost, "/replication/targets", nil, map[string]any{
		"id": "dr-site", "endpoint": dst.URL, "bucket": "offsite", "accessKey": "dstadmin", "secretKey": "wrong"}, nil); err == nil {
		t.Fatal("a target with wrong credentials was accepted")
	}
	if err := adm.Admin(ctx, http.MethodPost, "/replication/targets", nil, map[string]any{
		"id": "dr-site", "endpoint": dst.URL, "bucket": "offsite", "accessKey": "dstadmin", "secretKey": "dstpassword1"}, nil); err != nil {
		t.Fatal(err)
	}
	cfg := &types.ReplicationConfiguration{Role: aws.String(""), Rules: []types.ReplicationRule{{
		ID: aws.String("all"), Status: types.ReplicationRuleStatusEnabled, Priority: aws.Int32(1),
		Filter:                  &types.ReplicationRuleFilter{Prefix: aws.String("")},
		DeleteMarkerReplication: &types.DeleteMarkerReplication{Status: types.DeleteMarkerReplicationStatusEnabled},
		Destination:             &types.Destination{Bucket: aws.String("arn:pinion:replication::dr-site:offsite")}}}}
	if _, err := c.PutBucketReplication(ctx, &s3.PutBucketReplicationInput{Bucket: aws.String("prod"), ReplicationConfiguration: cfg}); apiCode(err) != "InvalidRequest" {
		t.Fatalf("replication without versioning: %v", err)
	}
	c.PutBucketVersioning(ctx, &s3.PutBucketVersioningInput{Bucket: aws.String("prod"),
		VersioningConfiguration: &types.VersioningConfiguration{Status: types.BucketVersioningStatusEnabled}})
	bad := *cfg
	bad.Rules = []types.ReplicationRule{cfg.Rules[0]}
	bad.Rules[0].Destination = &types.Destination{Bucket: aws.String("arn:pinion:replication::nope:offsite")}
	if _, err := c.PutBucketReplication(ctx, &s3.PutBucketReplicationInput{Bucket: aws.String("prod"), ReplicationConfiguration: &bad}); apiCode(err) != "MalformedXML" {
		t.Fatalf("unknown target: %v", err)
	}
	if _, err := c.PutBucketReplication(ctx, &s3.PutBucketReplicationInput{Bucket: aws.String("prod"), ReplicationConfiguration: cfg}); err != nil {
		t.Fatal(err)
	}

	// A new version is PENDING, then COMPLETED; the copy is a REPLICA.
	body := bytes.Repeat([]byte("replicate me "), 1000)
	_, err = c.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("prod"), Key: aws.String("a/report.csv"), Body: bytes.NewReader(body),
		ContentType: aws.String("text/csv"), Metadata: map[string]string{"owner": "ops"}, ServerSideEncryption: types.ServerSideEncryptionAes256})
	if err != nil {
		t.Fatal(err)
	}
	waitStatus(t, c, "prod", "a/report.csv", "COMPLETED")
	rh, err := dc.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String("offsite"), Key: aws.String("a/report.csv")})
	if err != nil || rh.ReplicationStatus != types.ReplicationStatusReplica || aws.ToString(rh.ContentType) != "text/csv" || rh.Metadata["owner"] != "ops" {
		t.Fatalf("replica: %+v %v", rh, err)
	}
	if got := getBody(t)(dc.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("offsite"), Key: aws.String("a/report.csv")})); !bytes.Equal(got, body) {
		t.Fatal("replica content differs (SSE-S3 source must be replicated as plaintext)")
	}

	// The destination goes down: the version is FAILED, then retried.
	fh.down.Store(true)
	c.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("prod"), Key: aws.String("while-down"), Body: strings.NewReader("later")})
	waitStatus(t, c, "prod", "while-down", "FAILED")
	fh.down.Store(false)
	waitStatus(t, c, "prod", "while-down", "COMPLETED")

	// Delete markers are replicated.
	c.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String("prod"), Key: aws.String("while-down")})
	deadline := time.Now().Add(10 * time.Second)
	for exists(dc, "offsite", "while-down") {
		if time.Now().After(deadline) {
			t.Fatal("delete marker not replicated")
		}
		time.Sleep(30 * time.Millisecond)
	}

	// Resync copies what existed before; verify compares.
	if exists(dc, "offsite", "old.txt") {
		t.Fatal("pre-existing object replicated without resync")
	}
	var rs map[string]any
	if err := adm.Admin(ctx, http.MethodPost, "/replication/resync?bucket=prod", nil, nil, &rs); err != nil || rs["queued"].(float64) < 1 {
		t.Fatalf("resync: %v %v", rs, err)
	}
	waitStatus(t, c, "prod", "old.txt", "COMPLETED")
	var job map[string]any
	if err := adm.Admin(ctx, http.MethodPost, "/replication/verify?bucket=prod", nil, nil, &job); err != nil {
		t.Fatal(err)
	}
	for job["running"] == true {
		time.Sleep(30 * time.Millisecond)
		adm.Admin(ctx, http.MethodGet, "/heal", nil, nil, &job)
	}
	counts := job["counts"].(map[string]any)
	if counts["ok"].(float64) != 2 || counts["missing"] != nil {
		t.Fatalf("replica verify: %v", job)
	}

	// Protection level: trash + replication on every bucket -> 3, + Object Lock -> 4.
	c.PutBucketLifecycleConfiguration(ctx, &s3.PutBucketLifecycleConfigurationInput{Bucket: aws.String("prod"),
		LifecycleConfiguration: lifecycleXMLToAWS(lifecycle.TrashRules(7))})
	if lv := src.Protection().Level; lv != 3 {
		t.Fatalf("protection level with trash and replication: %d (%s)", lv, src.Protection().Summary)
	}
	c.PutObjectLockConfiguration(ctx, &s3.PutObjectLockConfigurationInput{Bucket: aws.String("prod"),
		ObjectLockConfiguration: &types.ObjectLockConfiguration{ObjectLockEnabled: types.ObjectLockEnabledEnabled}})
	if lv := src.Protection().Level; lv != 4 {
		t.Fatalf("protection level with Object Lock: %d", lv)
	}
	// Metrics.
	resp, err := http.Get(ts.URL + "/pinion/metrics")
	if err == nil {
		resp.Body.Close()
	}
}

// lifecycleXMLToAWS converts Pinion lifecycle rules to SDK types.
func lifecycleXMLToAWS(rules []lifecycle.Rule) *types.BucketLifecycleConfiguration {
	out := &types.BucketLifecycleConfiguration{}
	for _, r := range rules {
		lr := types.LifecycleRule{ID: aws.String(r.ID), Status: types.ExpirationStatusEnabled, Filter: &types.LifecycleRuleFilter{Prefix: aws.String("")}}
		if nv := r.NoncurrentVersionExpiration; nv != nil {
			lr.NoncurrentVersionExpiration = &types.NoncurrentVersionExpiration{NoncurrentDays: aws.Int32(int32(nv.NoncurrentDays))}
		}
		if e := r.Expiration; e != nil && e.ExpiredObjectDeleteMarker != nil {
			lr.Expiration = &types.LifecycleExpiration{ExpiredObjectDeleteMarker: e.ExpiredObjectDeleteMarker}
		}
		out.Rules = append(out.Rules, lr)
	}
	return out
}

// Lifecycle keeps a version that replication has not copied yet (a hot
// bucket expiring what a cold one keeps must not lose what the cold one
// lacks), and expires it once it is copied.
func TestLifecycleWaitsForReplication(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	dstInst, err := server.New(ctx, server.Config{Drives: []string{t.TempDir()}, RootUser: "dstadmin", RootPassword: "dstpassword1",
		Region: "us-east-1", Log: quiet})
	if err != nil {
		t.Fatal(err)
	}
	fh := &flakyHandler{h: dstInst.Handler}
	dst := httptest.NewServer(fh)
	defer dst.Close()
	dc := userClient(dst.URL, "dstadmin", "dstpassword1")
	if _, err := dc.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("cold")}); err != nil {
		t.Fatal(err)
	}
	src, err := server.New(ctx, server.Config{Drives: []string{t.TempDir()}, RootUser: testAK, RootPassword: testSK, Region: "us-east-1",
		ReplicationBackoff: 50 * time.Millisecond, Log: quiet})
	if err != nil {
		t.Fatal(err)
	}
	src.Start(ctx)
	ts := httptest.NewServer(src.Handler)
	defer ts.Close()
	c := awsClient(t, ts.URL)
	hot := aws.String("hot")
	c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: hot})
	c.PutBucketVersioning(ctx, &s3.PutBucketVersioningInput{Bucket: hot,
		VersioningConfiguration: &types.VersioningConfiguration{Status: types.BucketVersioningStatusEnabled}})
	if err := rootAdmin(t, ts.URL).Admin(ctx, http.MethodPost, "/replication/targets", nil, map[string]any{
		"id": "cold", "endpoint": dst.URL, "bucket": "cold", "accessKey": "dstadmin", "secretKey": "dstpassword1"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := c.PutBucketReplication(ctx, &s3.PutBucketReplicationInput{Bucket: hot, ReplicationConfiguration: &types.ReplicationConfiguration{
		Role: aws.String(""), Rules: []types.ReplicationRule{{ID: aws.String("all"), Status: types.ReplicationRuleStatusEnabled, Priority: aws.Int32(1),
			Filter:                  &types.ReplicationRuleFilter{Prefix: aws.String("pages/")},
			DeleteMarkerReplication: &types.DeleteMarkerReplication{Status: types.DeleteMarkerReplicationStatusDisabled},
			Destination:             &types.Destination{Bucket: aws.String("arn:pinion:replication::cold:cold")}}}}}); err != nil {
		t.Fatal(err)
	}
	_, err = c.PutBucketLifecycleConfiguration(ctx, &s3.PutBucketLifecycleConfigurationInput{Bucket: hot,
		LifecycleConfiguration: &types.BucketLifecycleConfiguration{Rules: []types.LifecycleRule{
			{ID: aws.String("age"), Status: types.ExpirationStatusEnabled, Filter: &types.LifecycleRuleFilter{Prefix: aws.String("")},
				Expiration:                  &types.LifecycleExpiration{Days: aws.Int32(1)},
				NoncurrentVersionExpiration: &types.NoncurrentVersionExpiration{NoncurrentDays: aws.Int32(1)}},
		}}})
	if err != nil {
		t.Fatal(err)
	}
	put := func(key, body string) {
		if _, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: hot, Key: aws.String(key), Body: strings.NewReader(body)}); err != nil {
			t.Fatal(err)
		}
	}
	put("pages/a.jsonl", "v1")
	waitStatus(t, c, "hot", "pages/a.jsonl", "COMPLETED")
	fh.down.Store(true)
	put("pages/a.jsonl", "v2") // the current version, not copied; v1 is non-current and copied
	put("pages/b.jsonl", "b")
	put("local/c.txt", "c") // no replication rule: expires as before
	waitStatus(t, c, "hot", "pages/a.jsonl", "FAILED")
	waitStatus(t, c, "hot", "pages/b.jsonl", "FAILED")

	versions := func(key string) int {
		out, err := c.ListObjectVersions(ctx, &s3.ListObjectVersionsInput{Bucket: hot, Prefix: aws.String(key)})
		if err != nil {
			t.Fatal(err)
		}
		return len(out.Versions)
	}
	st := runLifecycle(t, ts.URL, 72*time.Hour)
	if st["unreplicated"].(float64) != 2 || st["expiredObjects"].(float64) != 1 || st["expiredNoncurrent"].(float64) != 1 {
		t.Fatalf("while the cold side is down: %v", st)
	}
	if !exists(c, "hot", "pages/a.jsonl") || !exists(c, "hot", "pages/b.jsonl") || exists(c, "hot", "local/c.txt") || versions("pages/a.jsonl") != 1 {
		t.Fatal("lifecycle expired a version not copied yet, or kept one it should not")
	}
	fh.down.Store(false)
	waitStatus(t, c, "hot", "pages/a.jsonl", "COMPLETED")
	waitStatus(t, c, "hot", "pages/b.jsonl", "COMPLETED")
	st = runLifecycle(t, ts.URL, 72*time.Hour)
	if st["unreplicated"].(float64) != 0 || st["expiredObjects"].(float64) != 2 {
		t.Fatalf("once copied: %v", st)
	}
	if exists(c, "hot", "pages/a.jsonl") || exists(c, "hot", "pages/b.jsonl") {
		t.Fatal("copied versions were not expired")
	}
	// The lifecycle's delete markers are not replicated: the cold side keeps all.
	for _, k := range []string{"pages/a.jsonl", "pages/b.jsonl"} {
		if !exists(dc, "cold", k) {
			t.Fatalf("%s is gone from the cold side", k)
		}
	}
}
