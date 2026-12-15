// SPDX-License-Identifier: Apache-2.0 OR MIT

package resolver

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/posit-dev/go-pubgrub/solver"
	"github.com/posit-dev/go-pyresolver/candidate"
	"github.com/posit-dev/go-pyresolver/index"
	"github.com/posit-dev/go-pyresolver/pep440set"
	"github.com/posit-dev/go-pyresolver/provider"
	"github.com/posit-dev/go-python-packaging/marker"
	"github.com/posit-dev/go-python-packaging/requirement"
	"github.com/posit-dev/go-python-packaging/version"
)

// defaultMaxRounds bounds the solver's main loop when Options.MaxRounds is zero.
//
// It is a safety valve rather than a tuning knob. go-pubgrub documents that
// termination of the OUTER loop is asserted rather than derived, and offers
// MaxRounds as the place to put a bound when the input cannot be trusted.
// requires_dist is exactly that: arbitrary text published by third parties.
// A resolution that hits this bound fails loudly instead of hanging.
//
// Unexported: this package's supported surface is Resolve, ResolveFirst,
// FirstSolve, Options, Resolution, ResolutionError, MissingExtra, YankedPin,
// UpgradeReport and Requester, and a consumer that wants a specific bound sets one.
const defaultMaxRounds = 10_000

