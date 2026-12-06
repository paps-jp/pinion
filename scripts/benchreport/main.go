// SPDX-License-Identifier: MIT OR Apache-2.0

// Command benchreport turns the warp summaries that scripts/bench-compare.sh
// writes (DIR/<target>/r<round>/<op>-<size>.txt) into a Markdown table: one
// row per workload, one column per target, the median over the rounds, the
// best of each row in bold.
//
//	go run ./scripts/benchreport bench-results/compare-20261206-090000
package main

import (
	"bufio"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// result is one warp run of one workload.
type result struct {
	MiBs, Objs float64 // average throughput
	P50, P99   float64 // request latency in milliseconds; 0 when warp gave none
}

var (
	reReport  = regexp.MustCompile(`^Report: (\w+)\.`)
	reAverage = regexp.MustCompile(`^\s*\* Average: (?:([\d.]+) MiB/s, )?([\d.]+) obj/s`)
	reReqs    = regexp.MustCompile(`^\s*\* Reqs: .*?50%: ([\d.]+)(µs|ms|s), .*?99%: ([\d.]+)(µs|ms|s)`)
)

// parse reads a warp summary. For a mixed workload, whose summary has one
// report per operation, it keeps the Total report (or the first one).
func parse(r io.Reader, op string) (result, bool) {
	want := strings.ToUpper(op)
	if want == "MIXED" {
		want = "Total"
	}
	type report struct {
		op string
		r  result
	}
	var reports []report
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := sc.Text()
		if m := reReport.FindStringSubmatch(line); m != nil {
			reports = append(reports, report{op: m[1]})
			continue
		}
		if len(reports) > 0 {
			fill(&reports[len(reports)-1].r, line)
		}
	}
	for _, rp := range reports {
		if rp.op == want {
			return rp.r, true
		}
	}
	if len(reports) > 0 {
		return reports[0].r, true
	}
	return result{}, false
}

func fill(r *result, line string) {
	if m := reAverage.FindStringSubmatch(line); m != nil && r.MiBs == 0 && r.Objs == 0 {
		r.MiBs, _ = strconv.ParseFloat(m[1], 64)
		r.Objs, _ = strconv.ParseFloat(m[2], 64)
	}
	if m := reReqs.FindStringSubmatch(line); m != nil && r.P50 == 0 {
		r.P50 = ms(m[1], m[2])
		r.P99 = ms(m[3], m[4])
	}
}

func ms(v, unit string) float64 {
	f, _ := strconv.ParseFloat(v, 64)
	switch unit {
	case "µs":
		return f / 1000
	case "s":
		return f * 1000
	}
	return f
}

func main() {
	log.SetFlags(0)
	if len(os.Args) != 2 {
		log.Fatal("usage: benchreport DIR")
	}
	if err := report(os.Stdout, os.Args[1]); err != nil {
		log.Fatal(err)
	}
}

// workload is "op-size" as in the file names, e.g. put-4KiB.
type workload struct{ op, size string }

func (w workload) name() string { return w.op + "-" + w.size }

var opOrder = []string{"put", "get", "stat", "list", "mixed", "delete"}

func sizeBytes(s string) float64 {
	for suf, mul := range map[string]float64{"KiB": 1 << 10, "MiB": 1 << 20, "GiB": 1 << 30} {
		if strings.HasSuffix(s, suf) {
			f, _ := strconv.ParseFloat(strings.TrimSuffix(s, suf), 64)
			return f * mul
		}
	}
	f, _ := strconv.ParseFloat(s, 64)
	return f
}

