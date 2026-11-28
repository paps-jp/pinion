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

	"github.com/paps-jp/pinion/internal/auth"
	"github.com/paps-jp/pinion/internal/server"
)

func metricsServer(t *testing.T, authType, token string) *httptest.Server {
	t.Helper()
	inst, err := server.New(context.Background(), server.Config{Drives: []string{t.TempDir()}, RootUser: testAK, RootPassword: testSK,
		Region: "us-east-1", Log: slog.New(slog.NewTextHandler(io.Discard, nil)), MetricsAuth: authType, MetricsToken: token})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(inst.Handler)
	t.Cleanup(ts.Close)
	return ts
}

func scrape(t *testing.T, url string, sign bool, bearer string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url+"/pinion/metrics", nil)
	if sign {
		auth.SignRequest(req, testAK, testSK, "us-east-1", time.Now(), auth.UnsignedPayload)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestMetrics(t *testing.T) {
	ts := metricsServer(t, "", "")
	c := awsClient(t, ts.URL)
	ctx := context.Background()
	c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("met")})
	c.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("met"), Key: aws.String("a"), Body: strings.NewReader("12345")})
	c.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("met"), Key: aws.String("missing")})

	if code, _ := scrape(t, ts.URL, false, ""); code != http.StatusForbidden {
		t.Fatalf("anonymous scrape: %d", code)
	}
	code, body := scrape(t, ts.URL, true, "")
	if code != 200 {
		t.Fatalf("signed scrape: %d %s", code, body)
	}
	for _, want := range []string{
		`pinion_s3_requests_total{api="PutObject",code="200"} 1`,
		`pinion_s3_requests_total{api="GetObject",code="404"} 1`,
		`pinion_s3_request_duration_seconds_bucket{api="PutObject",le="+Inf"} 1`,
		`pinion_bucket_objects{bucket="met"} 1`,
		`pinion_bucket_usage_bytes{bucket="met"} 5`,
		`minio_bucket_usage_object_total{bucket="met"} 1`,
		`pinion_drive_free_bytes{drive=`,
		`pinion_protection_level 0`,
		`# TYPE pinion_s3_request_duration_seconds histogram`,
		`minio_s3_requests_errors_total{api="GetObject"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics missing %q", want)
		}
	}
	// MinIO-compatible path works too.
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/minio/v2/metrics/cluster", nil)
	auth.SignRequest(req, testAK, testSK, "us-east-1", time.Now(), auth.UnsignedPayload)
	resp, _ := http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("/minio/v2/metrics/cluster: %d", resp.StatusCode)
	}

	bt := metricsServer(t, "bearer", "s3cr3t-token")
	if code, _ := scrape(t, bt.URL, false, "wrong"); code != http.StatusForbidden {
		t.Fatalf("wrong bearer: %d", code)
	}
	if code, _ := scrape(t, bt.URL, false, "s3cr3t-token"); code != 200 {
		t.Fatalf("bearer: %d", code)
	}
	pub := metricsServer(t, "public", "")
	if code, _ := scrape(t, pub.URL, false, ""); code != 200 {
		t.Fatalf("public: %d", code)
	}
}