// Options configures one resolution.
type Options struct {
	// RankMemo, when set, shares ranked version lists across solves. Off by
	// default. Share one only when every solve sees the same version list per
	// package and uses the same Policy; roots and pre-release settings may differ.
	// See provider.RankMemo.
	RankMemo *provider.RankMemo

	// Environment is the single concrete marker environment every PEP 508
	// marker is evaluated in. RFD 0001 defers universal (environment-
	// independent) resolution, so this is one target, not a set. Required.
	//
	// Build it with marker.EnvironmentFromTarget rather than as a struct
	// literal: a literal zero-fills the fields it omits, which turns
	// python_version into "" and silently flips the answer of any marker that
	// mentions it. Resolve refuses an Environment carrying no
	// python_full_version for that reason.
	Environment marker.Environment

	// PythonVersion is the interpreter the resolution targets. Required, and it
	// MUST agree with Environment's python_full_version.
	//
	// It is carried separately because the interpreter-as-package model needs a
	// parsed version.Version while Environment holds marker variables as
	// strings. Two sources of truth for the interpreter is how a resolution
	// silently targets one Python while evaluating markers for another, so
	// Resolve compares them before doing anything else.
	PythonVersion version.Version

	// Policy orders the admissible versions of a package, deciding which one
	// the solver tries first. Nil means candidate.Newest.
	//
	// A Policy ranks and never filters: it cannot make a version unavailable.
	// See candidate.Rank.
	Policy candidate.Policy

	// AllowPrerelease names packages whose pre-releases are ranked alongside
	// their final releases, rather than only after every final release in
	// range. Names must already be canonical (build them with
	// index.NewPackageName).
	//
	// Unless PrereleaseIfNoFinal is on, every package's pre-releases are still
	// offered as a fallback when no final release in range is usable, whether
	// or not it is named here -- see candidate.PrereleaseSet. This only affects
	// a package where a final IS usable: named here, its newest pre-release can
	// still beat an older final; not named, the final wins regardless of
	// version order. With PrereleaseIfNoFinal on, naming a package here is one
	// of the ways its pre-releases stay candidates at all.
	//
	// A package that a ROOT requirement names a pre-release of -- ">=2.0rc1" --
	// is enabled without being listed here. A requirement of a selected
	// package does not rank pre-releases alongside finals; it only lifts the
	// PrereleaseIfNoFinal bar.
	AllowPrerelease []index.PackageName

	// MaxRounds bounds the solver's main loop. Zero means 10,000.
	//
	// It is a safety valve, not a tuning knob: go-pubgrub documents that
	// termination of the OUTER loop is asserted rather than derived, and
	// requires_dist is arbitrary text published by third parties. A resolution
	// that hits the bound fails loudly instead of hanging.
	MaxRounds int

	// MaxConflicts bounds how many conflicts one solve may resolve before it
	// gives up. Zero means no bound, so MaxRounds is the only limit. The error
	// satisfies errors.Is(err, solver.ErrMaxConflicts) and its text starts
	// "solver: gave up after ". With UpgradeRoots, each re-solve gets the same cap.
	MaxConflicts int

	// WheelTags rejects versions that publish nothing installable on the target:
	// wheels that cannot run here, and no source distribution to fall back to.
	// Nil leaves tag filtering off.
	//
	// ⚠️ Two things silently leave it off even when set, and both are correct.
	// A filter with no Matcher filters nothing, and so does an index whose wheel
	// tag data is incomplete -- on a partially derived corpus, "no compatible tag"
	// cannot be told apart from "tags never derived", so filtering would reject
	// installable packages. As of 2026-09 the production PyPI snapshot is in that
	// state.
	//
	// ⚠️ Compile ONE filter per environment cell. Resolving several targets
	// against one shared index is the intended use, and a filter reused across
	// cells answers the first cell's question under the second cell's name.
	WheelTags *provider.WheelTagFilter

	// YankExemptTransitivePins lets a yanked version be selected when a
	// selected package's own requirement pins it with `==` and no wildcard, as
	// pip does. A root `==` pin always exempts; this adds the transitive case.
	// Default false, which matches uv: a transitive pin to a yanked version
	// fails with provider.KindYanked, and so does a range in either mode.
	//
	// A transitive `===` never exempts: pep440set cannot express it, so a
	// requirement using it fails as unrepresentable. Resolution.YankedPins
	// lists what was selected this way. With it on, a resolution can take more
	// than one solve.
	YankExemptTransitivePins bool

	// The options below are opt-in solver settings. Each is off (zero) by
	// default, and with all of them off a resolution is exactly what it was
	// before they existed. They can change which of several valid answers the
	// solver finds first, so a pin may move when one is turned on.

	// MergeDependencies, RunningSatisfier, StoredKeys, StableDiscovery,
	// OwnOrder, ClashThreshold, ClashFirst, ClashDeferInvolved and ClashSpareRequested
	// set the go-pubgrub Solver field of the same name. See go-pubgrub for what each
	// one does. ClashDeferInvolved and ClashSpareRequested only have an effect with a
	// positive ClashThreshold. ClashSpareRequested keeps the requested packages (and
	// the interpreter) out of the clash order; with ExtraEdgeOnly, a requested
	// foo[bar] spares only the extra node, not base foo.
	MergeDependencies   bool
	RunningSatisfier    bool
	StoredKeys          bool
	StableDiscovery     bool
	OwnOrder            bool
	ClashThreshold      int
	ClashFirst          bool
	ClashDeferInvolved  bool
	ClashSpareRequested bool

	// PrereleaseIfNoFinal drops a package's pre-releases from the candidates
	// when it has a final release, unless AllowPrerelease names it or some
	// requirement in the solve -- the root's, or that of any selected package
	// -- names a pre-release of it, as in uv. A yanked final release still
	// counts as a final release. Off by default: pre-releases stay candidates,
	// ranked after every final.
	//
	// A requirement from a package the solver later abandons still lifts the
	// bar for the rest of the solve.
	PrereleaseIfNoFinal bool

	// ExtraEdgeOnly makes a requirement that names extras depend on the extra
	// packages only, not also on the base package. Off by default.
	ExtraEdgeOnly bool

	// MarkExact tells the solver which dependencies allow exactly one version
	// (Dependency.Exact). It only matters with OwnOrder.
	MarkExact bool

	// UpgradeRoots, when above zero, runs a pass after the first solve that
	// tries to raise root requirements pinned well below the newest version
	// their own specifiers allow. The value is the most extra resolutions it may
	// run; a resolution can take more than one solver round when
	// YankExemptTransitivePins is set. Zero (the default) turns it off.
	//
	// "Newest" means the newest version the solver could pick in this
	// environment: versions with unreadable metadata, a Requires-Python that
	// excludes the interpreter, no compatible wheel, a yank or unusable
	// dependencies are not counted. Only a root at least one level behind (a
	// major, or a minor for a 0.x package; a higher epoch is one level or more)
	// is tried, so a root behind only in versions is left alone.
	//
	// The pass takes the root furthest behind, re-solves with that root floored
	// at the first usable version of the next level up, then tries the top level
	// and bisects, which assumes a level that fails means every higher one does
	// too; an upgrade that breaks that is missed. Ties are broken by name. An
	// answer is kept only if the sum of levels behind, then the sum of versions
	// behind, over all roots strictly drops. An answer that moves any root from
	// a final release to a pre-release, older or newer, is never kept. A failed
	// re-solve still spends budget. Every re-solve uses these same Options.
	//
	// It never fails a resolution: if the budget or ctx ends, or no re-solve
	// helps, the best complete answer so far is returned. Resolution.Upgrade
	// holds the first answer and whether time cut the pass short.
	UpgradeRoots int

	// UpgradeTimeFactor, when above zero, bounds the UpgradeRoots pass in time:
	// the pass ends once it has run for this many times as long as the first
	// solve took, in Resolve or ResolveFirst. A re-solve still running at that point
	// is stopped and counts as no gain. Easy solves stay fully upgraded; hard
	// ones are bounded. Zero (the default) means no time bound.
	//
	// The bound reads the clock, so with it set the answer can differ between
	// runs on a loaded machine; UpgradeStepFactor is the repeatable bound. It
	// never fails a resolution: the best answer so far is returned, as when the
	// budget or ctx ends.
	UpgradeTimeFactor float64

	// UpgradeMaxTime, when above zero, is an absolute cap on the time the
	// UpgradeRoots pass may run, including a re-solve in progress, which is
	// stopped at the cap. It applies together with UpgradeTimeFactor; whichever
	// limit is reached first ends the pass. Zero (the default) means no cap.
	UpgradeMaxTime time.Duration

	// UpgradeStepFactor, when above zero, bounds the UpgradeRoots pass in
	// solver steps: all its re-solves together may take this many times the
	// steps the first solve took. A step is one round of the solver's main loop
	// or one step of conflict resolution. A re-solve that reaches the bound is
	// stopped, counts as no gain, and ends the pass. Zero (the default) means
	// no step bound.
	//
	// Unlike the time bounds, steps do not depend on the clock or machine load,
	// so the same inputs give the same answer every run. Use a step bound to
	// limit the pass; keep a time bound only as a backstop, since an answer it
	// cuts can still differ between runs.
	UpgradeStepFactor float64

	// UpgradeMaxSteps, when above zero, is an absolute cap on the solver steps
	// all UpgradeRoots re-solves may take together. It applies together with
	// UpgradeStepFactor; the lower bound wins. Zero (the default) means no cap.
	UpgradeMaxSteps int
}

