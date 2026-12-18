// SPDX-License-Identifier: Apache-2.0 OR MIT

package main

import (
	"strings"
	"testing"
)

const mainOut = `goos: linux
goarch: amd64
pkg: example
BenchmarkResolveCold/app-set-16     100  23000 ns/op  1.000 idxcalls/op  4.000 metadata/op  1000 B/op  100 allocs/op
BenchmarkResolveCold/app-set-16     100  24000 ns/op  1.000 idxcalls/op  4.000 metadata/op  1010 B/op  100 allocs/op
BenchmarkResolveCold/app-set-16     100  25000 ns/op  1.000 idxcalls/op  4.000 metadata/op  1020 B/op  101 allocs/op
PASS
ok  	example	1.2s
`

func run(t *testing.T, mainText, prText string) []string {
	t.Helper()
	b, err := Parse(strings.NewReader(mainText))
	if err != nil {
		t.Fatal(err)
	}
	p, err := Parse(strings.NewReader(prText))
	if err != nil {
		t.Fatal(err)
	}
	fails, err := Compare(b, p, DefaultTolerances)
	if err != nil {
		t.Fatal(err)
	}
	return fails
}

func wantFail(t *testing.T, fails []string, parts ...string) {
	t.Helper()
	if len(fails) == 0 {
		t.Fatal("expected a failure, got a pass")
	}
	for _, p := range parts {
		if !strings.Contains(strings.Join(fails, "\n"), p) {
			t.Errorf("failure does not mention %q:\n%s", p, strings.Join(fails, "\n"))
		}
	}
}

func TestUnchangedPasses(t *testing.T) {
	if f := run(t, mainOut, mainOut); len(f) != 0 {
		t.Fatalf("unchanged should pass: %v", f)
	}
}

func TestImprovedPasses(t *testing.T) {
	pr := strings.NewReplacer("100 allocs/op", "50 allocs/op", "1010 B/op", "500 B/op",
		"4.000 metadata/op", "2.000 metadata/op").Replace(mainOut)
	if f := run(t, mainOut, pr); len(f) != 0 {
		t.Fatalf("improvement should pass: %v", f)
	}
}

func TestWallTimeOnlyPasses(t *testing.T) {
	pr := strings.NewReplacer("23000 ns/op", "99000 ns/op", "24000 ns/op", "99000 ns/op",
		"25000 ns/op", "99000 ns/op").Replace(mainOut)
	if f := run(t, mainOut, pr); len(f) != 0 {
		t.Fatalf("wall-time change must not gate: %v", f)
	}
}

func TestSmallAllocJitterWithinTolerancePasses(t *testing.T) {
	pr := strings.ReplaceAll(mainOut, "100 allocs/op", "101 allocs/op")
	if f := run(t, mainOut, pr); len(f) != 0 {
		t.Fatalf("+1%% allocs is inside the tolerance: %v", f)
	}
}

func TestExtraAllocsFail(t *testing.T) {
	pr := strings.NewReplacer("100 allocs/op", "150 allocs/op", "101 allocs/op", "151 allocs/op").Replace(mainOut)
	wantFail(t, run(t, mainOut, pr), "BenchmarkResolveCold/app-set", "allocs/op")
}

func TestBiggerBytesFail(t *testing.T) {
	pr := strings.NewReplacer("1000 B/op", "2000 B/op", "1010 B/op", "2010 B/op", "1020 B/op", "2020 B/op").Replace(mainOut)
	wantFail(t, run(t, mainOut, pr), "BenchmarkResolveCold/app-set", "B/op")
}

func TestCountMetricGrowthFails(t *testing.T) {
	pr := strings.ReplaceAll(mainOut, "4.000 metadata/op", "5.000 metadata/op")
	wantFail(t, run(t, mainOut, pr), "BenchmarkResolveCold/app-set", "metadata/op")
}

func TestDroppedMetricFails(t *testing.T) {
	pr := strings.ReplaceAll(mainOut, "  4.000 metadata/op", "")
	wantFail(t, run(t, mainOut, pr), "metadata/op", "missing on the PR")
}

func TestDroppedBenchmarkFails(t *testing.T) {
	wantFail(t, run(t, mainOut, "PASS\n"), "BenchmarkResolveCold/app-set", "missing on the PR")
}

func TestNewBenchmarkOnPRPasses(t *testing.T) {
	pr := mainOut + "BenchmarkNew-16  10  5 ns/op  9 B/op  9 allocs/op\n"
	if f := run(t, mainOut, pr); len(f) != 0 {
		t.Fatalf("a new benchmark has no baseline: %v", f)
	}
}

func TestMedianNotMax(t *testing.T) {
	// One noisy outlier run on the PR must not fail the gate.
	pr := mainOut + "BenchmarkResolveCold/app-set-16  100  23000 ns/op  1.000 idxcalls/op  4.000 metadata/op  9000 B/op  900 allocs/op\n"
	if f := run(t, mainOut, pr); len(f) != 0 {
		t.Fatalf("one outlier in four runs moves the median only slightly: %v", f)
	}
}

