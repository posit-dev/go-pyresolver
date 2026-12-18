// SPDX-License-Identifier: Apache-2.0 OR MIT

package resolver_test

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/posit-dev/go-pubgrub/solver"
	"github.com/posit-dev/go-pyresolver/index"
	"github.com/posit-dev/go-pyresolver/pep440set"
	"github.com/posit-dev/go-pyresolver/provider"
	"github.com/posit-dev/go-pyresolver/resolver"
	"github.com/posit-dev/go-python-packaging/version"
)

// TestCorpus solves realistic requirement sets over frozen PyPI metadata and
// checks the pins and three work budgets. testdata/corpus/README.md says how
// the fixtures were recorded. It runs offline.

const corpusDir = "testdata/corpus"

// corpusExcludeNewer is the one cutoff of the whole corpus. It is after
// python-dateutil 4.0.0 (2026-11-01), which the boto3 walk-down in the uv parity test needs.
const corpusExcludeNewer = "2026-12-01T00:00:00Z"

// corpusPython is the interpreter every set resolves for (Home Assistant
// needs 3.13).
const corpusPython = "3.13.5"

// corpusFixture is an ecosystemFixture plus the cutoff it was recorded under.
type corpusFixture struct {
	ExcludeNewer string `json:"exclude_newer"`
	ecosystemFixture
}

// corpusBudget caps the work one solve may do.
type corpusBudget struct {
	Fetches    int // index Versions + Metadata calls
	Decisions  int // solver.Stats.Decisions, summed over every solve of the call
	Backtracks int // solver.Stats.Backtracks, same
}

// corpusSets lists every directory under testdata/corpus. Each budget is
// measured + max(1, ceil(measured/10)): the solve is deterministic offline, so
// the headroom is only there for harmless solver changes.
var corpusSets = []struct {
	name   string
	budget corpusBudget
}{
	{"apache-airflow", corpusBudget{Fetches: 475, Decisions: 157, Backtracks: 1}},
	{"boto3", corpusBudget{Fetches: 24, Decisions: 10, Backtracks: 1}},
	{"boto3-urllib3", corpusBudget{Fetches: 24, Decisions: 10, Backtracks: 1}},
	{"homeassistant", corpusBudget{Fetches: 2587, Decisions: 395, Backtracks: 5}},
	{"jupyter", corpusBudget{Fetches: 332, Decisions: 110, Backtracks: 1}},
	{"numpy-numba", corpusBudget{Fetches: 11, Decisions: 6, Backtracks: 1}},
	{"pandas-boto3", corpusBudget{Fetches: 9895, Decisions: 54, Backtracks: 14}},
	{"s3fs-anndata", corpusBudget{Fetches: 150, Decisions: 51, Backtracks: 1}},
	{"starlette-fastapi", corpusBudget{Fetches: 37, Decisions: 15, Backtracks: 1}},
	{"transformers-torch", corpusBudget{Fetches: 224, Decisions: 80, Backtracks: 1}},
}

// corpusCounter counts the fetches of a replay. It embeds the replay so
// WheelTagsComplete and YanksCaptured still reach the resolver.
type corpusCounter struct {
	*ecosystemReplay
	versions, metadata atomic.Int64
}

func (c *corpusCounter) Versions(ctx context.Context, pkg index.PackageName) ([]version.Version, error) {
	c.versions.Add(1)
	return c.ecosystemReplay.Versions(ctx, pkg)
}

func (c *corpusCounter) Metadata(
	ctx context.Context, pkg index.PackageName, ver version.Version,
) (index.PackageMetadata, error) {
	c.metadata.Add(1)
	return c.ecosystemReplay.Metadata(ctx, pkg, ver)
}

// corpusOptions are the options both the recorder and the replay solve with.
func corpusOptions() (resolver.Options, error) {
	py := pythonSpec{full: corpusPython, major: 3, minor: 13}
	target, err := buildTarget(py, nil)
	if err != nil {
		return resolver.Options{}, err
	}
	env, err := buildEnvironment(target, py)
	if err != nil {
		return resolver.Options{}, err
	}
	filter, err := wheelTagFilter(target, "cp313 on linux/x86_64")
	if err != nil {
		return resolver.Options{}, err
	}
	return resolver.Options{
		Environment:   env,
		PythonVersion: version.MustParse(py.full),
		WheelTags:     filter,
	}, nil
}