// Resolution is a successful resolution: one version chosen for every package
// the requirements reach.
type Resolution struct {
	// Pinned maps each resolved project to its chosen version.
	//
	// It is keyed by project name, not by solver package: a caller wants
	// "flask 3.0", not "flask 3.0 alongside flask[async] 3.0". The interpreter
	// is absent because it is an input to the resolution rather than a result
	// of it, and so is the synthetic root.
	Pinned map[index.PackageName]version.Version

	// Order lists the projects in the order the solver decided them, each one
	// exactly once, and holds every key of Pinned.
	//
	// It is a slice rather than a map on purpose: it is the only part of a
	// Resolution that carries an order, and an order read out of a map differs
	// run to run.
	Order []index.PackageName

	// Extras records which extras of a project the resolution activated, sorted
	// and deduplicated. A project resolved without extras has no entry.
	//
	// The extras' own requirements are already in Pinned -- this says which
	// optional feature sets pulled them in, which is what a caller needs to
	// reproduce the same install.
	Extras map[index.PackageName][]string

	// Unusable holds what this resolution recorded about the versions it
	// examined, in the order first encountered. It is empty when there was
	// nothing to record.
	//
	// It exists because a resolution can SUCCEED by passing over the release the
	// caller meant. Under the default newest-first policy, a project whose
	// newest release publishes no usable metadata resolves to an older one, and
	// without this field that is indistinguishable from the older one being
	// newest. A caller that wants to fail rather than silently downgrade -- or
	// to say why it downgraded -- has nothing else to read.
	//
	// # An entry is not proof a version was rejected
	//
	// Offered distinguishes "accepted, with a note" from "passed over". An
	// Offered:true record happens on ordinary successes -- an unreadable
	// Requires-Python on the very version that gets pinned -- so
	// len(Unusable) != 0 is NOT "something was set aside". The predicate for a
	// release genuinely set aside for missing metadata is
	//
	//	!u.Offered && u.Kind == provider.KindMetadataUnavailable
	//
	// ⚠️ Read Kind, not Reason. This predicate used to be written against
	// provider.ReasonMetadataUnavailable, and it still works for that one
	// category -- but a reason that carries per-version detail, as a wheel-tag
	// rejection does, matches no constant, so the string form silently reports
	// nothing for it. For "set aside for any reason at all", use
	// !u.Offered alone; for "for a reason worth showing a user",
	// !u.Offered && u.Kind.Reportable().
	//
	// ⚠️ Dedupe on (Package.Name, Version) as well. The provider's dedupe key is
	// the SOLVER package, and an extra is a separate solver package for the same
	// project, so flask and flask[async] each record flask 3.0. Unlike
	// ResolutionError.Error, which dedupes before rendering, this field hands you
	// both. Key on Package.Name, not Package.String(): the latter renders an
	// extra as "flask[async]".
	//
	// # It is unfiltered, and it is not exhaustive
	//
	// Candidate selection stops TESTING at the first usable version in RANKED
	// order, so anything ranked below the chosen version is never examined and
	// cannot appear here. Nor can a version the requirement's range or the
	// pre-release policy excluded, since both are checked before usability is.
	// This is what the resolution encountered on its way to this answer, not
	// everything wrong with these packages.
	//
	// ⚠️ Ranked order is not version order. Under the default policy the two
	// coincide, so a newer release passed over for an older one IS reported --
	// which is the case this field is for. A non-default Options.Policy moves the
	// gap: a newer release demoted below the winner is passed over without being
	// examined, and so without being reported. If you rely on this field to
	// detect a downgrade, either leave Policy nil or account for the ordering you
	// imposed.
	Unusable []provider.Unusable

	// MissingExtras lists each requested package[extra] whose pinned version
	// does not declare the extra. go-pyresolver ignores it rather than
	// excluding that version, matching pip and uv, and this is the warning a
	// caller shows for it.
	//
	// It describes the FINAL solution only: an extra requested on a branch the
	// solver later backtracked past is not reported, the same way Extras never
	// names a virtual package that was not ultimately selected.
	//
	// One entry per (requester, package, extra), sorted by (package, extra,
	// requester).
	MissingExtras []MissingExtra

	// YankedPins lists each yanked version the resolution selected with each
	// requirer in the solution that pins it exactly, root or transitive, so a
	// caller can warn. Sorted by (package, requester).
	YankedPins []YankedPin

	// Upgrade reports on the UpgradeRoots pass. It is nil when the pass is off
	// or the first solve fails.
	Upgrade *UpgradeReport
}

