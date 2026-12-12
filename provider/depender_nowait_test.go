// SPDX-License-Identifier: Apache-2.0 OR MIT

package provider_test

import (
	"context"
	"fmt"
	"maps"
	"math/rand"
	"sync"
	"testing"

	"github.com/posit-dev/go-pyresolver/index"
	"github.com/posit-dev/go-pyresolver/provider"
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

// Random universes: the pins are the same whether or not old records are at hand,
// as long as the solver itself may wait for the versions it asks about.
func TestPendingNeighboursKeepPins(t *testing.T) {
	t.Run("default", func(t *testing.T) { pendingNeighboursKeepPins(t, false) })
	t.Run("tier2", func(t *testing.T) { pendingNeighboursKeepPins(t, true) })
}

func pendingNeighboursKeepPins(t *testing.T, tier2 bool) {
	solved, refused := 0, 0
	for seed := int64(0); seed < 300; seed++ {
		r := rand.New(rand.NewSource(seed))
		plain, roots := randomSolveIndex(r)
		want, _, errWant := solveWith(t, plain, false, tier2, roots)

		inner, _ := randomSolveIndex(rand.New(rand.NewSource(seed)))
		idx := &waitingIndex{MetadataIndex: inner, pending: map[string]bool{}}
		for _, n := range []string{"p0", "p1", "p2", "p3", "p4"} {
			vs, err := inner.Versions(context.Background(), index.NewPackageName(n))
			if err != nil {
				t.Fatal(err)
			}
			for i, v := range vs {
				if (int(seed)+i)%2 == 0 {
					idx.pending[n+" "+v.String()] = true
				}
			}
		}
		got, _, errGot := solveWith(t, idx, false, tier2, roots)
		refused += idx.refused
		if (errWant == nil) != (errGot == nil) {
			t.Fatalf("seed %d %v: at hand err=%v, pending err=%v", seed, roots, errWant, errGot)
		}
		if errWant != nil {
			continue
		}
		solved++
		if !maps.Equal(got, want) {
			t.Fatalf("seed %d %v: pins differ\n pending: %v\n at hand: %v", seed, roots, got, want)
		}
	}
	if solved < 50 {
		t.Fatalf("only %d of 300 universes solved: the property is not exercised", solved)
	}
	if refused == 0 {
		t.Fatal("no neighbour read reached a pending version: the property is not exercised")
	}
}
