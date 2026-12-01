// SPDX-License-Identifier: Apache-2.0 OR MIT

package pep440set

import (
	"fmt"
	"math/rand"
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
	vers := []string{"0.9", "1.0", "1.0rc1", "1.0.post1", "1.0.dev0", "1.0+a", "1.1", "1.2", "2.0", "2.0b2", "3"}
	wild := []string{"1", "1.0", "1.1", "2"}
	rng := rand.New(rand.NewSource(3))
	for i := 0; i < 2000; i++ {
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
	}
}

// Many != specifiers build in n log n time. One at a time, 16,000 took 33 s.
func TestFromSpecifiersManyExclusionsIsFast(t *testing.T) {
	const n = 50000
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
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("%d exclusions took %v", n, d)
	}
	// One gap between each pair of holes 10..49999, plus the tail above 49999.
	if got, want := len(s.spans), n-10; got != want {
		t.Errorf("got %d spans, want %d", got, want)
	}
	for _, v := range []string{"9", "10", "49999"} {
		if s.Contains(mustV(t, v)) {
			t.Errorf("set contains %s", v)
		}
	}
	for _, v := range []string{"10.5", "50000"} {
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
