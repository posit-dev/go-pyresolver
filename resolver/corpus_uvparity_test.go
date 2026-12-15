// SPDX-License-Identifier: Apache-2.0 OR MIT

package resolver_test

import (
	"path/filepath"
	"sort"
	"testing"
)

// TestCorpusUVParity solves every corpus set offline and compares the pins,
// name and version both ways, with the pins uv chose for the same roots,
// cutoff and target (testdata/corpus/<set>/uv.txt, recorded by
// TestGenerateCorpusUVPins). It never runs uv. A known difference must be in
// uvDifferences; an entry that no longer differs fails the test as stale.

// uvDifference is one known difference. An empty version means the package is
// absent from that side's pins.
type uvDifference struct {
	set, pkg   string
	gpr, uv    string
	verdict    string // better, worse, neutral or trade-off, for PPM
	reason     string
	ledgerHead string // heading in ~/.ppm-autonomous-run-trial/ledgers/resolver-differences.md
}

// pandas-boto3: pandas needs python-dateutil>=2.9.0 and has no upper bound, so
// dateutil 4.0.0 is decided first. Every boto3 1.x needs botocore, which needs
// dateutil<3. go-pyresolver keeps dateutil 4.0.0 and walks boto3 down to
// 0.0.21 (botocore==1.0.0b3); uv backs dateutil out to 2.9.0.post0 and keeps
// boto3 1.44.15. go-pyresolver is the worse answer. Rows are one per package.
// The 2026-12-08 ledger entry "an unpinned root with a new major is decided
// first and never re-decided" (#23391) explains the cause.
const pandasBotoReason = "go-pyresolver keeps python-dateutil 4.0.0 and walks boto3 down to 0.0.21; uv backs dateutil out to 2.9.0.post0 and keeps boto3 1.44.15"
const pandasBotoLedger = "2026-12-15: corpus parity with uv 0.9.25, 10 frozen sets: 9 identical, pandas-boto3 differs (uv-parity)"

var uvDifferences = []uvDifference{
	{"pandas-boto3", "boto3", "0.0.21", "1.44.15", "worse", pandasBotoReason, pandasBotoLedger},
	{"pandas-boto3", "botocore", "1.0.0b3", "1.44.15", "worse", pandasBotoReason, pandasBotoLedger},
	{"pandas-boto3", "jmespath", "0.10.0", "1.1.0", "worse", pandasBotoReason, pandasBotoLedger},
	{"pandas-boto3", "python-dateutil", "4.0.0", "2.9.0.post0", "worse", pandasBotoReason, pandasBotoLedger},
	{"pandas-boto3", "bcdoc", "0.16.0", "", "worse", "boto3 0.0.21 dependency; " + pandasBotoReason, pandasBotoLedger},
	{"pandas-boto3", "docutils", "0.23", "", "worse", "bcdoc 0.16.0 dependency; " + pandasBotoReason, pandasBotoLedger},
	{"pandas-boto3", "futures", "2.2.0", "", "worse", "boto3 0.0.21 dependency; " + pandasBotoReason, pandasBotoLedger},
	{"pandas-boto3", "tzdata", "2026.6", "", "worse", "python-dateutil 4.0.0 dependency; " + pandasBotoReason, pandasBotoLedger},
	{"pandas-boto3", "s3transfer", "", "0.19.3", "worse", "boto3 1.44.15 dependency; " + pandasBotoReason, pandasBotoLedger},
	{"pandas-boto3", "urllib3", "", "2.8.0", "worse", "botocore 1.44.15 dependency; " + pandasBotoReason, pandasBotoLedger},
}

func TestCorpusUVParity(t *testing.T) {
	known := map[string]bool{}
	for _, s := range corpusSets {
		known[s.name] = true
	}
	for _, d := range uvDifferences {
		if !known[d.set] {
			t.Errorf("allowlist entry %s/%s names a set that is not in corpusSets", d.set, d.pkg)
		}
		if d.gpr == d.uv {
			t.Errorf("allowlist entry %s/%s has the same version %q on both sides", d.set, d.pkg, d.gpr)
		}
		switch d.verdict {
		case "better", "worse", "neutral", "trade-off":
		default:
			t.Errorf("allowlist entry %s/%s: verdict %q is not better, worse, neutral or trade-off", d.set, d.pkg, d.verdict)
		}
		if d.reason == "" || d.ledgerHead == "" {
			t.Errorf("allowlist entry %s/%s needs a reason and a ledger heading", d.set, d.pkg)
		}
	}

	for _, set := range corpusSets {
		t.Run(set.name, func(t *testing.T) {
			uv := ecosystemGolden(t, filepath.Join(corpusDir, set.name, "uv.txt"))
			if len(uv) == 0 {
				t.Fatal("uv.txt has no pins, so nothing would be compared")
			}
			gpr := solveCorpus(t, set.name).pins

			allowed := map[string]uvDifference{}
			for _, d := range uvDifferences {
				if d.set == set.name {
					allowed[d.pkg] = d
				}
			}
			// The union of both sides' names, so a package only one side pins counts.
			seen := map[string]bool{}
			var pkgs []string
			for _, m := range []map[string]string{gpr, uv} {
				for n := range m {
					if !seen[n] {
						seen[n] = true
						pkgs = append(pkgs, n)
					}
				}
			}
			sort.Strings(pkgs)

			for _, pkg := range pkgs {
				g, u := gpr[pkg], uv[pkg]
				d, ok := allowed[pkg]
				switch {
				case g == u && ok:
					t.Errorf("stale allowlist entry: %s now pins %q on both sides, remove its row", pkg, g)
				case g == u:
				case !ok:
					t.Errorf("%s: go-pyresolver %q, uv %q, and the difference is not allowlisted", pkg, g, u)
				case d.gpr != g || d.uv != u:
					t.Errorf("%s: go-pyresolver %q, uv %q, but the allowlist says %q and %q", pkg, g, u, d.gpr, d.uv)
				}
				delete(allowed, pkg)
			}
			// What is left names a package neither side pins.
			for pkg := range allowed {
				t.Errorf("stale allowlist entry: %s is pinned by neither side", pkg)
			}
		})
	}
}
