// SPDX-License-Identifier: MIT OR Apache-2.0

package s3_test

import (
	"context"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/paps-jp/pinion/internal/otel"
	"github.com/paps-jp/pinion/internal/proto"
	"github.com/paps-jp/pinion/internal/server"
)

type collector struct {
	mu   sync.Mutex
	got  map[string][][]byte
	ctyp string
}

func (c *collector) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	c.mu.Lock()
	c.got[r.URL.Path] = append(c.got[r.URL.Path], b)
	c.ctyp = r.Header.Get("Content-Type")
	c.mu.Unlock()
	w.WriteHeader(http.StatusOK)
}

// strings returns every length-delimited field that decodes as text,
// recursively: enough to find names and attribute values.
func protoStrings(b []byte, out *[]string, raw *[][]byte) {
	proto.Decode(b, func(f proto.Field) error {
		if f.Type == proto.Bytes {
			*raw = append(*raw, f.B)
			*out = append(*out, string(f.B))
			protoStrings(f.B, out, raw)
		}
		return nil
	})
}

func TestOpenTelemetryExport(t *testing.T) {
	col := &collector{got: map[string][][]byte{}}
	cs := httptest.NewServer(col)
	defer cs.Close()
	env := map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": cs.URL, "OTEL_SERVICE_NAME": "pinion-test",
		"OTEL_EXPORTER_OTLP_HEADERS": "x-api-key=secret"}
	cfg, ok := otel.FromEnv(func(k string) string { return env[k] }, "test")
	if !ok {
		t.Fatal("no export configured")
	}
	tel := otel.New(cfg, nil)
	inst, err := server.New(context.Background(), server.Config{Drives: []string{t.TempDir()}, RootUser: testAK, RootPassword: testSK,
		Region: "us-east-1", Telemetry: tel, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(inst.Handler)
	defer ts.Close()
	c := awsClient(t, ts.URL)
	ctx := context.Background()
	c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("traced")})
	traceID := "4bf92f3577b34da6a3ce929d0e0e4736"
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/traced?list-type=2", nil)
	req.Header.Set("Traceparent", "00-"+traceID+"-00f067aa0ba902b7-01")
	resp, err := http.DefaultClient.Do(req) // anonymous: AccessDenied, still traced
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	tel.Flush(ctx)
	tel.ExportMetricsNow(ctx)

	col.mu.Lock()
	defer col.mu.Unlock()
	if col.ctyp != "application/x-protobuf" {
		t.Fatalf("content type %q", col.ctyp)
	}
	var texts []string
	var raws [][]byte
	for _, b := range col.got["/v1/traces"] {
		protoStrings(b, &texts, &raws)
	}
	joined := strings.Join(texts, "|")
	if !strings.Contains(joined, "S3 CreateBucket") || !strings.Contains(joined, "S3 ListBucket") || !strings.Contains(joined, "pinion-test") {
		t.Fatalf("spans: %q", joined)
	}
	found := false
	for _, r := range raws {
		if hex.EncodeToString(r) == traceID {
			found = true
		}
	}
	if !found {
		t.Fatal("the incoming traceparent was not continued")
	}
	texts, raws = nil, nil
	for _, b := range col.got["/v1/logs"] {
		protoStrings(b, &texts, &raws)
	}
	if j := strings.Join(texts, "|"); !strings.Contains(j, "pinion.s3.request") || !strings.Contains(j, "traced") {
		t.Fatalf("audit logs: %q", j)
	}
	texts = nil
	for _, b := range col.got["/v1/metrics"] {
		protoStrings(b, &texts, &raws)
	}
	if j := strings.Join(texts, "|"); !strings.Contains(j, "pinion_s3_requests_total") || !strings.Contains(j, "pinion_buckets") {
		t.Fatalf("metrics: %q", j)
	}
}
