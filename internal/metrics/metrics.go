// SPDX-License-Identifier: MIT OR Apache-2.0

// Package metrics collects request metrics and renders the Prometheus text
// exposition format (no client library needed).
package metrics

import (
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Buckets are the latency histogram bounds in seconds.
var Buckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}

type hist struct {
	counts []uint64 // per bucket (non-cumulative), plus +Inf at the end
	sum    float64
	n      uint64
}

// S3 holds S3 request metrics.
type S3 struct {
	mu       sync.Mutex
	requests map[[2]string]uint64 // api, status code
	latency  map[string]*hist
	rx, tx   uint64
	started  time.Time
}

// NewS3 creates an empty S3 metric set.
func NewS3() *S3 {
	return &S3{requests: map[[2]string]uint64{}, latency: map[string]*hist{}, started: time.Now()}
}

// Observe records one request.
func (m *S3) Observe(api string, status int, d time.Duration, rx, tx int64) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.requests[[2]string{api, strconv.Itoa(status)}]++
	h := m.latency[api]
	if h == nil {
		h = &hist{counts: make([]uint64, len(Buckets)+1)}
		m.latency[api] = h
	}
	s := d.Seconds()
	i := sort.SearchFloat64s(Buckets, s)
	h.counts[i]++
	h.sum += s
	h.n++
	if rx > 0 {
		m.rx += uint64(rx)
	}
	if tx > 0 {
		m.tx += uint64(tx)
	}
}

// Writer renders metrics in the Prometheus text format.
type Writer struct {
	w    io.Writer
	seen map[string]bool
}

// NewWriter creates a writer.
func NewWriter(w io.Writer) *Writer { return &Writer{w: w, seen: map[string]bool{}} }

func escape(v string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
	return r.Replace(v)
}

func labels(kv ...string) string {
	if len(kv) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteByte('{')
	for i := 0; i+1 < len(kv); i += 2 {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `%s="%s"`, kv[i], escape(kv[i+1]))
	}
	b.WriteByte('}')
	return b.String()
}

func (w *Writer) header(name, typ, help string) {
	if w.seen[name] {
		return
	}
	w.seen[name] = true
	fmt.Fprintf(w.w, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, typ)
}

func num(v float64) string {
	if math.IsInf(v, 1) {
		return "+Inf"
	}
	return strconv.FormatFloat(v, 'g', -1, 64)
}

// Gauge writes one gauge sample.
func (w *Writer) Gauge(name, help string, v float64, kv ...string) {
	w.header(name, "gauge", help)
	fmt.Fprintf(w.w, "%s%s %s\n", name, labels(kv...), num(v))
}

// Counter writes one counter sample.
func (w *Writer) Counter(name, help string, v float64, kv ...string) {
	w.header(name, "counter", help)
	fmt.Fprintf(w.w, "%s%s %s\n", name, labels(kv...), num(v))
}

// Write renders the S3 metrics, with MinIO-compatible aliases for the most
// common dashboard series.
func (m *S3) Write(w *Writer) {
	m.mu.Lock()
	defer m.mu.Unlock()
	keys := make([][2]string, 0, len(m.requests))
	for k := range m.requests {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i][0] != keys[j][0] {
			return keys[i][0] < keys[j][0]
		}
		return keys[i][1] < keys[j][1]
	})
	perAPI := map[string]uint64{}
	errs := map[string]uint64{}
	for _, k := range keys {
		n := m.requests[k]
		w.Counter("pinion_s3_requests_total", "S3 requests by API and HTTP status.", float64(n), "api", k[0], "code", k[1])
		perAPI[k[0]] += n
		if k[1] >= "400" {
			errs[k[0]] += n
		}
	}
	apis := make([]string, 0, len(m.latency))
	for a := range m.latency {
		apis = append(apis, a)
	}
	sort.Strings(apis)
	for _, a := range apis {
		h := m.latency[a]
		w.header("pinion_s3_request_duration_seconds", "histogram", "S3 request latency.")
		cum := uint64(0)
		for i, b := range Buckets {
			cum += h.counts[i]
			fmt.Fprintf(w.w, "pinion_s3_request_duration_seconds_bucket%s %d\n", labels("api", a, "le", num(b)), cum)
		}
		cum += h.counts[len(Buckets)]
		fmt.Fprintf(w.w, "pinion_s3_request_duration_seconds_bucket%s %d\n", labels("api", a, "le", "+Inf"), cum)
		fmt.Fprintf(w.w, "pinion_s3_request_duration_seconds_sum%s %s\n", labels("api", a), num(h.sum))
		fmt.Fprintf(w.w, "pinion_s3_request_duration_seconds_count%s %d\n", labels("api", a), h.n)
	}
	w.Counter("pinion_s3_received_bytes_total", "Bytes received in S3 request bodies.", float64(m.rx))
	w.Counter("pinion_s3_sent_bytes_total", "Bytes sent in S3 responses.", float64(m.tx))
	w.Gauge("pinion_uptime_seconds", "Seconds since the server started.", time.Since(m.started).Seconds())
	// MinIO-compatible names (subset) so existing dashboards keep working.
	for _, a := range apis {
		w.Counter("minio_s3_requests_total", "Total S3 requests (MinIO-compatible name).", float64(perAPI[a]), "api", a)
	}
	for _, a := range apis {
		if errs[a] > 0 {
			w.Counter("minio_s3_requests_errors_total", "S3 requests that failed (MinIO-compatible name).", float64(errs[a]), "api", a)
		}
	}
	w.Counter("minio_s3_traffic_received_bytes", "Bytes received (MinIO-compatible name).", float64(m.rx))
	w.Counter("minio_s3_traffic_sent_bytes", "Bytes sent (MinIO-compatible name).", float64(m.tx))
}
