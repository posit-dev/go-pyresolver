// SPDX-License-Identifier: Apache-2.0 OR MIT

package provider

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/posit-dev/go-pyresolver/candidate"
	"github.com/posit-dev/go-pyresolver/index"
	"github.com/posit-dev/go-pyresolver/pep440set"
	"github.com/posit-dev/go-python-packaging/marker"
	"github.com/posit-dev/go-python-packaging/requirement"
	"github.com/posit-dev/go-python-packaging/version"
)

// Options configures one resolution.
type Options struct {
	// Environment is the single concrete marker environment every PEP 508
	// marker is evaluated in. RFD 0001 defers universal (environment-
	// independent) resolution, so this is one target, not a set.
	//
	// Build it with marker.EnvironmentFromTarget rather than as a struct
	// literal: a literal zero-fills the fields it omits, which turns
	// python_version into "" and silently flips the answer of any marker that
	// mentions it.
	Environment marker.Environment

	// PythonVersion is the interpreter the Python() package is pinned to.
	//
	// Carried separately from Environment because the interpreter-as-package
	// model needs a parsed version.Version and Environment holds marker
	// variables as strings. It must agree with Environment's
	// python_full_version; checking that is the caller's job (see the resolver
	// package), since Options alone cannot tell a deliberate override from a
	// mistake.
	PythonVersion version.Version

	// Policy orders the admissible versions of a package. Nil means
	// candidate.Newest.
	//
	// It ranks and never filters -- see candidate.Rank. Candidates walks the
	// ranking and stops at the first usable version, so a version a Policy
	// dropped would be UNREACHABLE rather than merely last, and a package whose
	// only usable version the Policy disliked would be reported as having
	// nothing available at all.
	Policy candidate.Policy

	// RankMemo, when set, shares ranked version lists with other Providers.
	// Off by default; see RankMemo for when it is safe.
	RankMemo *RankMemo

	// Prereleases names the packages whose pre-release versions may be
	// offered. Build it with candidate.EnabledPrereleases, ONCE, before
	// solving: the solver caches derivations on the assumption that the facts
	// behind them do not move.
	Prereleases candidate.PrereleaseSet

	// PrereleaseIfNoFinal is uv's rule (if-necessary-or-explicit): a pre-release
	// of a package is a candidate only when the package is in Prereleases, some
	// requirement in the solve (root or a selected package's) names a pre-release
	// of it, or it publishes no final release at all. Yanked finals count as
	// final releases (see barsPrereleases). Off by default, which keeps the
	// pre-releases as candidates ranked after every final.
	PrereleaseIfNoFinal bool

	// ExtraEdgeOnly makes a requirement that names extras depend on the extra
	// packages only, not also on the base package: each extra already depends
	// on its base at the same version. Off by default.
	ExtraEdgeOnly bool

	// MarkExact sets Dependency.Exact on each dependency that allows exactly
	// one version, which go-pubgrub reads only when Solver.OwnOrder is on.
	// Off by default.
	MarkExact bool

	// Requirements are the caller's own requirements: what the resolution is
	// being asked for. They become the root package's dependencies.
	//
	// Names may be passed exactly as parsed; they are canonicalized here.
	Requirements []requirement.Requirement

	// RootVersion is the synthetic version of the root package. The zero value
	// means version 0.
	//
	// Exposed only because a caller embedding this in a larger graph may want
	// the root to carry a meaningful version; nothing in resolution depends on
	// what it is.
	RootVersion version.Version

	// WheelTags rejects versions that publish nothing installable on the target.
	// Nil leaves tag filtering off, and so does an index whose tag data is
	// incomplete. See WheelTagFilter.
	WheelTags *WheelTagFilter

	// YankExemptTransitivePins also lets a yanked version through when a
	// selected package's own requirement pins it with `==` and no wildcard, as
	// pip does. Root pins exempt either way. Default false, which matches uv.
	//
	// The exemption is per version (`foo==1.0` never exempts 1.1), a range never
	// exempts, and `===` cannot exempt transitively because pep440set cannot
	// express it. The resolver drives this over several solves; see NextSolve.
	YankExemptTransitivePins bool

	// NoDependerRuns turns off Depender runs (see widenDepender). Default false:
	// they change how many rounds a solve takes, not its answer.
	NoDependerRuns bool
}

