// SPDX-License-Identifier: MIT OR Apache-2.0

// Package otel exports OpenTelemetry traces, metrics and logs over OTLP/HTTP
// (protobuf), written from the OpenTelemetry protocol specification with
// the standard library only. It is configured with the standard
// environment variables:
//
//	OTEL_EXPORTER_OTLP_ENDPOINT          base URL, e.g. http://collector:4318
//	OTEL_EXPORTER_OTLP_{TRACES,METRICS,LOGS}_ENDPOINT   full URLs (override)
//	OTEL_EXPORTER_OTLP_HEADERS           k=v,k2=v2 (e.g. authentication)
//	OTEL_SERVICE_NAME                    default "pinion"
//	OTEL_RESOURCE_ATTRIBUTES             k=v,k2=v2
//	OTEL_{TRACES,METRICS,LOGS}_EXPORTER  otlp (default) or none
//	OTEL_TRACES_SAMPLER                  always_on, always_off, traceidratio,
//	                                     parentbased_* (default parentbased_always_on)
//	OTEL_TRACES_SAMPLER_ARG              ratio for traceidratio
//	OTEL_METRIC_EXPORT_INTERVAL          milliseconds (default 60000)
//
// Trace context is propagated with the W3C traceparent header.
package otel

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/paps-jp/pinion/internal/proto"
)

// Config is the exporter configuration.
type Config struct {
	TracesURL, MetricsURL, LogsURL string
	Headers                        map[string]string
	Resource                       map[string]string
	Sampler                        string
	Ratio                          float64
	MetricInterval                 time.Duration
}

// FromEnv reads the configuration; ok is false when nothing is exported.
func FromEnv(getenv func(string) string, version string) (Config, bool) {
	c := Config{Headers: map[string]string{}, Resource: map[string]string{"service.name": "pinion", "service.version": version}}
	base := strings.TrimRight(getenv("OTEL_EXPORTER_OTLP_ENDPOINT"), "/")
	pick := func(signal, path string) string {
		if strings.EqualFold(getenv("OTEL_"+signal+"_EXPORTER"), "none") {
			return ""
		}
		if v := getenv("OTEL_EXPORTER_OTLP_" + signal + "_ENDPOINT"); v != "" {
			return v
		}
		if base != "" {
			return base + path
		}
		return ""
	}
	c.TracesURL = pick("TRACES", "/v1/traces")
	c.MetricsURL = pick("METRICS", "/v1/metrics")
	c.LogsURL = pick("LOGS", "/v1/logs")
	for k, v := range parseList(getenv("OTEL_EXPORTER_OTLP_HEADERS")) {
		c.Headers[k] = v
	}
	for k, v := range parseList(getenv("OTEL_RESOURCE_ATTRIBUTES")) {
		c.Resource[k] = v
	}
	if v := getenv("OTEL_SERVICE_NAME"); v != "" {
		c.Resource["service.name"] = v
	}
	c.Sampler = strings.ToLower(getenv("OTEL_TRACES_SAMPLER"))
	if c.Sampler == "" {
		c.Sampler = "parentbased_always_on"
	}
	c.Ratio = 1
	if v, err := strconv.ParseFloat(getenv("OTEL_TRACES_SAMPLER_ARG"), 64); err == nil && v >= 0 && v <= 1 {
		c.Ratio = v
	}
	c.MetricInterval = time.Minute
	if v, err := strconv.Atoi(getenv("OTEL_METRIC_EXPORT_INTERVAL")); err == nil && v > 0 {
		c.MetricInterval = time.Duration(v) * time.Millisecond
	}
	return c, c.TracesURL != "" || c.MetricsURL != "" || c.LogsURL != ""
}

func parseList(s string) map[string]string {
	out := map[string]string{}
	for _, kv := range strings.Split(s, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(kv), "=")
		if ok && k != "" {
			if dv, err := url.QueryUnescape(v); err == nil {
				v = dv
			}
			out[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return out
}

// ---------------------------------------------------------------- spans

// Span kinds (OTLP enum values).
const (
	KindInternal = 1
	KindServer   = 2
	KindClient   = 3
)

// Span is one traced operation.
type Span struct {
	t       *Telemetry
	TraceID [16]byte
	SpanID  [8]byte
	Parent  [8]byte
	Name    string
	Kind    int
	Start   time.Time
	end     time.Time
	attrs   []attr
	errMsg  string
	sampled bool
	ended   bool
	mu      sync.Mutex
}

type attr struct {
	k string
	v any
}

// SetAttr records an attribute (string, bool, int, int64 or float64).
func (s *Span) SetAttr(k string, v any) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.attrs = append(s.attrs, attr{k, v})
	s.mu.Unlock()
}

// SetError marks the span as failed.
func (s *Span) SetError(msg string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.errMsg = msg
	s.mu.Unlock()
}

// End finishes the span and queues it for export.
func (s *Span) End() {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return
	}
	s.ended = true
	s.end = time.Now()
	s.mu.Unlock()
	if s.sampled && s.t != nil {
		s.t.enqueueSpan(s)
	}
}