func TestEmptyMainIsAnError(t *testing.T) {
	b, _ := Parse(strings.NewReader("PASS\n"))
	if _, err := Compare(b, b, DefaultTolerances); err == nil {
		t.Fatal("an empty baseline must be an error, not a pass")
	}
}

func TestBaselineWithoutGatedMetricsFails(t *testing.T) {
	// -benchmem dropped on both sides: nothing would be checked.
	out := "pkg: example\nBenchmarkX-16  100  5 ns/op\n"
	wantFail(t, run(t, out, out), "BenchmarkX", "no gated metric")
}

func TestSameNameInTwoPackagesKeptApart(t *testing.T) {
	base := "pkg: a\nBenchmarkX-4  1  1 ns/op  10 B/op  10 allocs/op\npkg: b\nBenchmarkX-4  1  1 ns/op  10 B/op  10 allocs/op\n"
	pr := "pkg: a\nBenchmarkX-4  1  1 ns/op  10 B/op  10 allocs/op\npkg: b\nBenchmarkX-4  1  1 ns/op  10 B/op  99 allocs/op\n"
	f := run(t, base, pr)
	wantFail(t, f, "b BenchmarkX", "allocs/op")
	if strings.Contains(strings.Join(f, "\n"), "a BenchmarkX") {
		t.Errorf("package a did not regress: %v", f)
	}
}

// The limit is inclusive: exactly at the limit passes, one step above fails.
func TestBoundaryIsInclusive(t *testing.T) {
	line := func(allocs, bytes, idx string) string {
		return "pkg: p\nBenchmarkX-4  1  1 ns/op  " + idx + " idxcalls/op  " + bytes + " B/op  " + allocs + " allocs/op\n"
	}
	base := line("100", "1000", "4")
	if f := run(t, base, line("102", "1030", "4")); len(f) != 0 {
		t.Fatalf("exactly at the limit (2%% allocs, 3%% B/op, 0%% count) must pass: %v", f)
	}
	wantFail(t, run(t, base, line("103", "1000", "4")), "allocs/op")
	wantFail(t, run(t, base, line("100", "1031", "4")), "B/op")
	wantFail(t, run(t, base, line("100", "1000", "4.001")), "idxcalls/op")
}

// corpusLine is one CorpusWarm result line with the solver counts and peak heap.
func corpusLine(decisions, backtracks, peak string) string {
	return "pkg: p\nBenchmarkCorpusWarm/jupyter-4  1  1 ns/op  " + decisions + " decisions/op  " +
		backtracks + " backtracks/op  " + peak + " peakheap-B  100 B/op  10 allocs/op\n"
}

func TestSolverCountsGate(t *testing.T) {
	base := corpusLine("100", "0", "6000000")
	if f := run(t, base, base); len(f) != 0 {
		t.Fatalf("equal counts must pass: %v", f)
	}
	if f := run(t, base, corpusLine("99", "0", "6000000")); len(f) != 0 {
		t.Fatalf("fewer decisions must pass: %v", f)
	}
	wantFail(t, run(t, base, corpusLine("101", "0", "6000000")), "BenchmarkCorpusWarm/jupyter", "decisions/op rose 100 -> 101")
	wantFail(t, run(t, base, corpusLine("100", "1", "6000000")), "BenchmarkCorpusWarm/jupyter", "backtracks/op rose 0 -> 1")
}

func TestPeakHeapTolerance(t *testing.T) {
	base := corpusLine("100", "0", "6000000")
	if f := run(t, base, corpusLine("100", "0", "6600000")); len(f) != 0 {
		t.Fatalf("exactly +10%% peak heap is inside the tolerance: %v", f)
	}
	if f := run(t, base, corpusLine("100", "0", "5000000")); len(f) != 0 {
		t.Fatalf("a lower peak heap must pass: %v", f)
	}
	wantFail(t, run(t, base, corpusLine("100", "0", "6600001")), "BenchmarkCorpusWarm/jupyter", "peakheap-B rose 6000000 -> 6600001")
}

func TestNewUnitsOnPROnlyAreSkipped(t *testing.T) {
	// The first PR to add a unit has no baseline for it: it is skipped, not failed.
	base := "pkg: p\nBenchmarkCorpusWarm/jupyter-4  1  1 ns/op  100 B/op  10 allocs/op\n"
	if f := run(t, base, corpusLine("100", "0", "6000000")); len(f) != 0 {
		t.Fatalf("a unit absent from the baseline must be skipped: %v", f)
	}
}

func TestProcSuffixIgnored(t *testing.T) {
	pr := strings.ReplaceAll(mainOut, "-16 ", "-4 ")
	if f := run(t, mainOut, pr); len(f) != 0 {
		t.Fatalf("GOMAXPROCS suffix must not matter: %v", f)
	}
}