// UpgradeReport says how the UpgradeRoots pass went.
type UpgradeReport struct {
	// First is the first solve's answer, the one Resolve returns with the pass
	// off. Its Upgrade is nil, and it shares no maps or slices with the
	// Resolution that holds it.
	First *Resolution

	// StoppedByTime is true when time cut the pass short: UpgradeTimeFactor or
	// UpgradeMaxTime was reached, or the pass ran into the end of ctx. The kept
	// answer then depends on timing; use First for a repeatable one. A pass
	// ended by the step bounds, the UpgradeRoots budget, or running out of
	// roots to try is not stopped by time. It can still be true if time ran out
	// just as the pass would have ended anyway; a caller then only falls back
	// to First.
	StoppedByTime bool
}

// YankedPin is a selected yanked version and one requirer that pins it.
type YankedPin struct {
	// Package is the project whose yanked Version was selected.
	Package index.PackageName

	// Version is the yanked version.
	Version version.Version

	// RequestedBy is who wrote the pin: the root, or a selected package.
	RequestedBy Requester
}

// MissingExtra is a requested extra that the pinned version does not declare,
// so it was ignored (pip and uv do the same).
type MissingExtra struct {
	// Package is the project whose extra is missing.
	Package index.PackageName

	// Version is Package's pinned version -- the one that does not declare
	// Extra.
	Version version.Version

	// Extra is the PEP 685-normalized extra that was requested.
	Extra string

	// RequestedBy is who asked for Package[Extra].
	RequestedBy Requester
}