// TraceParent returns the W3C traceparent header value of the span.
func (s *Span) TraceParent() string {
	flags := "00"
	if s.sampled {
		flags = "01"
	}
	return "00-" + hex.EncodeToString(s.TraceID[:]) + "-" + hex.EncodeToString(s.SpanID[:]) + "-" + flags
}

// IDs returns the hex trace and span IDs (for logs).
func (s *Span) IDs() (string, string) {
	if s == nil {
		return "", ""
	}
	return hex.EncodeToString(s.TraceID[:]), hex.EncodeToString(s.SpanID[:])
}

type spanKey struct{}

// ContextWithSpan stores a span in ctx.
func ContextWithSpan(ctx context.Context, s *Span) context.Context {
	if s == nil {
		return ctx
	}
	return context.WithValue(ctx, spanKey{}, s)
}

// SpanFromContext returns the span of ctx (nil if none).
func SpanFromContext(ctx context.Context) *Span {
	s, _ := ctx.Value(spanKey{}).(*Span)
	return s
}

// ParseTraceParent parses a W3C traceparent header.
func ParseTraceParent(v string) (trace [16]byte, parent [8]byte, sampled, ok bool) {
	f := strings.Split(strings.TrimSpace(v), "-")
	if len(f) < 4 || len(f[0]) != 2 || f[0] == "ff" || len(f[1]) != 32 || len(f[2]) != 16 || len(f[3]) != 2 {
		return
	}
	tb, err1 := hex.DecodeString(f[1])
	pb, err2 := hex.DecodeString(f[2])
	fl, err3 := hex.DecodeString(f[3])
	if err1 != nil || err2 != nil || err3 != nil {
		return
	}
	copy(trace[:], tb)
	copy(parent[:], pb)
	if trace == ([16]byte{}) || parent == ([8]byte{}) {
		return
	}
	return trace, parent, fl[0]&1 == 1, true
}

// ---------------------------------------------------------------- telemetry

// Telemetry creates spans and exports telemetry. A nil *Telemetry is valid
// and does nothing.
type Telemetry struct {
	cfg  Config
	hc   *http.Client
	log  *slog.Logger
	mu   sync.Mutex
	span []*Span
	logs []logRecord
	wake chan struct{}
	// Metrics returns Prometheus text to export as OTLP metrics.
	Metrics func(ctx context.Context) []byte

	errOnce sync.Map
}

// New returns a Telemetry (nil when no endpoint is configured).
func New(cfg Config, log *slog.Logger) *Telemetry {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Telemetry{cfg: cfg, hc: &http.Client{Timeout: 10 * time.Second}, log: log, wake: make(chan struct{}, 1)}
}

func randBytes(b []byte) { rand.Read(b) }

func (t *Telemetry) sample(trace [16]byte, parentSampled, hasParent bool) bool {
	s := t.cfg.Sampler
	if strings.HasPrefix(s, "parentbased_") {
		if hasParent {
			return parentSampled
		}
		s = strings.TrimPrefix(s, "parentbased_")
	}
	switch s {
	case "always_off":
		return false
	case "traceidratio":
		// Deterministic on the trace ID, as the specification recommends.
		return float64(binary.BigEndian.Uint64(trace[8:])>>1)/float64(uint64(1)<<63) < t.cfg.Ratio
	}
	return true
}

// Start begins a span; the parent comes from ctx or, for server spans, from
// the traceparent header of r (which may be nil).
func (t *Telemetry) Start(ctx context.Context, name string, kind int, r *http.Request) *Span {
	if t == nil || t.cfg.TracesURL == "" && t.cfg.LogsURL == "" {
		return nil
	}
	s := &Span{t: t, Name: name, Kind: kind, Start: time.Now()}
	randBytes(s.SpanID[:])
	parentSampled, hasParent := false, false
	if p := SpanFromContext(ctx); p != nil {
		s.TraceID, s.Parent, parentSampled, hasParent = p.TraceID, p.SpanID, p.sampled, true
	} else if r != nil {
		if tr, par, smp, ok := ParseTraceParent(r.Header.Get("Traceparent")); ok {
			s.TraceID, s.Parent, parentSampled, hasParent = tr, par, smp, true
		}
	}
	if !hasParent {
		randBytes(s.TraceID[:])
	}
	s.sampled = t.cfg.TracesURL != "" && t.sample(s.TraceID, parentSampled, hasParent)
	return s
}

func (t *Telemetry) enqueueSpan(s *Span) {
	t.mu.Lock()
	if len(t.span) < 10000 {
		t.span = append(t.span, s)
	}
	full := len(t.span) >= 256
	t.mu.Unlock()
	if full {
		t.kick()
	}
}