// Provider implements solver.Provider[Package, pep440set.Set].
//
// One Provider serves one resolution. It is not safe for concurrent use, which
// matches go-pubgrub's Solver.
type Provider struct {
	// ctx is stored, which is normally a smell, and is forced here rather than
	// chosen: solver.Provider's methods take no context.Context, and
	// index.MetadataIndex requires one on every call. The alternatives are
	// worse -- a background context would make a resolution uncancellable, and
	// widening the solver interface would push a Python-specific concern into
	// a deliberately language-agnostic package. A Provider is created per
	// resolve and never outlives it, so the usual hazard (a context captured in
	// a long-lived struct outliving the request it belongs to) does not arise.
	ctx context.Context

	index index.MetadataIndex
	opts  Options

	// unusable holds the reasons versions could not be used, in first-seen
	// order, and recorded is the dedupe key set behind it. See Provider.record.
	unusable []Unusable
	recorded map[string]bool

	// extraRequests holds every requester -> package[extra] edge seen while
	// expanding requirements, and extraRequestsSeen is its dedupe key set. See
	// recordExtraRequest. This is what was ASKED for, independent of whether
	// the target version ends up declaring the extra -- resolver.Resolve
	// filters it against the final solution to build Resolution.MissingExtras.
	extraRequests     []ExtraRequest
	extraRequestsSeen map[string]bool

	// undeclaredExtras holds each (package, version, extra) this Provider found
	// not declared, and undeclaredExtrasSeen is its dedupe key set. See
	// recordUndeclaredExtra.
	undeclaredExtras     []UndeclaredExtra
	undeclaredExtrasSeen map[string]bool

	// ranked memoizes candidate.Rank over a package's FULL version list, so the
	// sort is paid once per package per resolution rather than once per
	// Candidates call. See rankedVersions.
	ranked map[index.PackageName][]version.Version

	// all is the unranked index list per package and asc the same in version
	// order; nbrs holds memoized neighbour reads and depCalls counts Dependencies
	// calls per package. See widenDepender.
	all      map[index.PackageName][]version.Version
	asc      map[index.PackageName][]version.Version
	nbrs     map[nbrKey]neighbour
	built    map[nbrKey]builtDeps
	depCalls map[Package]int

	// namedPre holds the packages some selected package's requirement names a
	// pre-release of. Under PrereleaseIfNoFinal it lifts the bar on them. Shared
	// with the next provider of a yank re-solve.
	namedPre map[index.PackageName]bool

	// tagFilter is whether this resolution may reject a version for its wheel
	// tags: a caller-supplied filter AND an index whose tag data is complete.
	//
	// Settled once at construction rather than asked per candidate, because both
	// inputs are fixed for the life of a Provider -- and because a per-candidate
	// call to WheelTagsComplete on a MultiIndex would walk its sources on every
	// admission test.
	tagFilter bool

	// tagCompat caches IsCompatible per raw wheel tag: the same few strings recur
	// across thousands of versions, and parsing one costs about ten allocations.
	// No lock: a Provider is used by one goroutine, as documented.
	tagCompat map[string]bool

	// yankFilter is whether this resolution may reject a version for being
	// yanked: an index whose yank data is complete. Settled once, same
	// reasoning as tagFilter.
	yankFilter bool

	// rootYankPins is the per-package set of root `==`/`===` specifiers that
	// exempt a yanked version from rejection. See rootYankPins and yankExempt.
	rootYankPins map[index.PackageName][]version.Specifier

	// yank holds the transitive-pin state. Nil unless
	// Options.YankExemptTransitivePins is set and the index captures yanks.
	yank *yankState

	// yankedOffered holds the yanked versions usable let through.
	yankedOffered map[yankKey]bool
}

// New returns a Provider for one resolution.
//
// ctx bounds the whole resolve: every index call the solver provokes is made
// with it. See Provider.ctx for why it is stored rather than passed.
func New(ctx context.Context, idx index.MetadataIndex, opts Options) *Provider {
	if opts.RootVersion.String() == "" {
		opts.RootVersion = version.MustParse("0")
	}
	p := &Provider{
		ctx:                  ctx,
		index:                idx,
		opts:                 opts,
		recorded:             make(map[string]bool),
		extraRequestsSeen:    make(map[string]bool),
		undeclaredExtrasSeen: make(map[string]bool),
		ranked:               make(map[index.PackageName][]version.Version),
		all:                  make(map[index.PackageName][]version.Version),
		asc:                  make(map[index.PackageName][]version.Version),
		nbrs:                 make(map[nbrKey]neighbour),
		built:                make(map[nbrKey]builtDeps),
		depCalls:             make(map[Package]int),
		namedPre:             make(map[index.PackageName]bool),
		tagFilter:            tagFilteringEnabled(idx, opts.WheelTags),
		tagCompat:            make(map[string]bool),
		yankFilter:           index.YanksCaptured(idx),
		rootYankPins:         rootYankPins(opts.Requirements, opts.Environment),
		yankedOffered:        make(map[yankKey]bool),
	}
	if opts.YankExemptTransitivePins && p.yankFilter {
		p.yank = newYankState(nil)
	}
	return p
}

// Candidates implements solver.Provider.
//
// # found must be true exactly when something usable is in range
//
// go-pubgrub treats found == false as "no version of this package lies within
// this range" and derives an incompatibility from it. So a version that
// genuinely cannot be used must not make found true, and a version that is
// merely undesirable must. That asymmetry is why admission
// (candidate.PrereleaseSet) and ranking (candidate.Policy) are separate types
// rather than one predicate.
//
// Because it is existence and not cardinality, this stops TESTING at the first
// usable version. That is what keeps the METADATA cost proportional to the
// packages actually decided rather than to every version in range: certifi has 65
// published versions and no dependencies at all, and an exact count read every one
// of them on each of the two rounds the solver asked about it, 131 metadata reads
// in all. Answering existence instead takes 3.
//
// ⚠️ The WALK is a different matter and is not short-circuited: rank is the
// in-range count, so every version is still tested against allowed even after best
// is settled. That is O(all versions) per call by construction, and it is why
// pep440set.Set.Contains is 28.6% of this call in the current profile. An earlier
// draft of this paragraph said the cost was proportional to packages decided
// without that qualification, which was true only of the metadata reads.
//
// # rank is the in-range count, taken BEFORE usability is tested
//
// rank only orders which package the solver works on next. go-pubgrub documents it
// as a hint it only ever COMPARES, and is explicit that nothing requires it to be a
// count, an upper bound, or non-negative.
//
// ⚠️ Being an upper bound is therefore THIS provider's own choice, not an upstream
// obligation, and the difference matters when reading the differential: the
// under-count check there enforces a rule we impose on ourselves. We choose it
// because under-counting is the one direction with a cost — it would make the
// solver prefer this package over one that genuinely has fewer candidates, and the
// heuristic exists to do the opposite. The in-range count before usability
// filtering satisfies it for free, because that list has to be built anyway.
//
// Do not be tempted to make it exact. An exact rank means testing every version
// in range, which is the entire cost this design exists to avoid, in service of a
// heuristic that go-pubgrub and both prose sources agree is not
// correctness-bearing.
//
// ⚠️ Nor should it be a constant. Reporting a flat 1 is legal and disables the
// heuristic, and that is not free: measured against a production snapshot it
// silently changed which of several legal resolutions was found. The in-range
// count reproduces the exact-count search order on everything measured.
//
// # ⚠️ Rank BEFORE the usability walk, not after
//
// The version this hands back must be the same one an exact implementation would
// have chosen -- the highest-ranked USABLE version -- and the order of these two
// steps is what makes that true. candidate.Rank is a stable sort over a pairwise
// Less, so it orders a subset consistently with the superset it came from;
// therefore the first usable version in ranked order is the same version as
// Rank(usable-only)[0]. Filter first and rank the survivors and you get the same
// answer at full enumeration cost; rank first and stop early and you get it
// cheaply. Test usability first and rank after, and there is nothing left to stop
// early on.
//
// ⚠️ The FULL version list is what gets ranked, not the in-range one, which
// applies that same identity one level up: the in-range members of Rank(all), in
// that order, are Rank(in-range). Ranking the superset is what makes the order
// memoizable across calls at all -- the in-range list is a function of the
// caller's allowed set and would key a memo on caller-supplied input. See
// rankedVersions.
//
// Discarding the versions outside allowed while walking that order is separately
// what guarantees best lies inside allowed, which the solver refuses to trust.
//
// # Cost
//
// Ranking, not metadata, is what this call costs. Measured warm against a
// production snapshot with the found/rank walk in place, candidate.Rank was 83%
// of Candidates on the benchmark's app-set entry and 85% on wide-versions, while
// the usability walk the found/rank change had just optimized was 1.7% and 0.6%.
// The solver re-asks about a package on every round it reconsiders it -- app-set
// provokes 87 Versions() calls over 18 distinct packages -- and each of those
// re-sorted from scratch.
//
// Two things fixed that, and they compose: the ranked list is memoized per
// package for the life of this Provider, and candidate.Rank detects an input
// already in (or exactly counter to) Policy order in one linear pass instead of
// sorting it. The second matters because index.RSFIndex returns versions
// ASCENDING and the default Newest policy wants them descending, which is
// sort.SliceStable's worst case. Together, warm resolution of the benchmark
// corpus fell 1.4x to 11.8x. See resolver/bench_test.go, which carries the
// per-entry table and is the single place those numbers are maintained.
func (p *Provider) Candidates(pkg Package, allowed pep440set.Set) (pep440set.Set, bool, int, error) {
	switch pkg.Kind {
	case KindRoot:
		return singleVersion(p.opts.RootVersion, allowed)
	case KindPython:
		return singleVersion(p.opts.PythonVersion, allowed)
	case kindYankPermit, kindYankNeed:
		return p.virtualCandidates(allowed, pkg)
	}

	ranked, err := p.rankedVersions(pkg)
	if err != nil {
		return pep440set.Empty(), false, 0, err
	}

	// ONE walk of the pre-ranked list does both jobs: it counts the in-range
	// versions (rank) and finds the first usable one (best). No in-range slice is
	// materialized, and nothing is ordered HERE -- rankedVersions did that once
	// for this package, on whichever call reached it first.
	//
	// ⚠️ An index failure on a LOWER-ranked version is no longer always seen.
	//
	// usable returns an error rather than false when the index cannot answer, and
	// that error aborts the resolve on purpose -- an outage must not be reported as
	// "no such version". That is unchanged for every version this walk reaches. But
	// the walk stops testing at the first usable version, so a broken older release
	// is not examined unless backtracking narrows the range down to it.
	//
	// So an index that is broken for one old version now resolves successfully where
	// it used to abort, and whether the failure surfaces became path-dependent. That
	// is arguably the better behaviour -- an unreadable release nobody would have
	// chosen is a poor reason to fail a resolve -- but it IS a change, and it is not
	// a weakening of the rule the error path exists for: nothing is being reported as
	// unavailable on the strength of an outage. It is simply not being looked at.
	var (
		best                             version.Version
		found                            bool
		finalsInRange, prereleaseInRange int
	)
	for _, v := range ranked {
		// The cheap half of admission is range alone now: rankedVersions already
		// ordered pre-releases after finals for a package that is not enabled, so
		// nothing needs skipping here -- the fallback is a ranking effect, not an
		// admission one. See candidate.PrereleaseSet.
		if !allowed.Contains(v) {
			continue
		}
		if v.IsPreRelease() {
			prereleaseInRange++
		} else {
			finalsInRange++
		}
		if found {
			// best is settled; the rest of the walk only counts, which costs no
			// metadata read.
			continue
		}
		ok, err := p.usable(pkg, v)
		if err != nil {
			return pep440set.Empty(), false, 0, err
		}
		if ok {
			best, found = v, true
		}
	}
	if !found {
		// Every in-range version was rejected, so nothing is available. This is the
		// one case that still costs a full usability walk -- and it is unavoidable,
		// because "nothing here is usable" cannot be established without checking
		// everything.
		return pep440set.Empty(), false, 0, nil
	}
	// rank counts finals only when there are any, and pre-releases otherwise --
	// NOT their sum -- so a package's rank does not grow just because it also
	// publishes pre-releases the walk above would never prefer while a final is
	// usable. See the package's pre-release fallback in rankedVersions; without
	// this every package with pre-releases would report a larger rank than
	// before this change, for a reason unrelated to it, and could shift the
	// solver's package order (TestResolutionTranscriptMatchesGolden).
	rank := finalsInRange
	if rank == 0 {
		rank = prereleaseInRange
	}
	return pep440set.Exactly(best), true, rank, nil
}

// rankedVersions returns pkg's full published version list in Policy order,
// memoized for the life of this Provider.
//
// # Why the memo is here rather than in the index
//
// The solver asks about the same package on every round it reconsiders it --
// app-set provokes 87 Versions() calls across 18 distinct packages, a reuse
// factor of 4.8 -- and every one of those calls used to re-sort. The distinct
// count is not an estimate: after this memo, `versions/op` on the benchmark IS
// the number of distinct names, because each one triggers exactly one call, and
// TestCandidatesAgreeAcrossRepeatedCallsWithDifferentRanges asserts that equality
// through a counting index rather than deriving it.
//
// Sorting is where the time went: measured warm against a production snapshot,
// candidate.Rank was 83% of Candidates on app-set and 85% on wide-versions,
// against 1.7% and 0.6% for the usability walk the found/rank change had just
// optimized. See resolver/bench_test.go.
//
// Ranking the FULL list rather than the in-range one is what makes it memoizable
// at all: the in-range list is a function of the caller's allowed set, and a memo
// keyed by that would be keyed on caller-supplied input and grow without bound.
// This one is keyed by package name and is bounded by the closure of a single
// resolution.
//
// # ⚠️ Why this memo is on the PROVIDER and not on the index
//
// ⚠️ HISTORICAL as of go-python-packaging v0.6.0. This used to read: a
// version.Version must not be shared between goroutines even for reads, because
// Version.Compare padded a release segment with append into spare capacity that a
// by-value copy still shared -- so a memo of parsed versions had to sit on a
// Provider, which serves one resolution and is documented as unsafe for
// concurrent use, and moving it onto a shared index would reintroduce the race in
// full.
//
// THAT IS NO LONGER TRUE. v0.6.0 pads into a fresh slice, index.RSFIndex now
// memoizes parsed versions on the strength of it, and this memo COULD move onto
// the index, where the ranked list would survive across resolutions rather than
// only within one. It is deliberately not part of the parsed-version memo's
// change, because a second effect would confound that one's measurement.
//
// candidate.Rank is the only work moving the memo up would save, and only ACROSS
// resolutions, since within one this memo already runs it once per package. On
// the tree that took the parsed-version memo, warm wide-versions against the
// production snapshot, rankedVersions is 27.5% of resolver.Resolve's cumulative
// cost and candidate.Rank inside it is 17.4% -- so that is the shape of the
// opportunity and 17.4% is its ceiling.
//
// ⚠️ Treat that as a pointer, not a promise, and RE-PROFILE before acting on it.
// An earlier draft of this comment quoted a residual profile naming a pep440set
// frame that c006d47 then deleted, so it advertised a cost that no longer existed
// in a function that no longer existed. A profile is a fact about one tree.
//
// ⚠️ Whoever takes it owns the retention question, and it is bigger here than for
// the parsed list: a ranked list is per package too, and an index is long-lived
// where a Provider is discarded.
//
// Until then the memo stays here, and being per-resolution it is bounded twice
// over: one entry per package the resolution reaches, and the whole Provider is
// discarded when the resolve ends.
//
// # ⚠️ Three things this narrows, none of them free
//
// Memoizing a call means the call stops happening, and three behaviours rode on
// it. None is a correctness defect; all three are changes, and an undocumented
// change is the one that surprises someone later.
//
//   - RETAINED MEMORY. This holds the parsed version list of every package the
//     closure reaches for the whole resolution, where those were previously
//     transient garbage -- so the obvious worry is that it trades allocation
//     churn for a higher high-water mark, and total allocation (B/op) cannot
//     answer that because it is cumulative rather than peak.
//
//     ⚠️ MEASURED, and it goes the OTHER way: peak heap FELL, by 3.0x to 7.3x.
//     app-set's peak-over-baseline went 53.9 MB to 7.4 MB and wide-versions'
//     56.2 MB to 18.6 MB, reproducible across three runs a side. An earlier
//     draft of this note asserted the trade-off as though it were established;
//     it was a prediction, and it was wrong.
//
//     The reason is that the churn it removes was never short-lived. The old
//     path allocated a fresh in-range slice AND a fresh Rank copy on every one
//     of app-set's 87 calls, and those pile up within a GC cycle; the memo holds
//     one list per package -- 18 of them -- and the in-range slice is gone
//     entirely. Fewer live bytes, not more. See resolver.TestPeakHeapDuringOneResolve,
//     which is a SAMPLED maximum and therefore a floor on the true peak.
//
//   - CANCELLATION. index.Versions checks ctx.Err(), so before this every
//     Candidates call had a cancellation checkpoint even when nothing was in
//     range. Now a memoized call for a package with no in-range versions reaches
//     no index method at all. Any call that gets as far as usable still checks,
//     and the solver's loop is bounded by MaxRounds, so a cancelled resolve still
//     terminates -- but it can now take longer to notice.
//
//   - A TRANSIENT Versions() FAILURE after a first success is unobservable for
//     that package. This is a sibling of the caveat on Candidates about index
//     failures on lower-ranked versions, and a different one: that caveat is
//     about versions never examined, this is about a package never re-read.
func (p *Provider) rankedVersions(pkg Package) ([]version.Version, error) {
	if r, ok := p.ranked[pkg.Name]; ok {
		return r, nil
	}

	if e := p.opts.RankMemo.load(pkg.Name); e != nil {
		return p.adopt(pkg.Name, e), nil
	}

	all, err := p.index.Versions(p.ctx, pkg.Name)
	if err != nil {
		if errors.Is(err, index.ErrPackageNotFound) {
			// Not an error: an unknown name is something the solver explains
			// through the derivation graph, and aborting the resolve over it
			// would replace a good report with a bad one. Memoized as empty so a
			// name the solver asks about repeatedly is looked up once.
			p.ranked[pkg.Name] = nil
			return nil, nil
		}
		// Anything else -- a transport failure, a corrupt snapshot -- is NOT
		// "no such version". Reporting it as unavailable would let the resolver
		// quietly settle on an older version, or blame the user's constraints
		// for an outage. NOT memoized: a failure is not an answer.
		return nil, fmt.Errorf("provider: versions of %s: %w", pkg, err)
	}

	// ⚠️ Ranking the superset and filtering after is the same identity the walk
	// already rested on, applied one level up. candidate.Rank is a stable sort over
	// a pairwise Less, so it orders a subset consistently with the superset it came
	// from; therefore the in-range members of Rank(all), in that order, are exactly
	// Rank(in-range). Composed with the existing argument -- the first usable
	// version of a ranked list is the same version as Rank(usable-only)[0] -- best
	// is unchanged. provider/differential_test.go checks that against the exact
	// reference rather than leaving it as an argument.
	p.all[pkg.Name] = all
	r := candidate.Rank(pkg.Name, all, p.opts.Policy)
	if e := p.opts.RankMemo.store(pkg.Name, all, r); e != nil {
		return p.adopt(pkg.Name, e), nil
	}
	r = finalsFirst(pkg.Name, r, p.opts.Prereleases)
	if p.barsPrereleases(pkg.Name, r) {
		r = finalsOnly(r)
	}
	p.ranked[pkg.Name] = r
	return r, nil
}

// adopt takes a shared memo entry as name's list, applying this provider's
// PrereleaseIfNoFinal view of it.
func (p *Provider) adopt(name index.PackageName, e *rankEntry) []version.Version {
	p.all[name] = e.all
	r := e.ranked
	switch {
	case p.barsGiven(name, e.hasFinal):
		r = e.finalsOnly()
	case !p.opts.Prereleases[name] && e.hasPre:
		r = e.finalsFirstView(name)
	}
	p.ranked[name] = r
	return r
}

// finalsFirst stably moves the pre-releases of a package that is not enabled
// to the end of an already-ranked list, leaving everything else untouched.
//
// This is the pip/uv in-range fallback (candidate.PrereleaseSet's doc
// comment), implemented as ranking rather than admission so the enabled set
// can stay fixed for the whole resolution: candidate.Rank is a stable sort,
// so this partition preserves Policy order within each half, and for an
// enabled package (Admits true for every version) it is a no-op.
func finalsFirst(pkg index.PackageName, ranked []version.Version, prereleases candidate.PrereleaseSet) []version.Version {
	// In place: ranked must be a private copy (Rank's output is). Only the
	// moved pre-releases are copied aside.
	var after []version.Version
	n := 0
	for _, v := range ranked {
		if prereleases.Admits(pkg, v) {
			ranked[n] = v
			n++
		} else {
			after = append(after, v)
		}
	}
	copy(ranked[n:], after)
	return ranked
}