// Requester is the root (the caller's own requirements) or one pinned
// package.
type Requester struct {
	// Root is true when the caller's own requirements asked for the extra.
	Root bool

	// Package is empty when Root.
	Package index.PackageName

	// Version is the zero value when Root.
	Version version.Version
}

// rootVersion is the synthetic version of the root package. Nothing in a
// resolution depends on what it is; it exists because the solver decides a
// version for every package including the root.
var rootVersion = version.MustParse("0")

// Resolve chooses one version of every package reqs transitively requires.
//
// A failure that is a genuine conflict between requirements comes back as a
// *ResolutionError carrying an explanation built from the solver's derivation
// graph. Any other error -- an index that could not answer, a cancelled
// context, options that do not describe a single interpreter -- comes back as
// itself, because presenting an outage as "your requirements conflict" sends
// the caller looking for a problem that is not there.
func Resolve(
	ctx context.Context,
	reqs []requirement.Requirement,
	idx index.MetadataIndex,
	opts Options,
) (*Resolution, error) {
	// The same path as ResolveFirst then UpgradePass, minus their copies.
	f, err := resolveFirst(ctx, reqs, idx, opts)
	if err != nil {
		return nil, err
	}
	return f.pass(ctx, f.res), nil
}

// stepMeter counts the solver steps of one resolution, across all its solves,
// and stops it once limit steps are used. Zero limit means no limit.
type stepMeter struct {
	used, limit int
}

// errStepBudget stops a re-solve that used the upgrade pass's last step.
var errStepBudget = errors.New("resolver: upgrade step budget spent")

// interrupt is the solver's Interrupt: the solver calls it once per step,
// on one goroutine, so the count depends only on the inputs.
func (m *stepMeter) interrupt(ctx context.Context) func() error {
	return func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if m.limit > 0 && m.used >= m.limit {
			return errStepBudget
		}
		m.used++
		return nil
	}
}

// providerOptions maps Options to the provider's options for one resolution.
func providerOptions(reqs []requirement.Requirement, opts Options) provider.Options {
	return provider.Options{
		Environment:   opts.Environment,
		PythonVersion: opts.PythonVersion,
		Policy:        opts.Policy,
		RankMemo:      opts.RankMemo,
		Prereleases:   candidate.EnabledPrereleases(reqs, opts.AllowPrerelease),
		Requirements:  reqs,
		RootVersion:   rootVersion,
		WheelTags:     opts.WheelTags,

		YankExemptTransitivePins: opts.YankExemptTransitivePins,
		MarkExact:                opts.MarkExact,
		ExtraEdgeOnly:            opts.ExtraEdgeOnly,
		PrereleaseIfNoFinal:      opts.PrereleaseIfNoFinal,
	}
}

// resolveOnce is one resolution, with no upgrade pass. steps counts its
// solver steps and may stop it.
func resolveOnce(
	ctx context.Context,
	reqs []requirement.Requirement,
	idx index.MetadataIndex,
	opts Options,
	steps *stepMeter,
) (*Resolution, error) {
	if onSteps != nil {
		defer func() { onSteps(steps.used) }()
	}
	if err := validate(opts); err != nil {
		return nil, err
	}

	p := provider.New(ctx, idx, providerOptions(reqs, opts))

	// One solve, unless YankExemptTransitivePins found pins to learn: then
	// NextSolve hands back a provider for another. A solution that fails its
	// justification check is never returned. See provider/yankpermit.go.
	var (
		sol       *solver.Solution[provider.Package, pep440set.Set]
		best      *solver.Solution[provider.Package, pep440set.Set]
		bestP     *provider.Provider
		failure   error
		lastValid bool
	)
	for {
		if onSolve != nil {
			onSolve()
		}
		s := solver.New(provider.Root(), pep440set.Exactly(rootVersion), p)
		s.MaxRounds = opts.MaxRounds
		if s.MaxRounds == 0 {
			s.MaxRounds = defaultMaxRounds
		}
		s.MergeDependencies = opts.MergeDependencies
		s.RunningSatisfier = opts.RunningSatisfier
		s.StoredKeys = opts.StoredKeys
		s.StableDiscovery = opts.StableDiscovery
		s.OwnOrder = opts.OwnOrder
		s.ClashThreshold = opts.ClashThreshold
		s.ClashFirst = opts.ClashFirst
		s.ClashDeferInvolved = opts.ClashDeferInvolved
		s.ClashSpareRequested = opts.ClashSpareRequested
		s.MaxConflicts = opts.MaxConflicts
		// Stop on cancel, deadline or step budget; the error unwraps to the cause.
		s.Interrupt = steps.interrupt(ctx)
		if onSolver != nil {
			onSolver(s)
		}

		var (
			err  error
			next *provider.Provider
		)
		sol, err = s.Solve()
		if err != nil {
			explained := explain(err, p)
			var re *ResolutionError
			if !errors.As(explained, &re) {
				return nil, explained
			}
			re.rootPinHint = opts.YankExemptTransitivePins
			failure, lastValid = explained, false
			next, _, err = p.NextSolve(nil)
		} else {
			failure = nil
			next, lastValid, err = p.NextSolve(sol.Selected)
			if lastValid {
				best, bestP = sol, p
			}
		}
		if err != nil {
			return nil, err
		}
		if next == nil || (next.IsFallback() && best != nil) {
			break
		}
		p = next
	}
	if !lastValid {
		// The last solve failed or was not justified: fall back to the last
		// justified solution, else report the failure.
		if best == nil {
			if failure == nil {
				failure = errUnjustified
			}
			return nil, failure
		}
		sol, p = best, bestP
	}
	res, err := collapse(sol)
	if err != nil {
		return nil, err
	}
	// Read from the same provider the failure path reads, so a release set aside
	// is reported identically whether the resolution went on to succeed or not.
	res.Unusable = p.Unusable()
	filterUndeclaredExtras(res, p.UndeclaredExtras())
	res.MissingExtras = missingExtras(res, p.ExtraRequests(), p.UndeclaredExtras())
	res.YankedPins = yankedPins(p.YankPins(sol.Selected))
	return res, nil
}

// errUnjustified is returned when the last solve found a solution that
// YankExemptTransitivePins does not justify and nothing is left to deny.
// The fallback solve permits no transitive pin, so this is not expected.
var errUnjustified = errors.New("resolver: no resolution justifies its transitive yank pins")

// now is the clock the upgrade time bound reads. A test replaces it.
var now = time.Now

// onSolve, when set by a test, is called before each solve.
var onSolve func()

// onSteps, when set by a test, gets the steps each resolveOnce used.
var onSteps func(int)

// onSolver, when set by a test, sees each Solver after Resolve has configured it.
var onSolver func(*solver.Solver[provider.Package, pep440set.Set])

// yankedPins converts the provider's pins, sorted by (package, requester).
func yankedPins(pins []provider.YankPin) []YankedPin {
	var out []YankedPin
	for _, pin := range pins {
		by := Requester{Root: true}
		if pin.Requester.Kind != provider.KindRoot {
			by = Requester{Package: pin.Requester.Name, Version: pin.RequesterVersion}
		}
		out = append(out, YankedPin{Package: pin.Package, Version: pin.Version, RequestedBy: by})
	}
	slices.SortFunc(out, func(a, b YankedPin) int {
		if c := strings.Compare(a.Package.String(), b.Package.String()); c != 0 {
			return c
		}
		return strings.Compare(requesterKey(a.RequestedBy), requesterKey(b.RequestedBy))
	})
	return slices.CompactFunc(out, func(a, b YankedPin) bool {
		return a.Package == b.Package && requesterKey(a.RequestedBy) == requesterKey(b.RequestedBy)
	})
}

