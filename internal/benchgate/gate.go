// SPDX-License-Identifier: Apache-2.0 OR MIT

// Package main is the benchmark gate: it compares two `go test -bench`
// outputs (main, then the PR) and fails when a deterministic metric grew.
// Wall time (ns/op) is never checked here; benchstat reports it.
package main

import (
	"bufio"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Tolerances are percent growth allowed over the main median. Count metrics
// come from the code's own counters and do not drift, so they get zero.
// allocs/op and B/op move a little with GC and parallelism, and peakheap-B is
// sampled. decisions/op and backtracks/op are solver counters and do not drift.
type Tolerances struct {
	AllocsPct   float64
	BytesPct    float64
	PeakHeapPct float64
}

// DefaultTolerances: the worst run-to-run spread measured on the CI-runnable
// benchmarks (count=10) was 0.87% for B/op and 0.23% for allocs/op. For
// peakheap-B (median of 9 sampled solves) it was up to 5.1% over six runs of
// -bench CorpusWarm at count=10, and 9.3% when a count=5 run was mixed in.
var DefaultTolerances = Tolerances{AllocsPct: 2, BytesPct: 3, PeakHeapPct: 10}

// gatedMetrics are the units the gate checks, in report order.
var gatedMetrics = []string{
	"allocs/op", "B/op",
	"idxcalls/op", "versions/op", "metadata/op", "candvers/op", "idxerrs/op",
	"decisions/op", "backtracks/op", "peakheap-B",
}

func (t Tolerances) pct(metric string) float64 {
	switch metric {
	case "allocs/op":
		return t.AllocsPct
	case "B/op":
		return t.BytesPct
	case "peakheap-B":
		return t.PeakHeapPct
	}
	return 0
}

// Results maps "package benchmark" -> metric unit -> every sample, one per run.
type Results map[string]map[string][]float64

// procSuffix is the GOMAXPROCS suffix `go test` appends to a benchmark name.
var procSuffix = regexp.MustCompile(`-\d+$`)

// Parse reads standard `go test -bench` output. Lines that are not benchmark
// result lines are ignored.
func Parse(r io.Reader) (Results, error) {
	res := Results{}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1024*1024), 1024*1024)
	pkg := ""
	for sc.Scan() {
		line := sc.Text()
		if p, ok := strings.CutPrefix(line, "pkg:"); ok {
			pkg = strings.TrimSpace(p)
			continue
		}
		f := strings.Fields(line)
		// name, iterations, then (value, unit) pairs.
		if len(f) < 4 || !strings.HasPrefix(f[0], "Benchmark") {
			continue
		}
		if _, err := strconv.ParseInt(f[1], 10, 64); err != nil {
			continue
		}
		name := procSuffix.ReplaceAllString(f[0], "")
		if pkg != "" {
			name = pkg + " " + name
		}
		for i := 2; i+1 < len(f); i += 2 {
			v, err := strconv.ParseFloat(f[i], 64)
			if err != nil {
				return nil, fmt.Errorf("%s: bad value %q for %s", name, f[i], f[i+1])
			}
			if res[name] == nil {
				res[name] = map[string][]float64{}
			}
			res[name][f[i+1]] = append(res[name][f[i+1]], v)
		}
	}
	return res, sc.Err()
}

func median(xs []float64) float64 {
	s := append([]float64(nil), xs...)
	sort.Float64s(s)
	n := len(s)
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}

// Compare returns one message per regression. Empty means pass. An empty main
// is an error, not a pass: it means the baseline run did not produce results.
func Compare(base, pr Results, tol Tolerances) ([]string, error) {
	if len(base) == 0 {
		return nil, fmt.Errorf("no benchmark results in the main output")
	}
	var fails []string
	names := make([]string, 0, len(base))
	for n := range base {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		gated := 0
		for _, metric := range gatedMetrics {
			if _, ok := base[name][metric]; ok {
				gated++
			}
		}
		if gated == 0 {
			fails = append(fails, fmt.Sprintf("%s: no gated metric on main (was -benchmem dropped?)", name))
			continue
		}
		prm, ok := pr[name]
		if !ok {
			fails = append(fails, fmt.Sprintf("%s: present on main, missing on the PR", name))
			continue
		}
		for _, metric := range gatedMetrics {
			bs, ok := base[name][metric]
			if !ok {
				continue
			}
			ps, ok := prm[metric]
			if !ok {
				fails = append(fails, fmt.Sprintf("%s: %s present on main, missing on the PR", name, metric))
				continue
			}
			b, p := median(bs), median(ps)
			limit := b + b*tol.pct(metric)/100
			if p > limit {
				fails = append(fails, fmt.Sprintf("%s: %s rose %s -> %s (+%.2f%%, tolerance %.1f%%)",
					name, metric, num(b), num(p), growth(b, p), tol.pct(metric)))
			}
		}
	}
	return fails, nil
}

func growth(b, p float64) float64 {
	if b == 0 {
		return 100
	}
	return (p - b) / b * 100
}

func num(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }
