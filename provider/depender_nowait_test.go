// SPDX-License-Identifier: Apache-2.0 OR MIT

package provider_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand"
	"os"
	"sort"
	"sync"
	"testing"

	"github.com/posit-dev/go-pubgrub/solver"
	"github.com/posit-dev/go-pyresolver/index"
	"github.com/posit-dev/go-pyresolver/pep440set"
	"github.com/posit-dev/go-pyresolver/provider"
	"github.com/posit-dev/go-python-packaging/marker"
	"github.com/posit-dev/go-python-packaging/requirement"
	"github.com/posit-dev/go-python-packaging/version"
)

// waitingIndex stands in for an index that fetches some records from a remote
// service. A read of a pending version counts as a wait, unless ctx says not to
// wait: then it is refused with index.ErrWouldWait. A waited-for record is at
// hand from then on.
type waitingIndex struct {
	index.MetadataIndex

	mu      sync.Mutex
	pending map[string]bool // "pkg version"
	waits   []string
	refused int
}

func newWaitingIndex(inner index.MetadataIndex, pkg string, pending ...string) *waitingIndex {
	w := &waitingIndex{MetadataIndex: inner, pending: map[string]bool{}}
	for _, v := range pending {
		w.pending[pkg+" "+v] = true
	}
	return w
}

func (w *waitingIndex) Metadata(ctx context.Context, pkg index.PackageName, ver version.Version) (index.PackageMetadata, error) {
	key := pkg.String() + " " + ver.String()
	w.mu.Lock()
	if w.pending[key] {
		if index.NoWait(ctx) {
			w.refused++
			w.mu.Unlock()
			return index.PackageMetadata{}, fmt.Errorf("%s: %w", key, index.ErrWouldWait)
		}
		w.waits = append(w.waits, key)
		delete(w.pending, key)
	}
	w.mu.Unlock()
	return w.MetadataIndex.Metadata(ctx, pkg, ver)
}

func (w *waitingIndex) WheelTagsComplete() bool { return index.WheelTagsComplete(w.MetadataIndex) }

// A neighbour whose record would need a wait ends the run; it is not waited for.
func TestDependerNeighbourReadsDoNotWait(t *testing.T) {
	idx := newWaitingIndex(runIndex(), "a", "3", "4")
	d := newDepProvider(t, idx, nil)
	a := provider.Project("a")

	d.depender(a, "5", "b")
	assertMembers(t, d.depender(a, "5", "b"), runVersions, "5", "6", "7")
	if len(idx.waits) != 0 {
		t.Fatalf("widening waited on %v, want no waits", idx.waits)
	}
	if idx.refused == 0 {
		t.Fatal("no neighbour read reached a pending version: the test proves nothing")
	}

	// The solver reading 4 for itself does wait, and 4 can then join the run.
	d.depender(a, "4", "b")
	if fmt.Sprint(idx.waits) != "[a 4]" {
		t.Fatalf("waits = %v, want only the version the solver asked for", idx.waits)
	}
	assertMembers(t, d.depender(a, "5", "b"), runVersions, "4", "5", "6", "7")
	if fmt.Sprint(idx.waits) != "[a 4]" {
		t.Fatalf("waits = %v, want 3 left alone", idx.waits)
	}
}

// oldSdistIndex is the shape of a curated update that stalled: the newest "a" is
// at hand, its 60 older versions are not, and "c" makes the solver backtrack so
// that Dependencies is asked about "a" again and widens.
func oldSdistIndex() (*index.MockIndex, []string) {
	idx := index.NewMockIndex("test")
	idx.AddVersion("b", "1").AddVersion("b", "2")
	var old []string
	for i := 1; i <= 60; i++ {
		idx.AddVersion("a", fmt.Sprint(i), "b>=1")
		old = append(old, fmt.Sprint(i))
	}
	idx.AddVersion("a", "61", "b>=1")
	idx.AddVersion("d", "1")
	for i := 1; i <= 6; i++ {
		idx.AddVersion("c", fmt.Sprint(i), "a>=1", "b>=1", "d>=9")
	}
	idx.AddVersion("c", "0", "a>=1", "b>=1")
	return idx, old
}

