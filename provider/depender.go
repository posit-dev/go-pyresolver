// SPDX-License-Identifier: Apache-2.0 OR MIT

package provider

import (
	"errors"
	"slices"

	"github.com/posit-dev/go-pyresolver/index"
	"github.com/posit-dev/go-pyresolver/pep440set"
	"github.com/posit-dev/go-python-packaging/version"
)

// # Depender runs
//
// go-pubgrub lets a dependency name the whole run of the depending package's
// versions that share it, so one learned conflict rules out the run instead of
// one version per round. widenDepender fills that field.
//
// A run is only ever made of versions that were READ and found to carry the
// same dependency (same package, equal allowed set): the claim "every version
// in Depender depends on X" is then true of each published member. The run
// stops at the first neighbour that differs, cannot be read, would have to be
// waited for (neighbours are read under index.WithNoWait), has a reason it
// would not be offered, is rejected for wheel tags, or is on the other side of
// the final/pre-release divide from the version asked about. That last rule
// matters: a run spanning finals and their interleaved pre-releases changes
// which conflict the solver backjumps to when it falls back to pre-releases, and
// so can change which valid answer it finds. Stopping, not skipping,
// is deliberate: a skipped version is only irrelevant while it stays
// un-offered, and the pre-release bar and yank pins can change during a solve.
// Bounds are published versions, so unpublished versions between members are in
// the range, which is harmless because Candidates never offers them.
//
// A version with no identical neighbour is a run of one: it covers itself and the
// gap up to the next published version. Nothing published lies in the gap, so the
// claim is as true as for a longer run. It matters when every version differs
// (boto3 pins a different botocore range per release): the spans of adjacent
// turned-down versions then merge into one instead of adding one span each.
//
// Cost control: the first Dependencies call for a package is left narrow, so a
// solve that never revisits a package pays nothing. Later calls (the solver is
// backtracking over that package) read up to a budget of not-yet-seen
// neighbours, doubling per call up to runBudgetMax, and every read is memoized.
// Measured on six large lists, a cap of 1024 gives the same rounds and reads as
// 8192 or 65536; 256 already costs extra rounds on one list.

const (
	runBudgetStart = 32
	runBudgetMax   = 1024
)

// neighbour is the memoized pure dependency list of one version, or ok=false
// when the version cannot take part in a run. deps is p.built's slice, shared
// and read-only. wouldWait marks a version the index would have had to wait for;
// projectDependencies forgets it once the solver reads that version for real.
type neighbour struct {
	deps      []dependency
	ok        bool
	wouldWait bool
}

// widenDepender sets Depender on each dependency of (pkg, v): the run of
// identical neighbours, or, when there is none, v and the gap to the next
// published version.
func (p *Provider) widenDepender(pkg Package, v version.Version, deps []dependency) {
	if p.opts.NoDependerRuns || pkg.Kind != KindProject || len(deps) == 0 {
		return
	}
	p.depCalls[pkg]++
	n := p.depCalls[pkg]
	if n < 2 {
		return
	}
	asc := p.ascending(pkg.Name)
	i, found := slices.BinarySearchFunc(asc, v, func(a, b version.Version) int { return a.Compare(b) })
	if !found {
		return
	}
	budget := min(runBudgetStart<<min(n-2, 20), runBudgetMax)

	type extent struct {
		lo, hi          int // inclusive member indexes
		leftOn, rightOn bool
	}
	ext := make([]extent, len(deps))
	for k, d := range deps {
		ext[k] = extent{lo: i, hi: i}
		if d.Package.Kind == KindProject || d.Package.Kind == KindPython {
			ext[k].leftOn, ext[k].rightOn = true, true
		}
	}
	has := func(w version.Version, d dependency) bool {
		// Never mix finals and pre-releases in one run (see the comment above).
		if w.IsPreRelease() != v.IsPreRelease() {
			return false
		}
		nb := p.neighbourDeps(pkg, w, &budget)
		if !nb.ok {
			return false
		}
		return slices.ContainsFunc(nb.deps, func(x dependency) bool {
			return x.Package == d.Package && x.Allowed.Equal(d.Allowed)
		})
	}
	for step := 1; step <= len(asc) && budget > 0; step++ {
		any := false
		for k, d := range deps {
			e := &ext[k]
			if e.leftOn {
				if j := i - step; j >= 0 && has(asc[j], d) {
					e.lo, any = j, true
				} else {
					e.leftOn = false
				}
			}
			if e.rightOn {
				if j := i + step; j < len(asc) && has(asc[j], d) {
					e.hi, any = j, true
				} else {
					e.rightOn = false
				}
			}
		}
		if !any {
			break
		}
	}
	cur := pep440set.Exactly(v)
	for k := range deps {
		e := ext[k]
		// A run of one is kept: its gap to the next published version holds no
		// version, so it claims nothing false, and adjacent spans then merge.
		var lo, hi *version.Version
		if e.lo > 0 {
			lo = &asc[e.lo]
		}
		if e.hi < len(asc)-1 {
			hi = &asc[e.hi+1]
		}
		run := pep440set.Run(lo, hi)
		// The solver refuses a Depender that leaves out the version it asked
		// about, which Run can do when a local variant of v is the next version.
		if cur.IsSubsetOf(run) {
			deps[k].Depender = run
		}
	}
}

// ascending is pkg's full published list in version order, memoized.
func (p *Provider) ascending(name index.PackageName) []version.Version {
	if a, ok := p.asc[name]; ok {
		return a
	}
	all, ok := p.all[name]
	a := all
	if !slices.IsSortedFunc(all, func(x, y version.Version) int { return x.Compare(y) }) {
		a = slices.Clone(all)
		slices.SortStableFunc(a, func(x, y version.Version) int { return x.Compare(y) })
	}
	if ok {
		p.asc[name] = a
	}
	return a
}

type nbrKey struct {
	pkg Package
	ver string
}

// neighbourDeps reads w's dependencies without recording anything. A fresh read
// costs one unit of *budget; when none is left the answer is "cannot join".
//
// The read never waits on a remote service: a run is an optimisation, and most
// neighbours are versions the solve never picks. A record that is not at hand is
// "cannot join", which only makes the run shorter.
func (p *Provider) neighbourDeps(pkg Package, w version.Version, budget *int) neighbour {
	key := nbrKey{pkg, w.String()}
	if nb, ok := p.nbrs[key]; ok {
		return nb
	}
	if *budget <= 0 {
		return neighbour{}
	}
	*budget--
	var nb neighbour
	meta, reason, _, err := p.metadataCtx(index.WithNoWait(p.ctx), pkg, w)
	if err == nil && reason == "" {
		if _, rejected := p.rejectedForWheelTags(meta); !rejected {
			if b, err := p.builtEntry(pkg, w, meta); err == nil && b.reason == "" {
				nb = neighbour{deps: b.deps, ok: true}
			}
		}
	}
	nb.wouldWait = errors.Is(err, index.ErrWouldWait)
	p.nbrs[key] = nb
	return nb
}
