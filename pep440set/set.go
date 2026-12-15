// SPDX-License-Identifier: Apache-2.0 OR MIT

package pep440set

import "slices"

// span is the half-open position interval [lo, hi).
type span struct{ lo, hi bound }

// Set is a canonical union of spans: sorted, disjoint, non-adjacent, no empties.
//
// The zero value is the empty set.
type Set struct{ spans []span }

// appendSpan appends sp to out, allocating out with capacity n on the first
// append and never before it.
//
// ⚠️ THE POINT IS THE ALLOCATION THAT DOES NOT HAPPEN. A span is two bounds and
// a bound carries a version.Version, so a span is hundreds of bytes; sizing a
// span slice up front is worth doing, but doing it before the loop that would
// fill it spends kilobytes on every operation whose result is empty. Empty
// results are not exotic here: Difference(a, b) is a.Intersect(b.Complement()),
// and All().Complement() -- the canonical route to Empty -- has no gaps to
// return at all.
func appendSpan(out []span, n int, sp span) []span {
	if out == nil {
		out = make([]span, 0, n)
	}
	return append(out, sp)
}

// newSet canonicalizes. Constructors and most operations return through it;
// Intersect and Complement build canonical results directly (and may return an
// operand, sharing its spans). Equal must hold across representations.
//
// It copies spans into one fresh array, sized once (a span is hundreds of
// bytes), because canonicalizing in place would write through the caller's
// slice. Callers that own their slice use canonicalize directly.
func newSet(spans ...span) Set {
	switch len(spans) {
	case 0:
		return Set{}
	case 1:
		if cmpBound(spans[0].lo, spans[0].hi) < 0 {
			return Set{spans: []span{spans[0]}}
		}
		return Set{}
	}
	return canonicalize(append(make([]span, 0, len(spans)), spans...))
}

// canonicalize drops empty spans, sorts, and fuses overlapping or adjacent
// ones, all in place. The caller must own spans and not use it afterwards; the
// result's array is spans' array.
func canonicalize(spans []span) Set {
	kept := spans[:0]
	sorted := true
	for _, sp := range spans {
		if cmpBound(sp.lo, sp.hi) >= 0 {
			continue
		}
		if n := len(kept); n > 0 && spanLess(sp, kept[n-1]) {
			sorted = false
		}
		kept = append(kept, sp)
	}
	if len(kept) == 0 {
		return Set{}
	}
	if !sorted {
		slices.SortStableFunc(kept, spanCmp)
	}

	out := kept[:1]
	for _, sp := range kept[1:] {
		last := &out[len(out)-1]
		// Overlapping OR merely adjacent (lo == last.hi) must fuse: a gap of
		// zero width is not a gap, and leaving it splits one set into two
		// representations that would fail Equal.
		if cmpBound(sp.lo, last.hi) <= 0 {
			if cmpBound(sp.hi, last.hi) > 0 {
				last.hi = sp.hi
			}
			continue
		}
		out = append(out, sp)
	}
	return Set{spans: out}
}

// spanCmp orders spans by lo, then hi.
func spanCmp(a, b span) int {
	if c := cmpBound(a.lo, b.lo); c != 0 {
		return c
	}
	return cmpBound(a.hi, b.hi)
}

func spanLess(a, b span) bool { return spanCmp(a, b) < 0 }

// All is every version.
func All() Set { return Set{spans: []span{{negInf(), posInf()}}} }

// Empty is no versions.
func Empty() Set { return Set{} }

// IsEmpty implements versionset.Set: it reports whether the set holds no
// POSITIONS.
//
// ⚠️ IT CAN REPORT false FOR A SET THAT HOLDS NO VERSION. A span between two
// positions with no version between them is a real, non-empty span, and
// Contains is false for every version in it. `>=1.0,!=1.0,<1.0.post0.dev0`
// builds one: it is the region above every local variant of 1.0 and below the
// first post-release of 1.0, which no version can occupy.
//
// That is the intended contract. go-pubgrub uses IsEmpty to decide whether a
// term is satisfiable, and the direction of the imprecision is safe: the
// solver explores a term it will find no candidate for, rather than pruning
// one it should have explored.
func (s Set) IsEmpty() bool { return len(s.spans) == 0 }