// The solve waits only for versions it picks, and picks the same ones as when
// every record is at hand. It runs with the solver settings Package Manager uses.
func TestSolveDoesNotWaitOnUnchosenNeighbours(t *testing.T) {
	reqs := []string{"a", "c"}
	plain, _ := oldSdistIndex()
	want, _, err := solveWith(t, plain, false, true, reqs)
	if err != nil {
		t.Fatalf("solve with every record at hand: %v", err)
	}
	if want["a"] != "61" {
		t.Fatalf("pins = %v, want the newest a", want)
	}

	inner, old := oldSdistIndex()
	idx := newWaitingIndex(inner, "a", old...)
	got, _, err := solveWith(t, idx, false, true, reqs)
	if err != nil {
		t.Fatalf("solve with old records pending: %v", err)
	}
	if !maps.Equal(got, want) {
		t.Errorf("pins differ\n pending: %v\n at hand: %v", got, want)
	}
	if len(idx.waits) != 0 {
		t.Errorf("waited on %d unchosen versions: %v", len(idx.waits), idx.waits)
	}
	if idx.refused == 0 {
		t.Error("no neighbour read reached a pending version: the test proves nothing")
	}
}

// checkAnswer says why pins is not a valid answer to roots over idx, or returns
// nil. Valid means: every root and every requirement whose marker holds in env
// is pinned at a version its specifiers accept (Specifier.Check, as the
// provider tests them), every pin is a published version that supports python,
// and every pin is required by something. Extras are not handled.
func checkAnswer(idx index.MetadataIndex, env marker.Environment, python version.Version, roots []requirement.Requirement, pins map[string]string) error {
	if v, ok := pins["python"]; ok && v != python.String() {
		return fmt.Errorf("python pinned at %s, want %s", v, python)
	}
	parsed := map[index.PackageName]version.Version{}
	for k, s := range pins {
		if k == "<root>" || k == "python" {
			continue
		}
		v, err := version.Parse(s)
		if err != nil {
			return fmt.Errorf("%s pinned at unparseable %q", k, s)
		}
		parsed[index.NewPackageName(k)] = v
	}
	need := func(by string, q requirement.Requirement) (index.PackageName, error) {
		if len(q.Extras) > 0 || q.URL != "" {
			return "", fmt.Errorf("%s requires %s: extras and URLs are not checked", by, q)
		}
		n := index.NewPackageName(q.Name)
		v, ok := parsed[n]
		if !ok {
			return "", fmt.Errorf("%s requires %s, which is not pinned", by, q)
		}
		for _, s := range q.Specifiers.List() {
			if !s.Check(v) {
				return "", fmt.Errorf("%s requires %s, but %s is pinned at %s", by, q, n, v)
			}
		}
		return n, nil
	}
	reached := map[index.PackageName]bool{}
	var queue []index.PackageName
	for _, q := range roots {
		if !q.Marker.Evaluate(env, nil) {
			continue
		}
		n, err := need("the root", q)
		if err != nil {
			return err
		}
		if !reached[n] {
			reached[n] = true
			queue = append(queue, n)
		}
	}
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		v := parsed[n]
		meta, err := idx.Metadata(context.Background(), n, v)
		if err != nil {
			return fmt.Errorf("%s %s is pinned but the index has no record of it: %w", n, v, err)
		}
		if !meta.SupportsPython(python) {
			return fmt.Errorf("%s %s does not support python %s", n, v, python)
		}
		for _, q := range meta.RequiresDist {
			if !q.Marker.Evaluate(env, nil) {
				continue
			}
			d, err := need(fmt.Sprintf("%s %s", n, v), q)
			if err != nil {
				return err
			}
			if !reached[d] {
				reached[d] = true
				queue = append(queue, d)
			}
		}
	}
	for n, v := range parsed {
		if !reached[n] {
			return fmt.Errorf("%s %s is pinned but nothing requires it", n, v)
		}
	}
	return nil
}