func report(w io.Writer, dir string) error {
	targets, err := targetDirs(dir)
	if err != nil {
		return err
	}
	if len(targets) == 0 {
		return fmt.Errorf("%s: no results", dir)
	}
	// results[workload][target] = one result per round
	results := map[workload]map[string][]result{}
	for _, t := range targets {
		files, _ := filepath.Glob(filepath.Join(dir, t, "r*", "*.txt"))
		for _, f := range files {
			base := strings.TrimSuffix(filepath.Base(f), ".txt")
			op, size, ok := strings.Cut(base, "-")
			if !ok || !slices.Contains(opOrder, op) {
				continue
			}
			fh, err := os.Open(f)
			if err != nil {
				return err
			}
			r, ok := parse(fh, op)
			fh.Close()
			if !ok {
				continue
			}
			wl := workload{op, size}
			if results[wl] == nil {
				results[wl] = map[string][]result{}
			}
			results[wl][t] = append(results[wl][t], r)
		}
	}
	var wls []workload
	for wl := range results {
		wls = append(wls, wl)
	}
	sort.Slice(wls, func(i, j int) bool {
		a, b := wls[i], wls[j]
		if a.op != b.op {
			return slices.Index(opOrder, a.op) < slices.Index(opOrder, b.op)
		}
		return sizeBytes(a.size) < sizeBytes(b.size)
	})

	fmt.Fprintln(w, "# warp comparison")
	fmt.Fprintln(w)
	for _, name := range []string{"env.txt", "versions.txt"} {
		if raw, err := os.ReadFile(filepath.Join(dir, name)); err == nil {
			for _, l := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
				fmt.Fprintf(w, "- %s\n", l)
			}
		}
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Median over the rounds. Throughput in objects/s below 1 MiB and in MiB/s from 1 MiB; latency p50 / p99 in ms. The best of each row is in bold.")
	fmt.Fprintln(w)
	fmt.Fprintf(w, "| Workload | %s |\n", strings.Join(targets, " | "))
	fmt.Fprintf(w, "|---|%s\n", strings.Repeat("---|", len(targets)))
	for _, wl := range wls {
		byBytes := sizeBytes(wl.size) >= 1<<20 && wl.op != "stat" && wl.op != "list"
		vals := map[string]result{}
		bestV := -1.0
		for _, t := range targets {
			rs := results[wl][t]
			if len(rs) == 0 {
				continue
			}
			m := median(rs)
			vals[t] = m
			if v := value(m, byBytes); v > bestV {
				bestV = v
			}
		}
		cells := make([]string, len(targets))
		for i, t := range targets {
			m, ok := vals[t]
			if !ok {
				cells[i] = "—"
				continue
			}
			v := value(m, byBytes)
			unit := "obj/s"
			if byBytes {
				unit = "MiB/s"
			}
			cell := fmt.Sprintf("%s %s", num(v), unit)
			if v == bestV {
				cell = "**" + cell + "**"
			}
			if m.P50 > 0 {
				cell += fmt.Sprintf(" (%s / %s)", num(m.P50), num(m.P99))
			}
			cells[i] = cell
		}
		fmt.Fprintf(w, "| %s | %s |\n", wl.name(), strings.Join(cells, " | "))
	}
	return nil
}

func value(r result, byBytes bool) float64 {
	if byBytes {
		return r.MiBs
	}
	return r.Objs
}

// median takes the median of each field separately.
func median(rs []result) result {
	pick := func(get func(result) float64) float64 {
		v := make([]float64, len(rs))
		for i, r := range rs {
			v[i] = get(r)
		}
		sort.Float64s(v)
		if n := len(v); n%2 == 1 {
			return v[n/2]
		} else {
			return (v[n/2-1] + v[n/2]) / 2
		}
	}
	return result{
		MiBs: pick(func(r result) float64 { return r.MiBs }),
		Objs: pick(func(r result) float64 { return r.Objs }),
		P50:  pick(func(r result) float64 { return r.P50 }),
		P99:  pick(func(r result) float64 { return r.P99 }),
	}
}

// num formats with thousands separators and few digits.
func num(f float64) string {
	switch {
	case f >= 100:
		s := strconv.FormatFloat(f, 'f', 0, 64)
		var b strings.Builder
		for i, c := range s {
			if i > 0 && (len(s)-i)%3 == 0 {
				b.WriteByte(',')
			}
			b.WriteRune(c)
		}
		return b.String()
	case f >= 10:
		return strconv.FormatFloat(f, 'f', 1, 64)
	}
	return strconv.FormatFloat(f, 'f', 2, 64)
}

// targetDirs lists the targets: pinion, pinion-base, then the others by
// name.
func targetDirs(dir string) ([]string, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var ts []string
	for _, e := range ents {
		if e.IsDir() {
			ts = append(ts, e.Name())
		}
	}
	rank := func(t string) int {
		switch t {
		case "pinion":
			return 0
		case "pinion-base":
			return 1
		}
		return 2
	}
	sort.SliceStable(ts, func(i, j int) bool { return rank(ts[i]) < rank(ts[j]) })
	return ts, nil
}
