// SPDX-License-Identifier: MIT OR Apache-2.0

package s3_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/paps-jp/pinion/internal/server"
)

func runLifecycle(t *testing.T, url string, after time.Duration) map[string]any {
	t.Helper()
	at := time.Now().Add(after).UTC().Format(time.RFC3339)
	var st map[string]any
	if err := rootAdmin(t, url).Admin(context.Background(), http.MethodPost, "/lifecycle/run?at="+at, nil, nil, &st); err != nil {
		t.Fatal(err)
	}
	return st
}

func exists(c *s3.Client, b, k string) bool {
	_, err := c.HeadObject(context.Background(), &s3.HeadObjectInput{Bucket: aws.String(b), Key: aws.String(k)})
	return err == nil
}

func TestLifecycleExpiration(t *testing.T) {
	ts := startServer(t)
	c := awsClient(t, ts.URL)
	ctx := context.Background()
	b := aws.String("lcexp")
	c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: b})
	for _, k := range []string{"tmp/a", "tmp/b", "keep/c"} {
		c.PutObject(ctx, &s3.PutObjectInput{Bucket: b, Key: aws.String(k), Body: strings.NewReader("x")})
	}
	c.PutObject(ctx, &s3.PutObjectInput{Bucket: b, Key: aws.String("tagged/d"), Body: strings.NewReader("x"), Tagging: aws.String("expire=yes")})
	c.PutObject(ctx, &s3.PutObjectInput{Bucket: b, Key: aws.String("tagged/e"), Body: strings.NewReader("x"), Tagging: aws.String("expire=no")})
	up, _ := c.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: b, Key: aws.String("big")})
	_, err := c.PutBucketLifecycleConfiguration(ctx, &s3.PutBucketLifecycleConfigurationInput{Bucket: b,
		LifecycleConfiguration: &types.BucketLifecycleConfiguration{Rules: []types.LifecycleRule{
			{ID: aws.String("tmp"), Status: types.ExpirationStatusEnabled, Filter: &types.LifecycleRuleFilter{Prefix: aws.String("tmp/")},
				Expiration: &types.LifecycleExpiration{Days: aws.Int32(2)}},
			{ID: aws.String("tag"), Status: types.ExpirationStatusEnabled, Filter: &types.LifecycleRuleFilter{Tag: &types.Tag{Key: aws.String("expire"), Value: aws.String("yes")}},
				Expiration: &types.LifecycleExpiration{Days: aws.Int32(1)}},
			{ID: aws.String("mpu"), Status: types.ExpirationStatusEnabled, Filter: &types.LifecycleRuleFilter{Prefix: aws.String("")},
				AbortIncompleteMultipartUpload: &types.AbortIncompleteMultipartUpload{DaysAfterInitiation: aws.Int32(1)}},
		}}})
	if err != nil {
		t.Fatalf("put lifecycle: %v", err)
	}
	got, err := c.GetBucketLifecycleConfiguration(ctx, &s3.GetBucketLifecycleConfigurationInput{Bucket: b})
	if err != nil || len(got.Rules) != 3 {
		t.Fatalf("get lifecycle: %v %+v", err, got)
	}
	// Nothing is due yet.
	runLifecycle(t, ts.URL, 0)
	if !exists(c, "lcexp", "tmp/a") {
		t.Fatal("expired too early")
	}
	st := runLifecycle(t, ts.URL, 72*time.Hour)
	if st["expiredObjects"].(float64) != 3 || st["abortedUploads"].(float64) != 1 {
		t.Fatalf("scan stats: %v", st)
	}
	if exists(c, "lcexp", "tmp/a") || exists(c, "lcexp", "tmp/b") || exists(c, "lcexp", "tagged/d") {
		t.Fatal("due objects were not expired")
	}
	if !exists(c, "lcexp", "keep/c") || !exists(c, "lcexp", "tagged/e") {
		t.Fatal("objects outside the rules were expired")
	}
	if _, err := c.ListParts(ctx, &s3.ListPartsInput{Bucket: b, Key: aws.String("big"), UploadId: up.UploadId}); apiCode(err) != "NoSuchUpload" {
		t.Fatalf("upload not aborted: %v", err)
	}
	if _, err := c.DeleteBucketLifecycle(ctx, &s3.DeleteBucketLifecycleInput{Bucket: b}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.GetBucketLifecycleConfiguration(ctx, &s3.GetBucketLifecycleConfigurationInput{Bucket: b}); apiCode(err) != "NoSuchLifecycleConfiguration" {
		t.Fatalf("after delete: %v", err)
	}
}

