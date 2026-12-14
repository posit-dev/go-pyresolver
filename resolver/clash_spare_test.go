// SPDX-License-Identifier: Apache-2.0 OR MIT

package resolver_test

import (
	"context"
	"testing"

	"github.com/posit-dev/go-pyresolver/index"
	"github.com/posit-dev/go-pyresolver/resolver"
)

// spareIndex: sympy and torch are both requested, and torch 2.5 and 2.6 pin the
// older sympy.
func spareIndex() *index.MockIndex {
	return index.NewMockIndex("test").
		AddVersion("sympy", "1.13.1").AddVersion("sympy", "1.14.0").
		AddVersion("torch", "2.4.1", "sympy").
		AddVersion("torch", "2.5.0", "sympy==1.13.1").
		AddVersion("torch", "2.5.1", "sympy==1.13.1").
		AddVersion("torch", "2.6.0", "sympy==1.13.1")
}

func clashPins(t *testing.T, spare bool) map[string]string {
	t.Helper()
	opts := testOptions(t)
	opts.ClashThreshold, opts.ClashFirst, opts.ClashDeferInvolved = 2, true, true
	opts.ClashSpareRequested = spare
	res, err := resolver.Resolve(context.Background(), mustRequirements(t, "torch", "sympy"), spareIndex(), opts)
	if err != nil {
		t.Fatal(err)
	}
	return pins(t, res)
}

// Deferring the requested sympy walks it down so torch can rise. Sparing it
// keeps the answer the solver gives with the clash order off.
func TestClashSpareRequestedKeepsRequestedSympy(t *testing.T) {
	if got := clashPins(t, false); got["sympy"] != "1.13.1" || got["torch"] != "2.6.0" {
		t.Errorf("without the setting: %v, want sympy 1.13.1 and torch 2.6.0", got)
	}
	if got := clashPins(t, true); got["sympy"] != "1.14.0" || got["torch"] != "2.4.1" {
		t.Errorf("with the setting: %v, want sympy 1.14.0 and torch 2.4.1", got)
	}
}