// undeclaredKey identifies one (package, version, extra) triple so
// filterUndeclaredExtras and missingExtras can both test membership in the
// provider's undeclared-extra set without version.Version's Equal, which
// cannot key a map.
func undeclaredKey(name index.PackageName, v version.Version, extra string) string {
	return name.String() + "\x00" + v.String() + "\x00" + extra
}

// filterUndeclaredExtras removes an extra from res.Extras when the pinned
// version does not declare it. Resolution.Extras documents itself as "what a
// caller needs to reproduce the same install", and a version that never
// declared the extra cannot be reproduced by asking for it.
func filterUndeclaredExtras(res *Resolution, undeclared []provider.UndeclaredExtra) {
	if len(undeclared) == 0 {
		return
	}
	bad := make(map[string]bool, len(undeclared))
	for _, u := range undeclared {
		bad[undeclaredKey(u.Package, u.Version, u.Extra)] = true
	}
	for name, list := range res.Extras {
		v, ok := res.Pinned[name]
		if !ok {
			continue
		}
		kept := list[:0]
		for _, e := range list {
			if !bad[undeclaredKey(name, v, e)] {
				kept = append(kept, e)
			}
		}
		if len(kept) == 0 {
			delete(res.Extras, name)
		} else {
			res.Extras[name] = kept
		}
	}
}

// requesterKey renders a Requester so missingExtras can sort and dedupe on it
// without version.Version's Equal, which cannot key a map or a sort compare
// directly.
func requesterKey(r Requester) string {
	if r.Root {
		return ""
	}
	return r.Package.String() + "@" + r.Version.String()
}

// missingExtras turns the provider's raw requester -> package[extra] edges
// into MissingExtra values, keeping only what the FINAL solution still
// contains: a requester that is pinned (Root always is) at the recorded
// version, and a target whose pinned version does not declare the extra.
//
// The provider's edges include ones from a branch the solver later
// backtracked past -- see the trap on warnings from versions the solver left
// behind. Filtering against res.Pinned, rather than trusting the edge's own
// recorded facts, is what excludes them.
func missingExtras(
	res *Resolution, requests []provider.ExtraRequest, undeclared []provider.UndeclaredExtra,
) []MissingExtra {
	bad := make(map[string]bool, len(undeclared))
	for _, u := range undeclared {
		bad[undeclaredKey(u.Package, u.Version, u.Extra)] = true
	}

	var out []MissingExtra
	for _, req := range requests {
		var requester Requester
		var requesterPinned bool
		switch req.Requester.Kind {
		case provider.KindRoot:
			requester = Requester{Root: true}
			requesterPinned = true
		case provider.KindProject:
			requester = Requester{Package: req.Requester.Name, Version: req.RequesterVersion}
			v, ok := res.Pinned[req.Requester.Name]
			requesterPinned = ok && v.Equal(req.RequesterVersion)
			// When the requester is itself an extra, its own extra must have
			// survived into the final solution too -- a name+version match
			// alone cannot tell an abandoned base[extra] apart from the base
			// that survived with no extra active.
			if requesterPinned && req.Requester.Extra != "" {
				requesterPinned = slices.Contains(res.Extras[req.Requester.Name], req.Requester.Extra)
			}
		default:
			continue // the interpreter never requests an extra
		}
		if !requesterPinned {
			continue
		}

		v, ok := res.Pinned[req.Package]
		if !ok || !bad[undeclaredKey(req.Package, v, req.Extra)] {
			continue
		}
		out = append(out, MissingExtra{
			Package:     req.Package,
			Version:     v,
			Extra:       req.Extra,
			RequestedBy: requester,
		})
	}

	slices.SortFunc(out, func(a, b MissingExtra) int {
		if c := strings.Compare(a.Package.String(), b.Package.String()); c != 0 {
			return c
		}
		if c := strings.Compare(a.Extra, b.Extra); c != 0 {
			return c
		}
		return strings.Compare(requesterKey(a.RequestedBy), requesterKey(b.RequestedBy))
	})
	return slices.CompactFunc(out, func(a, b MissingExtra) bool {
		return a.Package == b.Package && a.Extra == b.Extra && a.Version.Equal(b.Version) &&
			a.RequestedBy.Root == b.RequestedBy.Root &&
			a.RequestedBy.Package == b.RequestedBy.Package &&
			a.RequestedBy.Version.Equal(b.RequestedBy.Version)
	})
}

