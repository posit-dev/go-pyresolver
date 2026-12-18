// SPDX-License-Identifier: Apache-2.0 OR MIT

package resolver_test

import (
	"context"
	"fmt"
	"runtime"
	"runtime/debug"
	"sync/atomic"
	"testing"
	"time"

	"github.com/posit-dev/go-pyresolver/index"
	"github.com/posit-dev/go-pyresolver/resolver"
)

// Declined-versions budget (rstudio/package-manager#23029). The root pins
// lib==1 and wants app; every one of app's N versions needs lib==2, so the
// solver declines all N. Peak heap must grow about linearly in N. A quadratic
// structure (a copy of every declined version's dependencies kept per decline)
// shows as about 16x for 4x the versions, where linear shows about 4x.
//
// Runs with the options PPM ships: RunningSatisfier, MergeDependencies and
// StoredKeys on. Wall time is quadratic today; it is logged, never asserted.
// No t.Parallel here: another test's heap would be counted as ours.

const (
	declinedN    = 200
	declinedMult = 4
	// Ceilings on peak heap above the post-GC baseline. Linear gives about 4x;
	// quadratic about 16x.
	declinedRatioCeiling = 8.0
	// Absolute ceiling at the larger N: about 12 MB with shared bounds, 23.5 MB by value.
	declinedAbsCeilingMB = 18.0
)

// declinedIndex builds the declined-versions shape with n versions of app.
func declinedIndex(n int) *index.MockIndex {
	m := index.NewMockIndex("declined").SetWheelTagsComplete(true).SetYanksCaptured(true)
	m.AddPackage("lib")
	m.AddVersion("lib", "1.0")
	m.AddVersion("lib", "2.0")
	m.AddPackage("app")
	for i := 1; i <= n; i++ {
		d := fmt.Sprintf("d%d", i)
		m.AddPackage(d)
		m.AddVersion(d, "1.0", "lib==2.0")
		m.AddVersion("app", fmt.Sprintf("1.%d", i), d)
	}
	return m
}

type declinedMeasure struct {
	peakMB float64
	wall   time.Duration
}

// measureDeclined solves the shape and returns the sampled peak HeapAlloc
// above a baseline taken after runtime.GC().
func measureDeclined(t *testing.T, n int, shipped bool) declinedMeasure {
	t.Helper()
	idx := declinedIndex(n)
	opts := testOptions(t)
	opts.MaxRounds = 1 << 30
	if shipped {
		opts.MergeDependencies, opts.RunningSatisfier, opts.StoredKeys = true, true, true
	}
	reqs := mustRequirements(t, "app", "lib==1.0")

	var err error
	peak, wall := measurePeakHeap(t, func() {
		_, err = resolver.Resolve(context.Background(), reqs, idx, opts)
	})
	if err == nil {
		t.Fatalf("n=%d: expected a conflict, got a solution", n)
	}
	return declinedMeasure{peakMB: float64(peak) / (1 << 20), wall: wall}
}

// measurePeakHeap runs f and returns its sampled peak HeapAlloc above a
// baseline taken after runtime.GC(), plus its wall time. Sampling stops the
// world, so a benchmark calls this outside its timed loop.
func measurePeakHeap(tb testing.TB, f func()) (peak uint64, wall time.Duration) {
	tb.Helper()
	// A low GC percent keeps HeapAlloc close to live heap between cycles.
	old := debug.SetGCPercent(20)
	defer debug.SetGCPercent(old)
	runtime.GC()
	runtime.GC()
	var base runtime.MemStats
	runtime.ReadMemStats(&base)

	var top atomic.Uint64
	top.Store(base.HeapAlloc)
	stop, done, ready := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		var ms runtime.MemStats
		first := true
		for {
			select {
			case <-stop:
				return
			default:
			}
			runtime.ReadMemStats(&ms)
			for {
				c := top.Load()
				if ms.HeapAlloc <= c || top.CompareAndSwap(c, ms.HeapAlloc) {
					break
				}
			}
			if first {
				first = false
				close(ready)
			}
			time.Sleep(200 * time.Microsecond)
		}
	}()
	<-ready // the sampler has taken at least one reading before f starts
	start := time.Now()
	f()
	wall = time.Since(start)
	close(stop)
	<-done
	return top.Load() - base.HeapAlloc, wall
}

func TestDeclinedVersionsPeakHeapBudget(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector inflates heap and wall time; the budget is for normal builds")
	}
	small := measureDeclined(t, declinedN, true)
	large := measureDeclined(t, declinedN*declinedMult, true)
	if small.peakMB <= 0 {
		t.Fatalf("N=%d: the sampler saw no heap growth, so the ratio is undefined", declinedN)
	}
	ratio := large.peakMB / small.peakMB
	t.Logf("N=%d: peak %.1f MB, wall %v", declinedN, small.peakMB, small.wall)
	t.Logf("N=%d: peak %.1f MB, wall %v (peak ratio %.1fx, wall ratio %.1fx)",
		declinedN*declinedMult, large.peakMB, large.wall, ratio, float64(large.wall)/float64(small.wall))
	if ratio >= declinedRatioCeiling {
		t.Errorf("peak heap grew %.1fx for %dx the declined versions; linear is about %dx, quadratic about %dx",
			ratio, declinedMult, declinedMult, declinedMult*declinedMult)
	}
	if large.peakMB >= declinedAbsCeilingMB {
		t.Errorf("peak heap at N=%d is %.1f MB, ceiling %.0f MB", declinedN*declinedMult, large.peakMB, declinedAbsCeilingMB)
	}
}
