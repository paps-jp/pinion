// SPDX-License-Identifier: MIT OR Apache-2.0

package otel

import (
	"bufio"
	"bytes"
	"context"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/paps-jp/pinion/internal/proto"
)

// ---------------------------------------------------------------- logs

type logRecord struct {
	time     time.Time
	severity int // OTLP SeverityNumber (9 = INFO, 13 = WARN, 17 = ERROR)
	body     string
	attrs    []attr
	trace    [16]byte
	span     [8]byte
}

// Severity numbers.
const (
	SeverityInfo  = 9
	SeverityWarn  = 13
	SeverityError = 17
)

// Log queues a log record (the audit log of S3 requests); the span, when
// given, links the record to its trace.
func (t *Telemetry) Log(severity int, body string, span *Span, kv ...any) {
	if t == nil || t.cfg.LogsURL == "" {
		return
	}
	r := logRecord{time: time.Now(), severity: severity, body: body}
	for i := 0; i+1 < len(kv); i += 2 {
		if k, ok := kv[i].(string); ok {
			r.attrs = append(r.attrs, attr{k, kv[i+1]})
		}
	}
	if span != nil {
		r.trace, r.span = span.TraceID, span.SpanID
	}
	t.mu.Lock()
	if len(t.logs) < 10000 {
		t.logs = append(t.logs, r)
	}
	full := len(t.logs) >= 256
	t.mu.Unlock()
	if full {
		t.kick()
	}
}

func severityText(n int) string {
	switch {
	case n >= SeverityError:
		return "ERROR"
	case n >= SeverityWarn:
		return "WARN"
	}
	return "INFO"
}

func (t *Telemetry) encodeLogs(logs []logRecord) []byte {
	e := proto.NewEncoder(256 * len(logs))
	e.Message(1, func(rl *proto.Encoder) { // ResourceLogs
		t.encodeResource(rl)
		rl.Message(2, func(sl *proto.Encoder) { // ScopeLogs
			encodeScope(sl)
			for _, r := range logs {
				sl.Message(2, func(lr *proto.Encoder) {
					lr.Fixed64(1, uint64(r.time.UnixNano()))
					lr.Uint64(2, uint64(r.severity))
					lr.String(3, severityText(r.severity))
					lr.Message(5, func(b *proto.Encoder) { b.String(1, r.body) })
					for _, a := range r.attrs {
						encodeKV(lr, 6, a.k, a.v)
					}
					if r.trace != ([16]byte{}) {
						lr.BytesField(9, r.trace[:])
						lr.BytesField(10, r.span[:])
					}
					lr.Fixed64(11, uint64(r.time.UnixNano()))
				})
			}
		})
	})
	return e.Bytes()
}

// ---------------------------------------------------------------- metrics

type sample struct {
	labels map[string]string
	value  float64
}

type family struct {
	name, help, typ string
	samples         []sample
}

// parsePrometheus reads the Prometheus text format (as rendered by
// internal/metrics). Histogram series are exported as their _sum and
// _count counters.
func parsePrometheus(text []byte) []*family {
	var out []*family
	byName := map[string]*family{}
	get := func(name string) *family {
		f, ok := byName[name]
		if !ok {
			f = &family{name: name, typ: "gauge"}
			byName[name] = f
			out = append(out, f)
		}
		return f
	}
	types := map[string]string{}
	helps := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(text))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "# HELP ") {
			name, help, _ := strings.Cut(strings.TrimPrefix(line, "# HELP "), " ")
			helps[name] = help
			continue
		}
		if strings.HasPrefix(line, "# TYPE ") {
			name, typ, _ := strings.Cut(strings.TrimPrefix(line, "# TYPE "), " ")
			types[name] = typ
			continue
		}
		if line == "" || line[0] == '#' {
			continue
		}
		nameLabels, val, ok := cutLast(line, ' ')
		if !ok {
			continue
		}
		v, err := strconv.ParseFloat(val, 64)
		if err != nil || math.IsNaN(v) {
			continue
		}
		name, labels := nameLabels, map[string]string{}
		if i := strings.IndexByte(nameLabels, '{'); i >= 0 {
			name = nameLabels[:i]
			labels = parseLabels(strings.TrimSuffix(nameLabels[i+1:], "}"))
		}
		base, typ := name, types[name]
		if strings.HasSuffix(name, "_bucket") && types[strings.TrimSuffix(name, "_bucket")] == "histogram" {
			continue
		}
		for _, suf := range []string{"_sum", "_count"} {
			if b := strings.TrimSuffix(name, suf); b != name && types[b] == "histogram" {
				base, typ = name, "counter"
			}
		}
		f := get(base)
		if typ != "" {
			f.typ = typ
		}
		f.help = helps[strings.TrimSuffix(strings.TrimSuffix(base, "_sum"), "_count")]
		f.samples = append(f.samples, sample{labels: labels, value: v})
	}
	return out
}

func cutLast(s string, sep byte) (string, string, bool) {
	i := strings.LastIndexByte(s, sep)
	if i < 0 {
		return "", "", false
	}
	return s[:i], s[i+1:], true
}

func parseLabels(s string) map[string]string {
	out := map[string]string{}
	for len(s) > 0 {
		k, rest, ok := strings.Cut(s, `="`)
		if !ok {
			break
		}
		var v strings.Builder
		i := 0
		for ; i < len(rest); i++ {
			c := rest[i]
			if c == '\\' && i+1 < len(rest) {
				i++
				switch rest[i] {
				case 'n':
					v.WriteByte('\n')
				default:
					v.WriteByte(rest[i])
				}
				continue
			}
			if c == '"' {
				break
			}
			v.WriteByte(c)
		}
		out[strings.TrimLeft(k, ",")] = v.String()
		s = strings.TrimPrefix(rest[min(i+1, len(rest)):], ",")
	}
	return out
}

var processStart = time.Now()

func (t *Telemetry) exportMetrics(ctx context.Context) {
	if t == nil || t.cfg.MetricsURL == "" || t.Metrics == nil {
		return
	}
	fams := parsePrometheus(t.Metrics(ctx))
	if len(fams) == 0 {
		return
	}
	now := uint64(time.Now().UnixNano())
	start := uint64(processStart.UnixNano())
	e := proto.NewEncoder(4096)
	e.Message(1, func(rm *proto.Encoder) { // ResourceMetrics
		t.encodeResource(rm)
		rm.Message(2, func(sm *proto.Encoder) { // ScopeMetrics
			encodeScope(sm)
			for _, f := range fams {
				sm.Message(2, func(m *proto.Encoder) {
					m.String(1, f.name)
					m.String(2, f.help)
					points := func(dp *proto.Encoder) {
						for _, s := range f.samples {
							dp.Message(1, func(p *proto.Encoder) {
								p.Fixed64(2, start)
								p.Fixed64(3, now)
								p.Fixed64(4, math.Float64bits(s.value)) // as_double
								for k, v := range s.labels {
									encodeKV(p, 7, k, v)
								}
							})
						}
					}
					if f.typ == "counter" {
						m.Message(7, func(sum *proto.Encoder) {
							points(sum)
							sum.Uint64(2, 2) // AGGREGATION_TEMPORALITY_CUMULATIVE
							sum.Bool(3, true)
						})
					} else {
						m.Message(5, points)
					}
				})
			}
		})
	})
	t.post(ctx, t.cfg.MetricsURL, e.Bytes())
}