func TestTrashDefaultAndNoncurrentExpiry(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	inst, err := server.New(context.Background(), server.Config{Drives: []string{t.TempDir()}, RootUser: testAK, RootPassword: testSK,
		Region: "us-east-1", Log: log, TrashDefaultDays: 7})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(inst.Handler)
	defer ts.Close()
	c := awsClient(t, ts.URL)
	ctx := context.Background()
	b := aws.String("trash")
	c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: b})
	if v, _ := c.GetBucketVersioning(ctx, &s3.GetBucketVersioningInput{Bucket: b}); v.Status != types.BucketVersioningStatusEnabled {
		t.Fatalf("trash default did not enable versioning: %q", v.Status)
	}
	c.PutObject(ctx, &s3.PutObjectInput{Bucket: b, Key: aws.String("doc"), Body: strings.NewReader("v1")})
	c.PutObject(ctx, &s3.PutObjectInput{Bucket: b, Key: aws.String("doc"), Body: strings.NewReader("v2")})
	c.PutObject(ctx, &s3.PutObjectInput{Bucket: b, Key: aws.String("gone"), Body: strings.NewReader("x")})
	c.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: b, Key: aws.String("gone")})
	versions := func() int {
		lv, _ := c.ListObjectVersions(ctx, &s3.ListObjectVersionsInput{Bucket: b})
		return len(lv.Versions) + len(lv.DeleteMarkers)
	}
	if n := versions(); n != 4 { // doc v1+v2, gone + its delete marker
		t.Fatalf("versions before: %d", n)
	}
	runLifecycle(t, ts.URL, 3*24*time.Hour) // inside the 7-day trash window
	if n := versions(); n != 4 {
		t.Fatalf("purged inside the trash window: %d", n)
	}
	st := runLifecycle(t, ts.URL, 9*24*time.Hour)
	if st["expiredNoncurrent"].(float64) != 2 || st["removedDeleteMarkers"].(float64) != 1 {
		t.Fatalf("trash purge stats: %v", st)
	}
	lv, _ := c.ListObjectVersions(ctx, &s3.ListObjectVersionsInput{Bucket: b})
	if len(lv.Versions) != 1 || aws.ToString(lv.Versions[0].Key) != "doc" || len(lv.DeleteMarkers) != 0 {
		t.Fatalf("after purge: %+v", lv)
	}
}

func TestBucketCORS(t *testing.T) {
	ts := startServer(t)
	c := awsClient(t, ts.URL)
	ctx := context.Background()
	b := aws.String("web")
	c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: b})
	preflight := func(origin, method string) *http.Response {
		req, _ := http.NewRequest(http.MethodOptions, ts.URL+"/web/x.txt", nil)
		req.Header.Set("Origin", origin)
		req.Header.Set("Access-Control-Request-Method", method)
		req.Header.Set("Access-Control-Request-Headers", "content-type")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}
	if r := preflight("https://app.example.test", "GET"); r.StatusCode != http.StatusForbidden {
		t.Fatalf("preflight without config: %d", r.StatusCode)
	}
	_, err := c.PutBucketCors(ctx, &s3.PutBucketCorsInput{Bucket: b, CORSConfiguration: &types.CORSConfiguration{CORSRules: []types.CORSRule{{
		AllowedOrigins: []string{"https://*.example.test"}, AllowedMethods: []string{"GET", "PUT"},
		AllowedHeaders: []string{"*"}, ExposeHeaders: []string{"ETag"}, MaxAgeSeconds: aws.Int32(600)}}}})
	if err != nil {
		t.Fatalf("put cors: %v", err)
	}
	r := preflight("https://app.example.test", "PUT")
	if r.StatusCode != 200 || r.Header.Get("Access-Control-Allow-Origin") != "https://app.example.test" || r.Header.Get("Access-Control-Max-Age") != "600" {
		t.Fatalf("allowed preflight: %d %v", r.StatusCode, r.Header)
	}
	if r := preflight("https://evil.test", "GET"); r.StatusCode != http.StatusForbidden {
		t.Fatalf("disallowed origin: %d", r.StatusCode)
	}
	if r := preflight("https://app.example.test", "DELETE"); r.StatusCode != http.StatusForbidden {
		t.Fatalf("disallowed method: %d", r.StatusCode)
	}
	// Actual request: the rule's headers are added.
	c.PutObject(ctx, &s3.PutObjectInput{Bucket: b, Key: aws.String("x.txt"), Body: strings.NewReader("x")})
	ps := s3.NewPresignClient(c)
	pg, _ := ps.PresignGetObject(ctx, &s3.GetObjectInput{Bucket: b, Key: aws.String("x.txt")})
	req, _ := http.NewRequest(http.MethodGet, pg.URL, nil)
	req.Header.Set("Origin", "https://app.example.test")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.Header.Get("Access-Control-Allow-Origin") != "https://app.example.test" || resp.Header.Get("Access-Control-Expose-Headers") != "ETag" {
		t.Fatalf("actual request headers: %v", resp.Header)
	}
	if out, err := c.GetBucketCors(ctx, &s3.GetBucketCorsInput{Bucket: b}); err != nil || len(out.CORSRules) != 1 {
		t.Fatalf("get cors: %v", err)
	}
	c.DeleteBucketCors(ctx, &s3.DeleteBucketCorsInput{Bucket: b})
	if _, err := c.GetBucketCors(ctx, &s3.GetBucketCorsInput{Bucket: b}); apiCode(err) != "NoSuchCORSConfiguration" {
		t.Fatalf("after delete: %v", err)
	}
}