// validate checks that the options describe ONE interpreter.
//
// This runs before the index is touched. A mismatch caught after a solve would
// have spent the whole resolution -- and every index call it provokes --
// answering the wrong question, and a mismatch never caught at all produces a
// resolution pinned for one Python whose markers were evaluated for another.
// That failure is invisible: it resolves, it installs, and it breaks at import
// time.
func validate(opts Options) error {
	raw := opts.Environment.PythonFullVersion
	if raw == "" {
		return fmt.Errorf(
			"resolver: Options.Environment has no python_full_version, so it cannot be " +
				"checked against Options.PythonVersion; build it with marker.EnvironmentFromTarget " +
				"rather than as a struct literal")
	}
	envVersion, err := version.Parse(raw)
	if err != nil {
		return fmt.Errorf("resolver: Options.Environment python_full_version %q: %w", raw, err)
	}
	// PEP 440 equality, not string equality: 3.11.4 and 3.11.4.0 are the same
	// interpreter, and refusing that pair would reject a correct caller.
	if !envVersion.Equal(opts.PythonVersion) {
		return fmt.Errorf(
			"resolver: Options.PythonVersion is %s but Options.Environment's python_full_version "+
				"is %s; a resolution targeting one interpreter while evaluating markers for "+
				"another is wrong in a way nothing later reports",
			opts.PythonVersion, envVersion)
	}
	return nil
}

// collapse turns a solver solution into Python terms: virtual extra packages
// fold into their base project, and the synthetic root and the interpreter drop
// out entirely.
func collapse(sol *solver.Solution[provider.Package, pep440set.Set]) (*Resolution, error) {
	res := &Resolution{
		Pinned: make(map[index.PackageName]version.Version, len(sol.Selected)),
		Extras: make(map[index.PackageName][]string),
	}

	// Pinned comes from Selected, which is the answer; Order comes from Order,
	// which is only the path taken to it. Reading versions out of Order instead
	// would silently drop any package the two disagree about.
	for pkg, set := range sol.Selected {
		if pkg.Kind != provider.KindProject {
			continue
		}
		v, ok := set.Singleton()
		if !ok {
			// The solver decides exactly one version per package, so this
			// cannot happen -- but a Resolution promising a pin it does not
			// have would be discovered much later, by whoever installs it.
			return nil, fmt.Errorf(
				"resolver: %s was decided as %v, which is not a single version", pkg, set)
		}
		if prior, seen := res.Pinned[pkg.Name]; seen && !prior.Equal(v) {
			// The same-version link between an extra and its base is what makes
			// this impossible. If it ever fires, the extras model is broken and
			// the closure that comes out of it cannot be trusted.
			return nil, fmt.Errorf(
				"resolver: %s resolved to both %s and %s", pkg.Name, prior, v)
		}
		res.Pinned[pkg.Name] = v
		if pkg.Extra != "" && !slices.Contains(res.Extras[pkg.Name], pkg.Extra) {
			res.Extras[pkg.Name] = append(res.Extras[pkg.Name], pkg.Extra)
		}
	}

	// Selected is a map, so its iteration order is randomized per range. Sorting
	// each extras list is what keeps two runs over the same inputs producing the
	// same output.
	for name := range res.Extras {
		slices.Sort(res.Extras[name])
	}

	seen := make(map[index.PackageName]bool, len(res.Pinned))
	for _, pkg := range sol.Order {
		if pkg.Kind != provider.KindProject || seen[pkg.Name] {
			continue
		}
		seen[pkg.Name] = true
		res.Order = append(res.Order, pkg.Name)
	}
	// Order is documented to hold every key of Pinned. It does, because a
	// package cannot be selected without being decided -- but appending in
	// sorted order rather than trusting that keeps a package visible instead of
	// invisible if it ever stops holding.
	var missing []index.PackageName
	for name := range res.Pinned {
		if !seen[name] {
			missing = append(missing, name)
		}
	}
	slices.Sort(missing)
	res.Order = append(res.Order, missing...)

	return res, nil
}