// The check behind TestPendingNeighboursGiveValidAnswers fails on broken answers.
func TestCheckAnswerCatchesBrokenAnswers(t *testing.T) {
	idx := index.NewMockIndex("test").
		AddVersion("a", "1.0", "b>=2", "c ; python_version < '3.8'", "d ; python_version >= '3.8'").
		AddVersion("b", "1.0").AddVersion("b", "2.0").AddVersion("b", "3.0").
		AddVersion("c", "1.0").AddVersion("d", "1.0").AddVersion("e", "1.0")
	idx.SetMetadata("e", "2.0", index.PackageMetadata{RequiresPython: mustSpecifiers(t, "<3")})
	roots := mustRequirements(t, "a", "e")
	good := map[string]string{"<root>": "0", "python": "3.11.4", "a": "1.0", "b": "2.0", "d": "1.0", "e": "1.0"}
	env, py := testEnv(t), version.MustParse("3.11.4")
	if err := checkAnswer(idx, env, py, roots, good); err != nil {
		t.Fatalf("valid answer rejected: %v", err)
	}
	broken := map[string]func(map[string]string){
		"pin outside a requirement":        func(p map[string]string) { p["b"] = "1.0" },
		"required package missing":         func(p map[string]string) { delete(p, "b") },
		"marker-required package missing":  func(p map[string]string) { delete(p, "d") },
		"root missing":                     func(p map[string]string) { delete(p, "a") },
		"unpublished version":              func(p map[string]string) { p["b"] = "9.0" },
		"package nothing requires":         func(p map[string]string) { p["c"] = "1.0" },
		"version without the interpreter":  func(p map[string]string) { p["e"] = "2.0" },
		"python pinned at another version": func(p map[string]string) { p["python"] = "3.8" },
	}
	for name, mut := range broken {
		p := maps.Clone(good)
		mut(p)
		if err := checkAnswer(idx, env, py, roots, p); err == nil {
			t.Errorf("%s: accepted %v", name, p)
		}
	}
}

// pendingSeeds is how many random universes TestPendingNeighboursGiveValidAnswers
// solves in each mode: 2000 by default (a few seconds), all 20000 with
// GPR_FULL_CORPUS=1 (about 45 s). The full run, at the fix, found 0 invalid answers
// and 0 new failures; pins differed in 1 (default) and 8 (tier2) of 17716 solved
// universes, every time matching the runs-off answer. Results: go-pyresolver#119.
func pendingSeeds() int64 {
	if os.Getenv("GPR_FULL_CORPUS") != "" {
		return 20000
	}
	return 2000
}

// Random universes, solved with every record at hand and with a random share of
// records pending: cold (nothing waited for yet), then warm (the same index after
// the cold solve, holding what it waited for). Every answer is a valid
// resolution, and each solve succeeds exactly when the at-hand solve does.
//
// The pins may differ: which neighbours a run reads now depends on what the
// index holds, and run extent can change which valid answer is found (see
// depender.go). The universes have no +local versions: those hit a solver error
// that predates this check.
func TestPendingNeighboursGiveValidAnswers(t *testing.T) {
	t.Run("default", func(t *testing.T) { pendingNeighboursGiveValidAnswers(t, false) })
	t.Run("tier2", func(t *testing.T) { pendingNeighboursGiveValidAnswers(t, true) })
}

