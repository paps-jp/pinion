// SPDX-License-Identifier: MIT OR Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const putSummary = `
Report: PUT. Concurrency: 20. Ran: 2s
 * Average: 9.05 MiB/s, 2317.18 obj/s
 * Reqs: Avg: 9.0ms, 50%: 7.8ms, 90%: 12.7ms, 99%: 31.7ms, Fastest: 2.8ms, Slowest: 69.3ms, StdDev: 5.2ms

Throughput, split into 2 x 1s:
 * Fastest: 9.7MiB/s, 2477.79 obj/s
`

const mixedSummary = `
Report: DELETE. Concurrency: 20. Ran: 29s
 * Average: 47.10 obj/s
 * Reqs: Avg: 1.2ms, 50%: 900µs, 90%: 2.0ms, 99%: 4.0ms, Fastest: 0.2ms, Slowest: 9.0ms, StdDev: 0.9ms

Report: GET. Concurrency: 20. Ran: 29s
 * Average: 88.20 MiB/s, 1411.20 obj/s
 * Reqs: Avg: 1.1ms, 50%: 800µs, 90%: 2.0ms, 99%: 1.2s, Fastest: 0.2ms, Slowest: 28.8ms, StdDev: 0.9ms

Report: Total. Concurrency: 20. Ran: 29s
 * Average: 120.40 MiB/s, 3200.50 obj/s
`

func TestParse(t *testing.T) {
	r, ok := parse(strings.NewReader(putSummary), "put")
	if !ok || r.MiBs != 9.05 || r.Objs != 2317.18 || r.P50 != 7.8 || r.P99 != 31.7 {
		t.Errorf("put: %+v %v", r, ok)
	}
	r, ok = parse(strings.NewReader(mixedSummary), "mixed")
	if !ok || r.Objs != 3200.50 || r.MiBs != 120.40 {
		t.Errorf("mixed takes the Total report: %+v %v", r, ok)
	}
	r, ok = parse(strings.NewReader(mixedSummary), "delete")
	if !ok || r.Objs != 47.10 || r.MiBs != 0 || r.P50 != 0.9 {
		t.Errorf("a report without MiB/s: %+v %v", r, ok)
	}
	if _, ok := parse(strings.NewReader("warp: error\n"), "put"); ok {
		t.Error("a failed run has no result")
	}
}

func TestReport(t *testing.T) {
	dir := t.TempDir()
	write := func(path, s string) {
		p := filepath.Join(dir, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put := func(objs string) string { return strings.Replace(putSummary, "2317.18", objs, 1) }
	write("env.txt", "drives: 1  rounds: 3\n")
	write("versions.txt", "pinion: v1\nrustfs: rustfs/rustfs:1.0.7\n")
	for i, v := range []string{"100", "300", "200"} {
		write("pinion/r"+string(rune('1'+i))+"/put-4KiB.txt", put(v))
	}
	write("rustfs/r1/put-4KiB.txt", put("250"))
	write("pinion-base/r1/put-4KiB.txt", put("150"))
	write("garage/r1/put-4KiB.txt", put("50"))
	write("rustfs/r1/get-16MiB.txt", strings.Replace(putSummary, "PUT", "GET", 1))

	var b strings.Builder
	if err := report(&b, dir); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{
		"- drives: 1  rounds: 3",
		"- rustfs: rustfs/rustfs:1.0.7",
		"| Workload | pinion | pinion-base | garage | rustfs |", // Pinion first, then by name
		"| put-4KiB | 200 obj/s (7.80 / 31.7) | 150 obj/s (7.80 / 31.7) | 50.0 obj/s (7.80 / 31.7) | **250 obj/s** (7.80 / 31.7) |", // median of 100, 300, 200
		"| get-16MiB | — | — | — | **9.05 MiB/s** (7.80 / 31.7) |",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("report lacks %q:\n%s", want, out)
		}
	}
	if strings.Index(out, "put-4KiB") > strings.Index(out, "get-16MiB") {
		t.Errorf("PUT rows come first:\n%s", out)
	}
}
