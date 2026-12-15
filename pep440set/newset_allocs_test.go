// SPDX-License-Identifier: Apache-2.0 OR MIT

package pep440set

import (
	"testing"

	"github.com/posit-dev/go-python-packaging/version"
)

// TestNewSetAllocs locks in one allocation (the result array) for set
// construction: it used to take two, a scratch array plus the result.
func TestNewSetAllocs(t *testing.T) {
	if raceEnabled {
		t.Skip("allocation counts are not stable under the race detector")
	}
	at := func(s string) bound { return newBound(version.MustParse(s), edgeAt) }
	one := span{at("1.0"), at("2.0")}
	two := span{at("3.0"), at("4.0")}
	empty := span{at("5.0"), at("5.0")}
	a, b := newSet(one), newSet(two)

	cases := []struct {
		name string
		fn   func()
		want float64
	}{
		{"one span", func() { _ = newSet(one) }, 1},
		{"two spans, sorted", func() { _ = newSet(one, two) }, 1},
		{"two spans, unsorted", func() { _ = newSet(two, one) }, 1},
		{"empty span", func() { _ = newSet(empty) }, 0},
		{"Union", func() { _ = a.Union(b) }, 1},
		{"Difference", func() { _ = newSet(one, two).Difference(a) }, 2},
	}
	for _, tc := range cases {
		if got := testing.AllocsPerRun(50, tc.fn); got > tc.want {
			t.Errorf("%s: %v allocs, want at most %v", tc.name, got, tc.want)
		}
	}
}
