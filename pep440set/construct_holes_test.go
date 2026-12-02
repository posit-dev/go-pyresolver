// SPDX-License-Identifier: Apache-2.0 OR MIT

package pep440set

import (
	"fmt"
	"math/rand"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/posit-dev/go-python-packaging/version"
)

// intersectEach is the old build: one Intersect per specifier.
func intersectEach(t *testing.T, ss version.Specifiers) Set {
	t.Helper()
	out := All()
	for _, sp := range ss.List() {
		one, excluded, err := fromSpecifier(sp)
		if err != nil {
			t.Fatal(err)
		}
		if excluded {
			one = one.Complement()
		}
		out = out.Intersect(one)
	}
	return out
}

// Merging != holes once gives the same set as intersecting one at a time.
func TestFromSpecifiersHolesMatchIntersectEach(t *testing.T) {
	ops := []string{">=", ">", "<=", "<", "==", "!=", "~=", "!=", "!="}
	vers := []string{
		"0.9", "1.0", "1.0rc1", "1.0.post1", "1.0.dev0", "1.0+a", "1.1", "1.2", "2.0", "2.0b2", "3",
		"1!1.0", "1!2.0rc1", "1.0.0", "1.0.0.0", "01.0", "1.0.post2", "1.0.dev3", "1.0rc1.post1",
		"1.0rc1.dev2", "1.0.post1.dev1", "1.0a1+loc", "1.0.0+b",
	}
	wild := []string{"1", "1.0", "1.1", "2", "1!1", "1.0.0"}
	rng := rand.New(rand.NewSource(3))
	checked := 0
	for i := 0; i < 5000; i++ {
		n := 1 + rng.Intn(8)
		parts := make([]string, 0, n)
		for j := 0; j < n; j++ {
			op := ops[rng.Intn(len(ops))]
			v := vers[rng.Intn(len(vers))]
			switch {
			case (op == "==" || op == "!=") && rng.Intn(3) == 0:
				v = wild[rng.Intn(len(wild))] + ".*"
			case strings.Contains(v, "+") && op != "==" && op != "!=":
				v = "1.0" // the grammar allows a local label only with == and !=
			case op == "~=" && !strings.Contains(v, "."):
				v += ".0"
			}
			parts = append(parts, op+v)
		}
		text := strings.Join(parts, ",")
		ss, err := version.NewSpecifiers(text)
		if err != nil {
			continue
		}
		got, err := fromSpecifiers(ss, ss.String())
		if err != nil {
			t.Fatalf("%q: %v", text, err)
		}
		if want := intersectEach(t, ss); !got.Equal(want) {
			t.Fatalf("%q: merged holes differ from intersecting one at a time", text)
		}
		checked++
	}
	if checked < 2500 {
		t.Errorf("only %d of 5000 generated specifier sets parsed", checked)
	}
}

// Many != specifiers build in n log n time. One at a time, 16,000 took 33 s.
func TestFromSpecifiersManyExclusionsIsFast(t *testing.T) {
	const n = 20000
	parts := make([]string, n)
	for i := range parts {
		parts[i] = "!=" + strconv.Itoa(i)
	}
	ss := mustSpecs(t, ">=10,"+strings.Join(parts, ","))
	start := time.Now()
	s, err := fromSpecifiers(ss, ss.String())
	if err != nil {
		t.Fatal(err)
	}
	// The race detector slows this several times over; skip the timing there.
	if d := time.Since(start); !raceEnabled && d > 5*time.Second {
		t.Errorf("%d exclusions took %v", n, d)
	}
	// One gap between each pair of holes 10..n-1, plus the tail above n-1.
	if got, want := len(s.spans), n-10; got != want {
		t.Errorf("got %d spans, want %d", got, want)
	}
	for _, v := range []string{"9", "10", strconv.Itoa(n - 1)} {
		if s.Contains(mustV(t, v)) {
			t.Errorf("set contains %s", v)
		}
	}
	for _, v := range []string{"10.5", strconv.Itoa(n)} {
		if !s.Contains(mustV(t, v)) {
			t.Errorf("set does not contain %s", v)
		}
	}
}

// A set too large for the memo is returned but not cached.
func TestFromSpecifiersMemoSkipsLargeEntries(t *testing.T) {
	resetSpecMemo(t)
	parts := make([]string, 100)
	for i := range parts {
		parts[i] = fmt.Sprintf("!=1.%d", i)
	}
	ss := mustSpecs(t, strings.Join(parts, ","))
	got, err := FromSpecifiers(ss)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Equal(mustFresh(t, ss)) {
		t.Fatal("wrong set")
	}
	g := specMemo.Load()
	if n, b := g.n.Load(), g.bytes.Load(); n != 0 || b != 0 {
		t.Errorf("memo holds %d entries, %d bytes; want none", n, b)
	}
	if _, ok := g.m.Load(ss.String()); ok {
		t.Error("large entry was cached")
	}
}