func (t *Telemetry) kick() {
	select {
	case t.wake <- struct{}{}:
	default:
	}
}

// Run exports until ctx is done (and flushes once more).
func (t *Telemetry) Run(ctx context.Context) {
	if t == nil {
		return
	}
	flush := time.NewTicker(2 * time.Second)
	defer flush.Stop()
	var metricTick <-chan time.Time
	if t.cfg.MetricsURL != "" && t.Metrics != nil {
		mt := time.NewTicker(t.cfg.MetricInterval)
		defer mt.Stop()
		metricTick = mt.C
	}
	for {
		select {
		case <-ctx.Done():
			fctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			t.Flush(fctx)
			cancel()
			return
		case <-flush.C:
			t.Flush(ctx)
		case <-t.wake:
			t.Flush(ctx)
		case <-metricTick:
			t.exportMetrics(ctx)
		}
	}
}

// Flush exports queued spans and logs now.
func (t *Telemetry) Flush(ctx context.Context) {
	if t == nil {
		return
	}
	t.mu.Lock()
	spans, logs := t.span, t.logs
	t.span, t.logs = nil, nil
	t.mu.Unlock()
	if len(spans) > 0 && t.cfg.TracesURL != "" {
		t.post(ctx, t.cfg.TracesURL, t.encodeTraces(spans))
	}
	if len(logs) > 0 && t.cfg.LogsURL != "" {
		t.post(ctx, t.cfg.LogsURL, t.encodeLogs(logs))
	}
}

// ExportMetricsNow exports the metrics once (tests and shutdown).
func (t *Telemetry) ExportMetricsNow(ctx context.Context) { t.exportMetrics(ctx) }

func (t *Telemetry) post(ctx context.Context, u string, body []byte) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/x-protobuf")
	for k, v := range t.cfg.Headers {
		req.Header.Set(k, v)
	}
	resp, err := t.hc.Do(req)
	if err == nil {
		resp.Body.Close()
		if resp.StatusCode >= 300 {
			err = fmt.Errorf("HTTP %d", resp.StatusCode)
		}
	}
	if err != nil {
		if _, seen := t.errOnce.LoadOrStore(u, true); !seen {
			t.log.Warn("OpenTelemetry export failed (dropping data; further errors for this endpoint are not logged)", "url", u, "err", err)
		}
		return
	}
	t.errOnce.Delete(u)
}

// ---------------------------------------------------------------- encoding

func encodeAny(e *proto.Encoder, v any) {
	switch x := v.(type) {
	case string:
		e.String(1, x)
	case bool:
		v := uint64(0)
		if x {
			v = 1
		}
		e.Uint64Always(2, v)
	case int:
		e.Uint64Always(3, uint64(int64(x)))
	case int64:
		e.Uint64Always(3, uint64(x))
	case float64:
		e.Double(4, x)
	default:
		e.String(1, fmt.Sprint(x))
	}
}

func encodeKV(e *proto.Encoder, num int, k string, v any) {
	e.Message(num, func(kv *proto.Encoder) {
		kv.String(1, k)
		kv.Message(2, func(av *proto.Encoder) { encodeAny(av, v) })
	})
}

func (t *Telemetry) encodeResource(e *proto.Encoder) {
	e.Message(1, func(r *proto.Encoder) {
		for k, v := range t.cfg.Resource {
			encodeKV(r, 1, k, v)
		}
	})
}

func encodeScope(e *proto.Encoder) {
	e.Message(1, func(s *proto.Encoder) {
		s.String(1, "github.com/paps-jp/pinion")
	})
}

func (t *Telemetry) encodeTraces(spans []*Span) []byte {
	e := proto.NewEncoder(512 * len(spans))
	e.Message(1, func(rs *proto.Encoder) { // ResourceSpans
		t.encodeResource(rs)
		rs.Message(2, func(ss *proto.Encoder) { // ScopeSpans
			encodeScope(ss)
			for _, s := range spans {
				ss.Message(2, func(sp *proto.Encoder) {
					sp.BytesField(1, s.TraceID[:])
					sp.BytesField(2, s.SpanID[:])
					if s.Parent != ([8]byte{}) {
						sp.BytesField(4, s.Parent[:])
					}
					sp.String(5, s.Name)
					sp.Uint64(6, uint64(s.Kind))
					sp.Fixed64(7, uint64(s.Start.UnixNano()))
					sp.Fixed64(8, uint64(s.end.UnixNano()))
					s.mu.Lock()
					for _, a := range s.attrs {
						encodeKV(sp, 9, a.k, a.v)
					}
					msg := s.errMsg
					s.mu.Unlock()
					sp.Message(15, func(st *proto.Encoder) {
						if msg != "" {
							st.String(2, msg)
							st.Uint64(3, 2) // STATUS_CODE_ERROR
						} else {
							st.Uint64(3, 1) // STATUS_CODE_OK
						}
					})
				})
			}
		})
	})
	return e.Bytes()
}