func readCorpusFixture(t testing.TB, set string) corpusFixture {
	t.Helper()
	f, err := os.Open(filepath.Join(corpusDir, set, "fixture.json.gz"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatalf("%s: fixture.json.gz: %v", set, err)
	}
	var fx corpusFixture
	if err := json.NewDecoder(zr).Decode(&fx); err != nil {
		t.Fatalf("%s: fixture.json.gz: %v", set, err)
	}
	return fx
}

// corpusMeasure is what one solve of a set cost.
type corpusMeasure struct {
	corpusBudget
	pins map[string]string
}

func solveCorpus(t *testing.T, set string) corpusMeasure {
	t.Helper()
	fx := readCorpusFixture(t, set)
	if fx.ExcludeNewer != corpusExcludeNewer {
		t.Fatalf("%s: fixture cutoff %q, corpus cutoff %q", set, fx.ExcludeNewer, corpusExcludeNewer)
	}
	idx := &corpusCounter{ecosystemReplay: newEcosystemReplay(t, set, fx.ecosystemFixture)}

	rec, restore := recordSolvers()
	defer restore()

	opts, err := corpusOptions()
	if err != nil {
		t.Fatal(err)
	}
	roots := mustRequirements(t, readLines(t, filepath.Join(corpusDir, set, "requirements.in"))...)
	res, err := resolver.Resolve(context.Background(), roots, idx, opts)
	if err != nil {
		for _, m := range idx.missed() {
			t.Errorf("fixture lacks %s, re-record (see testdata/corpus/README.md)", m)
		}
		t.Fatalf("%s: Resolve failed: %v", set, err)
	}
	for _, m := range idx.missed() {
		t.Errorf("fixture lacks %s, re-record (see testdata/corpus/README.md)", m)
	}

	m := corpusMeasure{pins: pins(t, res)}
	m.Fetches = int(idx.versions.Load() + idx.metadata.Load())
	m.Decisions, m.Backtracks = rec.stats()
	return m
}

// solverRecorder keeps every solver the resolver builds, one per solve.
type solverRecorder struct {
	solvers []*solver.Solver[provider.Package, pep440set.Set]
}

func recordSolvers() (*solverRecorder, func()) {
	r := &solverRecorder{}
	return r, resolver.OnSolver(func(s *solver.Solver[provider.Package, pep440set.Set]) {
		r.solvers = append(r.solvers, s)
	})
}

// stats sums Stats over the recorded solvers, as an upgrade re-solve adds one.
func (r *solverRecorder) stats() (decisions, backtracks int) {
	for _, s := range r.solvers {
		decisions += s.Stats.Decisions
		backtracks += s.Stats.Backtracks
	}
	return decisions, backtracks
}

// reportSolverStats runs solve twice, untimed, and reports decisions/op and
// backtracks/op. The counts do not vary, so a second run that differs fails.
// Call it after the timed loop.
func reportSolverStats(b *testing.B, solve func()) {
	b.Helper()
	var d, bt [2]int
	for i := range d {
		rec, restore := recordSolvers()
		solve()
		restore()
		d[i], bt[i] = rec.stats()
	}
	if d[0] != d[1] || bt[0] != bt[1] {
		b.Fatalf("solver counts vary between identical solves: decisions %d vs %d, backtracks %d vs %d",
			d[0], d[1], bt[0], bt[1])
	}
	b.ReportMetric(float64(d[0]), "decisions/op")
	b.ReportMetric(float64(bt[0]), "backtracks/op")
}

// peakHeapSamples is how many measured solves reportPeakHeap takes the median
// of. One sampled peak moved by up to 10% between runs; the median settles it.
const peakHeapSamples = 9

// reportPeakHeap reports the median peak heap of a few solves as peakheap-B.
// Call it after the timed loop: sampling stops the world.
func reportPeakHeap(b *testing.B, solve func()) {
	b.Helper()
	peaks := make([]uint64, peakHeapSamples)
	for i := range peaks {
		peaks[i], _ = measurePeakHeap(b, solve)
	}
	slices.Sort(peaks)
	b.ReportMetric(float64(peaks[len(peaks)/2]), "peakheap-B")
}

func TestCorpus(t *testing.T) {
	// A directory nobody listed would go untested.
	entries, err := os.ReadDir(corpusDir)
	if err != nil {
		t.Fatal(err)
	}
	var onDisk, listed []string
	for _, e := range entries {
		if e.IsDir() {
			onDisk = append(onDisk, e.Name())
		}
	}
	for _, s := range corpusSets {
		listed = append(listed, s.name)
	}
	sort.Strings(listed)
	if fmt.Sprint(onDisk) != fmt.Sprint(listed) {
		t.Fatalf("testdata/corpus holds sets %v, but corpusSets is %v", onDisk, listed)
	}

	for _, set := range corpusSets {
		t.Run(set.name, func(t *testing.T) {
			golden := ecosystemGolden(t, filepath.Join(corpusDir, set.name, "golden.txt"))
			if len(golden) == 0 {
				t.Fatal("golden.txt has no pins, so nothing would be compared")
			}
			got := solveCorpus(t, set.name)
			t.Logf("%s: fetches=%d decisions=%d backtracks=%d, %d pins",
				set.name, got.Fetches, got.Decisions, got.Backtracks, len(got.pins))

			for pkg, pair := range ecosystemDiff(got.pins, golden) {
				t.Errorf("%s: pinned %q, golden %q", pkg, pair[0], pair[1])
			}
			for _, b := range []struct {
				counter       string
				measured, cap int
			}{
				{"fetches", got.Fetches, set.budget.Fetches},
				{"decisions", got.Decisions, set.budget.Decisions},
				{"backtracks", got.Backtracks, set.budget.Backtracks},
			} {
				if b.measured > b.cap {
					t.Errorf("set %s is over its %s budget: measured %d, budget %d",
						set.name, b.counter, b.measured, b.cap)
				}
			}
		})
	}
}

// BenchmarkCorpusWarm re-solves each corpus set over an index that one untimed
// solve has already primed. pandas-boto3 is left out: one solve takes over 3 s.
func BenchmarkCorpusWarm(b *testing.B) {
	for _, set := range []string{"jupyter", "apache-airflow", "homeassistant"} {
		b.Run(set, func(b *testing.B) {
			fx := readCorpusFixture(b, set)
			idx := &warmVersions{
				ecosystemReplay: newEcosystemReplay(b, set, fx.ecosystemFixture),
				cache:           map[index.PackageName][]version.Version{},
			}
			opts, err := corpusOptions()
			if err != nil {
				b.Fatal(err)
			}
			roots := mustRequirements(b, readLines(b, filepath.Join(corpusDir, set, "requirements.in"))...)
			if _, err := resolver.Resolve(context.Background(), roots, idx, opts); err != nil {
				b.Fatal(err)
			}
			solve := func() {
				if _, err := resolver.Resolve(context.Background(), roots, idx, opts); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportAllocs()
			for b.Loop() {
				solve()
			}
			reportSolverStats(b, solve)
			reportPeakHeap(b, solve)
		})
	}
}

// warmVersions caches the parsed version list per package, as RSFIndex does.
// MockIndex re-parses every version string on each call, which no warm
// production index does, so it would bury the solver in the profile.
type warmVersions struct {
	*ecosystemReplay
	mu    sync.Mutex
	cache map[index.PackageName][]version.Version
}

func (w *warmVersions) Versions(ctx context.Context, pkg index.PackageName) ([]version.Version, error) {
	w.mu.Lock()
	vs, ok := w.cache[pkg]
	w.mu.Unlock()
	if !ok {
		var err error
		if vs, err = w.ecosystemReplay.Versions(ctx, pkg); err != nil {
			return nil, err
		}
		w.mu.Lock()
		w.cache[pkg] = vs
		w.mu.Unlock()
	}
	return slices.Clone(vs), nil
}