// A one-span set with a long version is too large to cache too.
func TestFromSpecifiersMemoSkipsLongVersions(t *testing.T) {
	resetSpecMemo(t)
	ss := mustSpecs(t, "~="+strings.Repeat("1.", 200)+"1")
	if len(mustFresh(t, ss).spans) != 1 {
		t.Fatal("want a one-span set")
	}
	if _, err := FromSpecifiers(ss); err != nil {
		t.Fatal(err)
	}
	if n := specMemo.Load().n.Load(); n != 0 {
		t.Errorf("memo holds %d entries; want none", n)
	}
}

// Ordinary specifiers with several != are still cached.
func TestFromSpecifiersMemoKeepsOrdinaryExclusions(t *testing.T) {
	resetSpecMemo(t)
	ss := mustSpecs(t, ">=1.17,!=1.19.0,!=1.19.1,!=1.19.2,!=1.19.3,!=1.19.4,<2")
	if _, err := FromSpecifiers(ss); err != nil {
		t.Fatal(err)
	}
	if _, ok := specMemo.Load().m.Load(ss.String()); !ok {
		t.Error("not cached")
	}
}

// specMemoEntrySize must not undercount what an entry keeps alive, or the
// byte budget does not hold. Each shape stresses a different part of a set.
func TestSpecMemoEntrySizeIsUpperBound(t *testing.T) {
	shapes := map[string]func(i int) string{
		"short":      func(i int) string { return fmt.Sprintf(">=1.%d,<2", i) },
		"exclusions": func(i int) string { return fmt.Sprintf(">=1.17,!=1.%d.0,!=1.19.1,!=1.19.2,!=1.19.3,!=1.19.4", i) },
		"many !=":    func(i int) string { return fmt.Sprintf("!=%d", i) + strings.Repeat(",!=1", 60) },
		"long >=":    func(i int) string { return fmt.Sprintf(">=%d.", i) + strings.Repeat("1.", 120) + "1" },
		"long ~=":    func(i int) string { return fmt.Sprintf("~=%d.", i) + strings.Repeat("1.", 120) + "1" },
		"long !=.*":  func(i int) string { return fmt.Sprintf("!=%d.", i) + strings.Repeat("1.", 120) + "*" },
		"long >pre":  func(i int) string { return fmt.Sprintf(">%d.", i) + strings.Repeat("1.", 115) + "1rc1" },
		"digits ~=":  func(i int) string { return fmt.Sprintf("~=%d", i) + strings.Repeat("9", 240) + ".0" },
		"local ==":   func(i int) string { return fmt.Sprintf("==1.%d+", i) + strings.Repeat("a", 240) },
	}
	for name, f := range shapes {
		t.Run(name, func(t *testing.T) {
			const n = 200
			sets := make([]Set, n)
			keys := make([]string, n)
			var est int64
			before := liveHeap()
			for i := range sets {
				ss := mustSpecs(t, f(i))
				keys[i] = strings.Clone(ss.String())
				sets[i] = mustFresh(t, ss)
			}
			live := int64(liveHeap() - before)
			for i := range sets {
				est += specMemoEntrySize(keys[i], sets[i])
			}
			runtime.KeepAlive(sets)
			runtime.KeepAlive(keys)
			if live > est {
				t.Errorf("%d entries keep %d bytes; estimate is %d", n, live, est)
			}
		})
	}
}

func liveHeap() uint64 {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.HeapAlloc
}

// A generation rolls over at the byte budget, before the entry cap.
func TestFromSpecifiersMemoByteBudget(t *testing.T) {
	resetSpecMemo(t)
	old := specMemoMaxBytes
	specMemoMaxBytes = 20 * specMemoSpanBytes
	t.Cleanup(func() { specMemoMaxBytes = old })
	for i := 0; i < 200; i++ {
		ss := mustSpecs(t, fmt.Sprintf(">=%d.%d,<%d", i/10, i%10, i/10+1))
		got, err := FromSpecifiers(ss)
		if err != nil {
			t.Fatal(err)
		}
		if !got.Equal(mustFresh(t, ss)) {
			t.Fatalf("spec %d: wrong set", i)
		}
	}
	g := specMemo.Load()
	var sum int64
	count := 0
	g.m.Range(func(k, v any) bool {
		count++
		sum += specMemoEntrySize(k.(string), v.(Set))
		return true
	})
	if count == 0 || sum > specMemoMaxBytes {
		t.Errorf("memo holds %d entries, %d bytes; budget %d", count, sum, specMemoMaxBytes)
	}
	if b := g.bytes.Load(); b != sum {
		t.Errorf("byte count = %d, but entries add up to %d", b, sum)
	}
}