// Equal implements versionset.Set. Both sides are canonical, so this is a
// structural comparison.
//
// ⚠️ EQUAL IS EXACT ON POSITIONS, NOT ON VERSIONS. Two sets that admit exactly
// the same versions can compare unequal when they differ only across a gap that
// holds no version. `<=1.0` unioned with `>=1.0.post0.dev0` is such a pair
// against All(): the two spans meet at "above every 1.0+local" versus "at
// 1.0.post0.dev0", between which no version exists, so the union admits every
// version there is and still canonicalizes to TWO spans rather than one.
//
// Position equality is what go-pubgrub needs -- it compares incompatibilities
// for identity, and an Equal that merged distinguishable representations would
// make derivations collide. The cost is that a set can be un-mergeable without
// being distinguishable by Contains, which is the same imprecision IsEmpty
// carries and is safe in the same direction.
func (s Set) Equal(other Set) bool {
	if len(s.spans) != len(other.spans) {
		return false
	}
	for i := range s.spans {
		if cmpBound(s.spans[i].lo, other.spans[i].lo) != 0 ||
			cmpBound(s.spans[i].hi, other.spans[i].hi) != 0 {
			return false
		}
	}
	return true
}

// containsBound is the REFERENCE membership path: kept, with no production
// caller, so the agreement tests can hold Contains' verPos fast path to it.
// Do not delete it as dead code; `unused` stays quiet only because tests call
// it, and the tests are the point.
func (s Set) containsBound(b bound) bool {
	for _, sp := range s.spans {
		if cmpBound(sp.lo, b) <= 0 && cmpBound(b, sp.hi) < 0 {
			return true
		}
	}
	return false
}

// Union implements versionset.Set. Canonicalization does the merging.
func (s Set) Union(other Set) Set {
	all := make([]span, 0, len(s.spans)+len(other.spans))
	all = append(all, s.spans...)
	all = append(all, other.spans...)
	return canonicalize(all)
}

// Intersect implements versionset.Set.
func (s Set) Intersect(other Set) Set {
	if len(s.spans) == 0 || len(other.spans) == 0 {
		return Set{}
	}
	if s.isAll() {
		return other
	}
	if other.isAll() {
		return s
	}
	// Both sides are canonical (sorted, disjoint), so one merge pass finds every
	// overlap, and the pieces come out canonical too (no newSet). Pass one only
	// counts and checks whether the result is one operand unchanged; sets are
	// immutable, so that operand is returned without allocating.
	n, eqS, eqO := intersectPass(s.spans, other.spans, nil)
	switch {
	case n == 0:
		return Set{}
	case eqS:
		return s
	case eqO:
		return other
	}
	out := make([]span, 0, n)
	intersectPass(s.spans, other.spans, &out)
	return Set{spans: out}
}

// intersectPass merges two canonical span lists. With out nil it only counts the
// pieces; eqS/eqO report that every piece equals the matching span of that side.
func intersectPass(as, bs []span, out *[]span) (n int, eqS, eqO bool) {
	eqS, eqO = true, true
	i, j := 0, 0
	for i < len(as) && j < len(bs) {
		a, b := &as[i], &bs[j]
		loB := cmpBound(b.lo, a.lo) // >0: lo comes from b
		hc := cmpBound(a.hi, b.hi)  // >0: hi comes from b
		lo, hi := &a.lo, &a.hi
		if loB > 0 {
			lo = &b.lo
		}
		if hc > 0 {
			hi = &b.hi
		}
		if cmpBound(*lo, *hi) < 0 {
			n++
			eqS = eqS && loB <= 0 && hc <= 0
			eqO = eqO && loB >= 0 && hc >= 0
			if out != nil {
				*out = append(*out, span{*lo, *hi})
			}
		}
		switch {
		case hc < 0:
			i++
		case hc > 0:
			j++
		default:
			i++
			j++
		}
	}
	return n, eqS && n == len(as), eqO && n == len(bs)
}

func (s Set) isAll() bool {
	return len(s.spans) == 1 && s.spans[0].lo.inf < 0 && s.spans[0].hi.inf > 0
}

// Complement implements versionset.Set.
func (s Set) Complement() Set {
	if len(s.spans) == 0 {
		return All()
	}
	// One gap below each span, plus the tail above the last one -- sized to
	// that, and allocated only once there is a first gap to put in it. A set
	// that fills the order leaves no gap and no tail, so All().Complement()
	// walks straight through to the empty set without allocating. See
	// appendSpan.
	var out []span
	cursor := negInf()
	for _, sp := range s.spans {
		if cmpBound(cursor, sp.lo) < 0 {
			out = appendSpan(out, len(s.spans)+1, span{cursor, sp.lo})
		}
		cursor = sp.hi
	}
	if cmpBound(cursor, posInf()) < 0 {
		// Reaching here with out still nil means no gap was found, so the tail
		// is the only span there will be.
		out = appendSpan(out, 1, span{cursor, posInf()})
	}
	if len(out) == 0 {
		return Set{}
	}
	return Set{spans: out}
}
