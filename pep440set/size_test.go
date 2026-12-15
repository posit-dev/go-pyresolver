// SPDX-License-Identifier: Apache-2.0 OR MIT

package pep440set

import (
	"testing"
	"unsafe"

	"github.com/posit-dev/go-python-packaging/version"
)

// ptr returns a pointer to a copy of x, for writing bound literals in tests.
func ptr[T any](x T) *T { return &x }

// TestStructSizes keeps bound and span small: every retained set term holds
// spans (rstudio/package-manager#23029). They were 416 and 832 bytes; now 24
// and 48. The ceilings leave a pointer of headroom per bound.
func TestStructSizes(t *testing.T) {
	t.Logf("version.Version = %d bytes", unsafe.Sizeof(version.Version{}))
	t.Logf("posKey          = %d bytes", unsafe.Sizeof(posKey{}))
	t.Logf("bound           = %d bytes", unsafe.Sizeof(bound{}))
	t.Logf("span            = %d bytes", unsafe.Sizeof(span{}))
	t.Logf("Set             = %d bytes", unsafe.Sizeof(Set{}))

	if got, max := unsafe.Sizeof(bound{}), uintptr(32); got > max {
		t.Errorf("bound is %d bytes, ceiling %d: it must share its version by pointer", got, max)
	}
	if got, max := unsafe.Sizeof(span{}), uintptr(64); got > max {
		t.Errorf("span is %d bytes, ceiling %d", got, max)
	}
}

// TestSetsEqualByValueAcrossPaths guards the pointer sharing in bound: sets
// that hold equal versions behind different pointers must still be Equal.
func TestSetsEqualByValueAcrossPaths(t *testing.T) {
	spec := func(s string) Set {
		ss, err := version.NewSpecifiers(s)
		if err != nil {
			t.Fatalf("NewSpecifiers(%q): %v", s, err)
		}
		set, err := FromSpecifiers(ss)
		if err != nil {
			t.Fatalf("FromSpecifiers(%q): %v", s, err)
		}
		return set
	}
	// bs builds a one-span set from fresh parses, so it shares no pointer with
	// any other set (FromSpecifiers memoizes by text and would share them).
	bs := func(lo, hi string) Set {
		return newSet(span{newBound(mustV(t, lo), edgeAt), newBound(mustV(t, hi), edgeAt)})
	}
	for _, tc := range []struct {
		name         string
		a, b         Set
		distinctPtrs bool
	}{
		// Same set, built by different routes and so by different bound pointers.
		{"intersect", spec(">=1.0,<2.0"), spec(">=1.0").Intersect(spec("<2.0")), false},
		{"complement twice", spec(">=1.0,<2.0"), spec(">=1.0").Complement().Complement().Intersect(spec("<2.0")), false},
		{"spelling", spec(">=1.0,<2.0"), spec(">=1.00,<2.0.0"), false},
		{"union local", spec("==1.0+local"), spec("==1.0+local").Union(spec("==1.0+local")), false},
		{"difference", spec(">1.0,<=3.0"), spec(">1.0,<=3.0").Difference(spec("==9.0")), false},
		// Fresh parses of spelling variants: the pointers cannot match.
		{"fresh parses", bs("1.0", "2.0"), bs("1.0.0", "2.0.0"), true},
		{"fresh local", bs("1.0+abc", "2.0"), bs("1.0.0+abc", "2.0.0"), true},
	} {
		if len(tc.a.spans) != 1 || len(tc.b.spans) != 1 {
			t.Errorf("%s: %s and %s have %d and %d spans, want 1 each",
				tc.name, tc.a, tc.b, len(tc.a.spans), len(tc.b.spans))
			continue
		}
		if tc.distinctPtrs && tc.a.spans[0].lo.v == tc.b.spans[0].lo.v {
			t.Errorf("%s: test needs distinct pointers", tc.name)
		}
		if !tc.a.Equal(tc.b) || !tc.b.Equal(tc.a) {
			t.Errorf("%s: %s and %s hold equal versions but are not Equal", tc.name, tc.a, tc.b)
		}
	}

	// Two bounds on distinct pointers to equal versions compare as equal.
	a := newBound(mustV(t, "1.0"), edgeAt)
	b := newBound(mustV(t, "1.0.0"), edgeAt)
	if a.v == b.v || a.key == b.key {
		t.Fatal("test needs distinct pointers")
	}
	if cmpBound(a, b) != 0 {
		t.Error("cmpBound of equal versions behind distinct pointers must be 0")
	}
}