// barsPrereleases reports whether, under PrereleaseIfNoFinal, the pre-releases
// of name are not candidates: the package is not enabled, no requirement seen
// so far names one of its pre-releases, and it has a final release.
//
// all is the unfiltered index list, so a yanked final counts as a final release.
func (p *Provider) barsPrereleases(name index.PackageName, all []version.Version) bool {
	hasFinal := false
	for _, v := range all {
		if !v.IsPreRelease() {
			hasFinal = true
			break
		}
	}
	return p.barsGiven(name, hasFinal)
}

// barsGiven is barsPrereleases when the caller already knows whether a final exists.
func (p *Provider) barsGiven(name index.PackageName, hasFinal bool) bool {
	if !p.opts.PrereleaseIfNoFinal || p.opts.Prereleases[name] || p.namedPre[name] {
		return false
	}
	return hasFinal
}

// RankMemo shares each package's Policy-ranked version list between Providers,
// so repeated solves do not rank the same package again.
//
// Sharing contract. An entry holds only what depends on the index's version
// list for the package and on Policy: the list, in Policy order, and whether it
// has a final and a pre-release. Everything that depends on the solve
// (Prereleases, which derives from the root requirements, PrereleaseIfNoFinal
// and the pre-releases named so far) is applied per Provider on adoption, from
// the shared list, and never stored. So solves with different roots or
// Prereleases may share a memo.
//
// ONLY share one when every solve sees the same version list for a package and
// the same Policy: the first list stored for a name is served to all later
// users. A per-solve version filter breaks that. The shared lists are
// read-only. Safe for concurrent use.
type RankMemo struct{ m sync.Map }

type rankEntry struct {
	all, ranked []version.Version
	hasFinal    bool
	hasPre      bool

	onceOnly sync.Once
	only     []version.Version

	onceFirst sync.Once
	first     []version.Version
}

func (e *rankEntry) finalsOnly() []version.Version {
	e.onceOnly.Do(func() { e.only = finalsOnly(e.ranked) })
	return e.only
}

// finalsFirstView is ranked with pre-releases moved last, for a package whose
// pre-releases are not enabled. Built once, from a copy.
func (e *rankEntry) finalsFirstView(name index.PackageName) []version.Version {
	e.onceFirst.Do(func() {
		c := make([]version.Version, len(e.ranked))
		copy(c, e.ranked)
		e.first = finalsFirst(name, c, candidate.PrereleaseSet{})
	})
	return e.first
}

func (m *RankMemo) load(name index.PackageName) *rankEntry {
	if m == nil {
		return nil
	}
	if e, ok := m.m.Load(name); ok {
		return e.(*rankEntry)
	}
	return nil
}

// store keeps all and ranked unless another solve stored a list first, and
// returns the entry that won (nil on a nil memo).
func (m *RankMemo) store(name index.PackageName, all, ranked []version.Version) *rankEntry {
	if m == nil {
		return nil
	}
	e := &rankEntry{all: all, ranked: ranked}
	for _, v := range ranked {
		if v.IsPreRelease() {
			e.hasPre = true
		} else {
			e.hasFinal = true
		}
	}
	got, _ := m.m.LoadOrStore(name, e)
	return got.(*rankEntry)
}

// prereleaseNames lists, under PrereleaseIfNoFinal, each package reqs name a
// pre-release of, in order. It depends only on reqs and the environment, so
// buildDeps can memoize it in place of the requirements.
func (p *Provider) prereleaseNames(reqs []requirement.Requirement, active []string) []index.PackageName {
	if !p.opts.PrereleaseIfNoFinal {
		return nil
	}
	var names []index.PackageName
	for _, r := range reqs {
		if r.Specifiers.PreReleases() != version.PreReleasesInclude || !r.Marker.Evaluate(p.opts.Environment, active) {
			continue
		}
		names = append(names, index.NewPackageName(r.Name))
	}
	return names
}

// notePre records names as packages a selected requirement names a pre-release
// of. A newly named package drops its memoized ranking so the next Candidates
// call sees the pre-releases.
func (p *Provider) notePre(names []index.PackageName) {
	for _, name := range names {
		if !p.namedPre[name] {
			p.namedPre[name] = true
			delete(p.ranked, name)
		}
	}
}

// finalsOnly returns ranked without its pre-releases, in order.
func finalsOnly(ranked []version.Version) []version.Version {
	out := make([]version.Version, 0, len(ranked))
	for _, v := range ranked {
		if !v.IsPreRelease() {
			out = append(out, v)
		}
	}
	return out
}