func pendingNeighboursGiveValidAnswers(t *testing.T, tier2 bool) {
	env, py := testEnv(t), testOptions(t).PythonVersion
	var solved, failed, refusedSeeds, identical, different, mutants int
	seeds := pendingSeeds()
	for seed := int64(0); seed < seeds; seed++ {
		plain, rawRoots := genSolveIndex(rand.New(rand.NewSource(seed)), false)
		roots := mustRequirements(t, rawRoots...)
		want, _, errWant := solveWith(t, plain, false, tier2, rawRoots)

		inner, _ := genSolveIndex(rand.New(rand.NewSource(seed)), false)
		idx := &waitingIndex{MetadataIndex: inner, pending: map[string]bool{}}
		pr := rand.New(rand.NewSource(seed + 1_000_003))
		rate := 10 + pr.Intn(81)
		for _, n := range []string{"p0", "p1", "p2", "p3", "p4"} {
			vs, err := inner.Versions(context.Background(), index.NewPackageName(n))
			if err != nil {
				t.Fatal(err)
			}
			for _, v := range vs {
				if pr.Intn(100) < rate {
					idx.pending[n+" "+v.String()] = true
				}
			}
		}
		cold, _, errCold := solveWith(t, idx, false, tier2, rawRoots)
		warm, _, errWarm := solveWith(t, idx, false, tier2, rawRoots)
		if idx.refused > 0 {
			refusedSeeds++
		}

		if errWant != nil {
			var u *solver.Unsolvable[provider.Package, pep440set.Set]
			if !errors.As(errWant, &u) {
				t.Fatalf("seed %d %v: at hand failed with something other than no solution: %v", seed, rawRoots, errWant)
			}
			if errCold == nil || errWarm == nil {
				t.Fatalf("seed %d %v: no solution at hand, but pending solved: cold %v, warm %v", seed, rawRoots, cold, warm)
			}
			failed++
			continue
		}
		if errCold != nil || errWarm != nil {
			t.Fatalf("seed %d %v: solved at hand, but pending failed: cold %v, warm %v", seed, rawRoots, errCold, errWarm)
		}
		solved++
		for name, pins := range map[string]map[string]string{"at hand": want, "cold": cold, "warm": warm} {
			if err := checkAnswer(plain, env, py, roots, pins); err != nil {
				t.Fatalf("seed %d %v: %s answer %v is invalid: %v", seed, rawRoots, name, pins, err)
			}
		}
		if maps.Equal(cold, want) && maps.Equal(warm, want) {
			identical++
		} else {
			different++
			off, _, _ := solveWith(t, plain, true, tier2, rawRoots)
			t.Logf("seed %d: pins differ, all valid. At hand %v; vs at hand: cold %s, warm %s, runs off %s",
				seed, want, pinDiff(cold, want), pinDiff(warm, want), pinDiff(off, want))
		}

		// The check is live on this answer: dropping a pinned dependency breaks it.
		for _, n := range sortedKeys(want) {
			if n == "<root>" || n == "python" {
				continue
			}
			p := maps.Clone(want)
			delete(p, n)
			if checkAnswer(plain, env, py, roots, p) == nil {
				t.Fatalf("seed %d: answer without %s passed the check", seed, n)
			}
			mutants++
		}
	}
	t.Logf("tier2=%v seeds=%d solved=%d failed=%d seeds with a refusal=%d pins identical=%d different but valid=%d invalid=0 broken answers caught=%d",
		tier2, seeds, solved, failed, refusedSeeds, identical, different, mutants)
	if int64(solved) < seeds/2 || int64(refusedSeeds) < seeds/20 {
		t.Fatalf("solved %d, %d seeds with a refusal: the property is not exercised", solved, refusedSeeds)
	}
}

// pinDiff lists the pins in got that differ from want, or "same".
func pinDiff(got, want map[string]string) string {
	var out []string
	for _, k := range sortedKeys(got) {
		if got[k] != want[k] {
			out = append(out, k+"=="+got[k])
		}
	}
	for _, k := range sortedKeys(want) {
		if _, ok := got[k]; !ok {
			out = append(out, k+" unpinned")
		}
	}
	if len(out) == 0 {
		return "same"
	}
	return fmt.Sprint(out)
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
