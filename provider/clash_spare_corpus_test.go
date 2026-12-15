// SPDX-License-Identifier: Apache-2.0 OR MIT

package provider_test

import (
	"context"
	"errors"
	"maps"
	"math/rand"
	"testing"

	"github.com/posit-dev/go-pubgrub/solver"

	"github.com/posit-dev/go-pyresolver/index"
	"github.com/posit-dev/go-pyresolver/pep440set"
	"github.com/posit-dev/go-pyresolver/provider"
)

// solveClash solves with the clash order a served solve uses (threshold 2,
// ClashFirst, ClashDeferInvolved), with or without ClashSpareRequested.
func solveClash(t *testing.T, idx index.MetadataIndex, spare bool, reqs []string) (map[string]string, error) {
	t.Helper()
	opts := testOptions(t)
	opts.Requirements = mustRequirements(t, reqs...)
	p := provider.New(context.Background(), idx, opts)
	s := solver.New(provider.Root(), pep440set.Exactly(mustVersion(t, "0")), p)
	s.MaxRounds = maxRounds
	s.ClashThreshold, s.ClashFirst, s.ClashDeferInvolved = 2, true, true
	s.ClashSpareRequested = spare
	sol, err := s.Solve()
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for pkg, set := range sol.Selected {
		v, ok := set.Singleton()
		if !ok {
			t.Fatalf("%s decided as %v", pkg, set)
		}
		out[pkg.String()] = v.String()
	}
	return out, nil
}

// Random universes, solved with the clash order and ClashSpareRequested on and off:
// each solves exactly when the other does, and every answer is valid. Pins may differ.
func TestClashSpareRequestedGivesValidAnswers(t *testing.T) {
	env, py := testEnv(t), testOptions(t).PythonVersion
	var solved, failed, different int
	seeds := pendingSeeds()
	for seed := int64(0); seed < seeds; seed++ {
		idx, rawRoots := genSolveIndex(rand.New(rand.NewSource(seed)), false)
		roots := mustRequirements(t, rawRoots...)
		off, errOff := solveClash(t, idx, false, rawRoots)
		on, errOn := solveClash(t, idx, true, rawRoots)
		if errOff != nil {
			var u *solver.Unsolvable[provider.Package, pep440set.Set]
			if !errors.As(errOff, &u) {
				t.Fatalf("seed %d %v: failed with something other than no solution: %v", seed, rawRoots, errOff)
			}
			if errOn == nil {
				t.Fatalf("seed %d %v: no solution with the setting off, but solved with it on: %v", seed, rawRoots, on)
			}
			failed++
			continue
		}
		if errOn != nil {
			t.Fatalf("seed %d %v: solved with the setting off, but failed with it on: %v", seed, rawRoots, errOn)
		}
		solved++
		for name, pins := range map[string]map[string]string{"off": off, "on": on} {
			if err := checkAnswer(idx, env, py, roots, pins); err != nil {
				t.Fatalf("seed %d %v: answer with the setting %s %v is invalid: %v", seed, rawRoots, name, pins, err)
			}
		}
		if !maps.Equal(on, off) {
			different++
			if different <= 10 {
				t.Logf("seed %d %v: off %v; on differs: %s", seed, rawRoots, off, pinDiff(on, off))
			}
		}
	}
	t.Logf("seeds=%d solved=%d failed=%d pins different but valid=%d invalid=0", seeds, solved, failed, different)
	if int64(solved) < seeds/2 {
		t.Fatalf("solved %d of %d: the property is not exercised", solved, seeds)
	}
}