// singleVersion answers for a package with exactly one version and no index
// behind it: the root and the interpreter.
func singleVersion(v version.Version, allowed pep440set.Set) (pep440set.Set, bool, int, error) {
	if !allowed.Contains(v) {
		return pep440set.Empty(), false, 0, nil
	}
	return pep440set.Exactly(v), true, 1, nil
}

// Usable reports whether the project name at v could be picked by the solver in
// this provider's environment: metadata readable, wheel tags compatible, not
// yanked, dependencies parseable, and Requires-Python admitting the interpreter.
// The first four are usable itself; the last the solver finds as a conflict with
// the interpreter package, which is the one test usable does not make. A non-nil
// error means the index could not answer, not that v is unusable.
func (p *Provider) Usable(name index.PackageName, v version.Version) (bool, error) {
	pkg := Project(name)
	meta, reason, kind, err := p.metadata(pkg, v)
	if err != nil {
		return false, err
	}
	ok, err := p.usableFrom(pkg, v, meta, reason, kind)
	if !ok || err != nil {
		return false, err
	}
	dep, skip, _ := interpreterDependency(meta)
	return skip || dep.Allowed.Contains(p.opts.PythonVersion), nil
}

// usable reports whether pkg at v can be offered to the solver.
//
// It answers by doing exactly the work Dependencies would do and discarding the
// result. That is deliberate: every version this admits is one Dependencies
// must then succeed on, and computing usability a second, cheaper way is how
// the two drift apart -- leaving the solver holding a decision whose
// dependencies then fail, which surfaces as an aborted resolve rather than as
// the conflict it really is.
//
// The wheel-tag and yank tests are the things here Dependencies does not do,
// and both are safe in that direction only: they can reject a version
// Dependencies would have answered for, never admit one Dependencies would
// fail on. Anything added here that could go the other way breaks the
// invariant above.
//
// # Where the wheel-tag test sits, and why it is here rather than earlier
//
// Immediately after the metadata read and BEFORE marker evaluation and
// requirement parsing. Both halves of that matter:
//
//   - Not earlier. Tags ride the dependency blob, so reading them is reading
//     metadata; putting the test in Candidates' cheap filter would make that
//     filter's "no metadata and no I/O" promise false.
//   - Not later. A version rejected for its tags must not pay full marker
//     evaluation, which is the most expensive thing this function does.
//
// ⚠️ A test asserting only the rejection OUTCOME passes with the check in the
// wrong place. TestWheelTagRejectionSkipsMarkerEvaluation is what pins the
// position.
func (p *Provider) usable(pkg Package, v version.Version) (bool, error) {
	meta, reason, kind, err := p.metadata(pkg, v)
	if err != nil {
		// An index that could not answer is NOT a version that cannot be used.
		// Recording it here would put an outage in the failure report as
		// though it were a fact about the package.
		return false, err
	}
	return p.usableFrom(pkg, v, meta, reason, kind)
}

// usableFrom is usable once the metadata read is in hand.
func (p *Provider) usableFrom(
	pkg Package, v version.Version, meta index.PackageMetadata, reason string, kind UnusableKind,
) (bool, error) {
	var err error
	if reason != "" {
		p.record(pkg, v, reason, kind, false)
		return false, nil
	}

	if reason, rejected := p.rejectedForWheelTags(meta); rejected {
		kind := KindNoCompatibleWheel
		if len(meta.WheelTags) == 0 {
			kind = KindNoDistributions
		}
		p.record(pkg, v, reason, kind, false)
		return false, nil
	}

	if p.yankFilter && meta.Yanked && !p.yankExempt(pkg, v) && !p.yank.permitted(pkg.Name, v) {
		p.record(pkg, v, yankedReason(p.yank.refusedPinners(pkg.Name, v)), KindYanked, false)
		return false, nil
	}
	if p.yankFilter && meta.Yanked {
		// Remembered so YankedPins can report it without a second read.
		p.yankedOffered[yankKeyOf(pkg.Name, v)] = true
	}

	_, reason, err = p.dependenciesFrom(pkg, v, meta)
	if err != nil {
		return false, err
	}
	if reason != "" {
		p.record(pkg, v, reason, KindOther, false)
		return false, nil
	}
	return true, nil
}
