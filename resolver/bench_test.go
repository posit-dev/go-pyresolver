// SPDX-License-Identifier: Apache-2.0 OR MIT

// The Phase 3 exit-gate resolution benchmark for RFD 0001
// (rstudio/package-manager#18651): cold and warm resolution wall time,
// allocations, and MetadataIndex call counts over a fixed corpus.
//
// # What cold and warm mean here
//
// Cold is a fresh index.RSFIndex over an already-open snapshot: nothing decoded
// and nothing parsed, so every version list and every version's dependency blob
// is read, decompressed and parsed during the resolution. Warm is the same
// requirements resolved again against the same RSFIndex, whose decode cache and
// parsed memos are now populated. Both build a new provider and run the solver
// from scratch -- nothing memoizes a resolution.
//
// Cold is not "warm plus I/O". The memos pay off WITHIN one resolution too,
// because a backtracking solver asks about the same version repeatedly, which
// is why cold improved 1.1x to 2.3x alongside warm's 2.3x to 4.3x.
//
// Opening the snapshot is measured separately (BenchmarkOpenSnapshot) and is
// deliberately NOT part of cold. pypirsf.Open scans every record to build the
// name-to-offset table, so its cost is proportional to the corpus and belongs
// to process startup; charging it to one resolution would say more about how
// many packages PyPI has than about the resolver.
//
// # There is no CDN in this measurement, and that is not an omission
//
// RFD Rev 15 put requires_dist, requires_python and provides_extra in the PyPI
// RSF. Resolution reads that file in-process: no HTTP request, no database.
// Only index.Files() is CDN-backed, and RSFIndex does not serve it at all. So a
// "cold CDN" is not a variable this gate has, and inventing one would describe
// a system that does not exist.
//
// # Corpus, environment, vantage point
//
// Corpus: benchCorpus in bench_corpus_test.go -- committed, with the reason for
// each entry. Environment: CPython 3.11.4 on linux/x86_64 (testEnv), which
// fixes every marker evaluation. Snapshot: PYPIRSF_TEST_FILE, defaulting to the
// committed excerpt index/testdata/pypi-trimmed.rsf so this runs in CI.
//
// The published numbers were measured on:
//
//	Apple M4 Max (16 cores), macOS 26.6 (25G72), go1.26.4 darwin/arm64
//	snapshot ~/.cache/ppm-rsf/prod.rsf, 981 MB, 932,861 packages, dated 2026-08-04
//
//	PYPIRSF_TEST_FILE=~/.cache/ppm-rsf/prod.rsf \
//	  go test ./resolver/ -run '^$' -bench 'BenchmarkResolve' -benchtime 10x -benchmem
//
// A benchmark never runs under `go test ./...`, so the 981 MB snapshot is never
// required by CI; the excerpt is the default and needs nothing.
//
// # Measured, 2026-08-13, on the machine above
//
// # ⚠️ THE RANKING RESULT, measured 2026-08-13 — READ THIS FIRST
//
// The section below this one says "whatever is left is not index calls" and asks
// what it is. It is the SORT, and it was 83-86% of a Candidates call.
//
// Two independent causes, and the fix for each is in this repository:
//
//   - The solver re-asks about a package on every round it reconsiders it, and
//     every call re-ranked that package's versions from scratch. app-set's
//     ranking work spans 87 Versions() calls over 18 distinct packages, and
//     wide-versions' spans 17 calls over 7 -- reuse factors of 4.8 and 2.4.
//     Provider now memoizes the ranked FULL version list per package for the
//     life of the resolution; see provider.rankedVersions. The distinct counts
//     are measured, not estimated: after the memo, versions/op below IS the
//     number of distinct package names.
//
//     ⚠️ Equivalence for this one is not an argument. 4,007 resolutions against
//     the production snapshot -- the seven corpus entries plus 4,000 sampled
//     package names -- produce byte-identical transcripts before and after:
//     identical pins, identical decision ORDER, identical activated extras, and
//     identical failure report text on the 1,605 that fail. 48 cases where either
//     side hit an 8-second deadline are excluded, because the deadline is wall
//     clock and the two builds do not share one.
//
//   - index.RSFIndex returns versions ASCENDING and the default Newest policy
//     wants them descending, so sort.SliceStable was handed its worst case on
//     essentially every call: about 7 Policy.Less calls per element, 43,709 of
//     them to order app-set's 6,040 candidate versions. candidate.Rank now
//     classifies the input in one linear pass and reverses it when it can.
//
// Warm, ten iterations, full snapshot, against base 73d820a. MEDIAN OF THREE
// RUNS per side, and the two sides INTERLEAVED round by round rather than run in
// two blocks, so ambient load lands on both.
//
// ⚠️ Medians, not means, and this run shows why: another process was busy during
// the first round, putting the baseline's small-tree at 8.10 ms against 4.31 and
// 4.22, and extras at 15.63 against 9.65 and 9.68. A mean would have carried
// those into the published figures. The optimized side's three runs agreed within
// 12% throughout.
//
// ⚠️ Measured against the CORRECTED backtracking entry from #38, the one that
// genuinely backs out. An earlier draft of this table carried the retired
// `pandas, numpy<2` entry and its numbers are not comparable.
//
//	entry            warm ms            candvers      Metadata
//	                 before   after     before after  before after
//	single-no-deps      1.77    0.28      130    65      3     3    6.3x faster
//	small-tree          4.31    1.39      984   254     30    30    3.1x
//	extras              9.68    1.90     1658   321     43    43    5.1x
//	app-set            67.10    5.67     6040   943    105   105   11.8x
//	wide-versions      80.33   15.02     7206  4647     24    24    5.3x
//	backtracking       24.51    3.29     2495   351     42    42    7.5x
//	unsatisfiable       0.73    0.51      124   124      3     3    1.4x
//
// Cross-checked against the independent 2x2 below, which measured the same three
// large entries in a separate interleaved session: 11.69x, 5.40x and 7.55x
// against 11.8x, 5.3x and 7.5x here.
//
// candvers is the metric the found/rank change did not move AT ALL, and this is
// what moves it: it sums len(Versions()) over calls, so it falls exactly when a
// package stops being asked twice. Metadata calls are UNCHANGED, which is the
// point -- this change reads no less data, it just stops re-sorting it.
//
// ⚠️ THE BACKTRACKING ENTRY IS THE ONE TO READ. It is the only entry whose whole
// purpose is that the solver reconsiders the same package repeatedly, which is
// precisely what the memo targets, and it has both the largest candvers drop of
// the corpus (7.1x, 2,495 to 351) and the largest Versions() drop (30 calls to
// 6). Its 7.5x is above the 6.3x single-no-deps shows and above what the retired
// entry showed, which is what one would predict of the entry built to provoke
// repeated candidacy queries, and is now measured rather than predicted.
//
// Warm allocations fell with the time, and by more:
//
//	entry            warm B/op          warm allocs/op
//	                 before    after    before      after
//	single-no-deps     1.6 MB   0.5 MB      40,110      5,579
//	small-tree         5.4 MB   2.4 MB      86,227     26,419
//	extras            10.6 MB   3.3 MB     197,257     38,670
//	app-set           67.2 MB   8.7 MB   1,444,306    123,869
//	wide-versions     80.9 MB  20.0 MB   1,645,844    346,002
//	backtracking      25.5 MB   7.4 MB     517,430     55,015
//	unsatisfiable      1.2 MB   1.0 MB      15,534     10,221
//
// ⚠️ The "before" allocation column is LOWER than the one an earlier draft
// carried (app-set 1,496,571) because the base moved: #39 took roughly 3.5% of
// app-set's allocations out on its own. That is #39's win, not this one's, and it
// is why the base column had to be re-measured rather than carried forward.
//
// ⚠️ The <1 ms warm gate is now met by TWO entries rather than one --
// single-no-deps at 0.28 ms joins unsatisfiable at 0.51 ms, and small-tree at
// 1.39 ms is close. The other four still miss, by 1.9x (extras), 3.3x
// (backtracking), 5.7x (app-set) and 15.0x (wide-versions), against 9.7x, 24.5x,
// 67x and 80x before. The gate is still not met, and what stands between is no
// longer this package -- see "Where the cost is now".
//
// # ⚠️ Attribution against #39, because the two wins are NOT separable by subtraction
//
// #39 (pep440set.Contains probing with a stack-held position instead of
// materializing a bound) landed between the two measurements above, and it sits
// INSIDE Candidates. Its own merged claim is deliberately conservative: a
// deterministic allocation reduction and 3-5% wall clock on a few entries. That is
// its effect on the code as it then was.
//
// The two interact, so the 2x2 was measured rather than inferred -- all four cells
// interleaved in ONE session, medians of three, so no cell is compared across
// sittings:
//
//	cell                          app-set   wide-versions   backtracking
//	A  00e608e  neither             69.15           89.34          25.25
//	B  73d820a  #39 only            68.04           79.47          24.84
//	C  58f90fd  ranking only         7.53           16.44           3.66
//	D  both                          5.82           14.73           3.29
//
//	#39 alone            A -> B      1.02x           1.12x          1.02x
//	ranking alone        A -> C      9.19x           5.43x          6.90x
//	#39 on top of both   C -> D      1.29x           1.12x          1.11x
//	ranking on top of #39  B -> D   11.69x           5.40x          7.55x
//	both                 A -> D     11.88x           6.07x          7.68x
//
// ⚠️ Read the third row. #39 is worth 1.02x on app-set alone and 1.29x once the
// sort is gone -- it got MORE valuable, and the reason is mechanical rather than
// lucky: Contains was 4.4% of a Candidates call before the ranking work and 28.6%
// after, so the same absolute saving is a much larger share of a much smaller
// total. Neither change should be credited with the other's contribution, and the
// combined figure decomposes as above rather than as a product of two independent
// wins.
//
// The table at the top of this section is the ranking change measured as a delta
// from B, the current base, which is the honest number for it today.
//
// # The mechanism, isolated
//
// From BenchmarkPolicyLessCalls and BenchmarkSelectFirst in candidate/, which
// count Policy.Less calls rather than timing a whole resolution.
//
// On an ASCENDING input -- what index.RSFIndex actually returns -- the detection
// pass replaces about 9.8 comparisons per element with exactly one:
//
//	n        detect   sort     ratio
//	    64       63      604    9.6x
//	 4,096    4,095   40,188    9.8x
//	14,000   13,999  137,387    9.8x
//
// ⚠️ And on a SHUFFLED input, where detection fails and the sort has to run
// anyway, it costs 2 or 3 extra comparisons TOTAL -- 243,629 against 243,626 at
// n=14,000 -- because the pass breaks at the first pair that rules both shapes
// out. The regression case is not a tradeoff; it is free.
//
// BenchmarkSelectFirst answers the other obvious idea, partial selection, by
// measuring it: one linear max-scan finds the top-ranked version in n-1
// comparisons, 9.8x to 10.0x faster than sorting and allocating nothing. Real,
// and strictly dominated. The memo answers the same question in 2.7 to 3.8 ns
// with no comparisons at all, because after the first call the list is already
// ranked -- and the solver asks 2.4 to 4.8 times per package per resolution.
// A per-call algorithm cannot beat not running.
//
// ⚠️ The scan number is a LOWER bound on a real partial-selection implementation,
// not an estimate of one: it finds only the single best element and cannot
// produce the second-best, which Candidates needs whenever the best version turns
// out to be unusable.
//
// # Where the cost is now
//
// From `pprof -peek Candidates` on the warm app-set and wide-versions entries
// after the change. Candidates is 32.7% of samples, down from 45-47%:
//
//	Candidates                        100%
//	  rankedVersions                 64.0%   once per PACKAGE now, not per call
//	    candidate.Rank               31.3%     the linear detection pass
//	    index.Versions               32.7%     version.Parse of the memoized keys
//	  pep440set.Set.Contains         28.6%   per version per call
//	    pep440set.atBound            23.8%     BUILDING the probe bound
//	    containsBound                 4.1%     comparing it to the spans
//	  usable                          6.8%
//
// Two things to read off that. First, the detection pass and the key parse are
// both once-per-package costs now, so they scale with the closure rather than
// with the search. Second, the remaining per-call cost is not the span walk that
// an "intersect by binary search" idea would remove -- it is CONSTRUCTING the
// bound for each version, 83% of Contains and 37.8% of the resolution's
// allocations. A probe memoized alongside the ranked list would remove it
// without needing versions to be contiguous, which
// provider.TestInRangeIsNotContiguous measures they are not: 4.18% of production
// packages have their admitted set split by a pre-release.
//
// ⚠️ What dominates the resolution as a whole is now garbage collection --
// gcDrain is 30.6% of samples -- and the solver's own set algebra, not this
// module's provider. The next honest measurement is of go-pubgrub's conflict
// resolution, not of Candidates.
//
// ⚠️ THAT SECTION IS SUPERSEDED IN ONE ROW. "CONSTRUCTING the bound for each
// version, 83% of Contains" was the diagnosis; #39 removed the bound and the
// release-key change below removed what remained under it. Contains is now
// 0.6% of samples on app-set, and the "probe memoized alongside the ranked
// list" idea it proposes has nothing left to buy. The rest of the section
// stands.
//
// # THE RELEASE-KEY RESULT, measured 2026-08-14 against 6c13230 (v0.6.0)
//
// pep440set derived a version's (epoch, release) group key by rendering the
// version back to TEXT with BaseVersion() and splitting it apart again, once
// per candidate version per Contains call. It now asks gpp for
// version.ReleaseKey, which reads the parsed Version's own fields.
//
// Medians of three interleaved rounds, ten iterations, full snapshot. A fourth
// round was run afterwards against the PUBLISHED gpp v0.7.0 rather than a local
// replace, and reproduced every entry within noise (app-set 1.40x, wide-versions
// 1.24x) except unsatisfiable; see the warning below it.
//
//	entry            warm ms          warm allocs/op
//	                 before  after    before    after
//	single-no-deps     0.21   0.15    3,637     2,260    1.38x / 1.61x fewer
//	small-tree         1.06   0.80   19,393    10,908    1.32x / 1.78x
//	extras             1.45   1.08   29,391    15,102    1.35x / 1.95x
//	app-set            4.54   3.27   96,318    42,415    1.39x / 2.27x
//	wide-versions      8.11   6.74  197,228   127,659    1.20x / 1.54x
//	backtracking       2.78   2.33   43,304    21,015    1.19x / 2.06x
//	unsatisfiable      0.33   0.31    6,448     5,168    1.07x / 1.25x
//
//	entry            cold ms          cold allocs/op
//	                 before  after    before    after
//	single-no-deps     0.27   0.23    4,365     2,982    1.17x / 1.46x
//	small-tree         1.41   1.10   23,609    15,107    1.28x / 1.56x
//	extras             1.82   1.46   34,630    20,354    1.25x / 1.70x
//	app-set            5.94   4.70  118,465    64,533    1.26x / 1.84x
//	wide-versions     13.14  11.86  276,776   207,206    1.11x / 1.34x
//	backtracking       6.22   5.26   89,097    66,832    1.18x / 1.33x
//	unsatisfiable      0.55   0.51    9,256     7,974    1.08x / 1.16x
//
// ⚠️ READ THE ALLOCATION COLUMN. The saving is not arithmetic, it is garbage:
// app-set allocates 2.27x less warm while running 1.39x faster.
//
// In the warm profile Set.Contains falls from 41% of resolver.Resolve to 24% on
// app-set, and from 33% to 14% on wide-versions -- 3.1x and 3.8x fewer samples
// in absolute terms. The group key was 82% of Contains on app-set and 74% on
// wide-versions before.
//
// ⚠️ AGAINST Resolve, NOT against total samples. The denominator has to be
// something the change does not move, and total samples is not: removing this
// allocation shrinks the profile's garbage-collection share too, so a
// "% of samples" figure would credit this change with that as well. The same
// binary's Contains share swings by 7x purely by changing -benchtime.
//
// ⚠️ strings.Split leaves the profile entirely, but math/big.nat.itoa and
// version.writeRelease DO NOT: ensurePub still renders the public spelling,
// which this change does not touch. They fall from 2.3% and 1.6% of samples
// under Contains to below the sampling floor, which is not the same as gone.
//
// ⚠️ unsatisfiable IS NOT MEASURABLY FASTER. Its 1.07x is a median of three, and
// a fourth confirmation round put it at 0.96x -- slower. Read it as no change.
// That is the prediction met rather than a disappointment: it fails before
// enumerating many candidates, so it makes the fewest Contains calls in the
// corpus and has the least to gain. Its allocations do fall, by 1.25x, which is
// the effect appearing where the mechanism says it should. An entry that gained
// where it has no mechanism to would mean the measurement, not the change, was
// doing the work.
//
// ⚠️ THIS IS MEASURED WITHOUT THE PARSED-VERSION MEMO, and the two are NOT
// additive. After this change the largest remaining warm cost is version.Parse
// inside index.Versions -- 16.9% of samples on wide-versions -- which is exactly
// what that memo removes. Whichever lands second must re-measure against the
// first rather than carrying this column forward, for the same reason #39 and the
// ranking change needed a 2x2.
//
// # ⚠️ THE found/rank RESULT, measured 2026-08-13
//
// Both sides below were measured in ONE session on this machine, warm, ten
// iterations, against the full snapshot: origin/main immediately before the
// found/rank provider, and the provider itself.
//
//	entry            warm ms            Metadata calls
//	                 before   after     before  after
//	single-no-deps      1.79    1.74       131      3     43.7x fewer calls
//	small-tree          6.47    4.54       290     30      9.7x
//	extras             13.39   10.03       661     43     15.4x
//	app-set           257.52   70.76      4750    105     45.2x
//	wide-versions     181.02   82.18      4549     24    189.5x
//	backtracking        9.85    7.00       435     13     33.5x
//	unsatisfiable       0.88    0.80        37      3     12.3x
//
// ⚠️ THE CALL COUNT WAS NOT THE BINDING CONSTRAINT ON THE WARM TARGET. Cutting
// Metadata reads by up to 190x moved wall time by 1.03x to 3.64x, and the <1 ms warm
// gate is still met by exactly ONE entry (unsatisfiable) — the same one that met it
// before. This section used to argue "the call count has to fall"; it fell, hard, and
// the gate did not move. Whatever is left is not index calls.
//
// Where it went is visible in the table: candvers is UNCHANGED (app-set still 6040)
// because it sums len(Versions()) and the solver still asks for the same version
// lists. The remaining cost is in walking and intersecting those lists — set algebra
// and version comparison — not in reading metadata. That is the next thing to
// measure, and rstudio/package-manager#19713 is about exactly that path.
//
// ⚠️ ANSWERED, and half wrong. It was version COMPARISON, in candidate.Rank's sort,
// at 83-86% of a Candidates call — see the ranking section at the top. It was NOT
// the set algebra: pep440set.Set.Contains, the whole intersection step, was 4.4% on
// app-set and 5.2% on wide-versions. This paragraph named two suspects and the
// profile convicted one of them.
//
// ⚠️ The `backtracking` row above measured NO BACKTRACKING. The entry was
// `pandas, numpy<2`, which pinned pandas 3.0.5 — the newest published pandas — so
// nothing was backed out of and it was an ordinary resolve under a misleading name.
// The entry has since been tightened to `numpy<1.26`, which pins pandas 2.x and does
// back out, and benchEntry.MustNotBeNewest now FAILS the benchmark if it ever stops
// doing so.
//
// ⚠️ The corrected entry costs 42 Metadata and 30 Versions calls against the old
// entry's 13 and 9, but do NOT read that 3.2x as the price of backtracking. Most of
// it is a bigger closure: pandas 2.x pulls pytz and tzdata that pandas 3.x does not,
// taking the resolution from 4 pins to 6. Pinning `pandas==2.3.3` with the same
// numpy bound — same 6-package closure, nothing to back out of — costs 26 Metadata
// and 20 Versions. So 13 → 26 is the closure and only 26 → 42, about 1.6x, is the
// repeated asking.
//
// So: the 9.85 → 7.00 ms row is real, but it is a measurement of an ordinary resolve,
// not of backtracking. Re-run the benchmark for a backtracking figure; do not read
// one out of the table above. The RANKING table at the top of this file is measured
// against the corrected entry and is the one to read for a backtracking figure.
//
// # Everything below predates the found/rank change
//
// ⚠️ EVERY FIGURE IN THE REST OF THIS COMMENT PREDATES IT and none of them describe
// the current provider. They were taken when Provider.Candidates returned an exact
// count and therefore tested every in-range version for usability. Candidates now
// stops at the first usable version, which cut Metadata calls by 9.7x to 189.5x
// across these same entries -- see CHANGELOG.md for the current table. Kept because
// they are the BEFORE side of that comparison and because the cost analysis they
// support is what motivated the change; re-run the benchmark for current numbers
// rather than reading them here.
//
// Two of the columns need care even as history. `cand` is not "candidate versions
// the resolution walked": it SUMS len(Versions()) over calls, so a package asked
// about twice contributes its list twice -- certifi's 130 is 2 x 65 published
// versions, not 130 releases. And `meta` counted one read per in-range version per
// round, so certifi's 131 is 65 + 65 + 1 for the decided version's Dependencies.
//
// Ten iterations per entry, cold and warm in one run, before and after the
// parsed memo added to index.RSFIndex. Times are per resolution; idx is total
// MetadataIndex calls, of which meta is Metadata; cand is as described above;
// pins is the size of the closure. Both columns of each pair were measured in the
// same session on the same machine; two repeat runs of each reproduced every
// figure within 3%.
//
// Every figure below is the mean of TWO full runs; the two agreed within 3%
// except where noted.
//
//	entry            cold ms          warm ms         idx    meta    cand   pins
//	                 before  after    before  after
//	single-no-deps     4.14   3.00      4.25   1.89    133     131     130      1
//	small-tree        23.83  12.07     24.24   6.86    313     290     984      7
//	extras            46.45  20.33     46.74  13.60    695     661    1658      8
//	app-set          670.77 302.48    677.60 261.14   4837    4750    6040     18
//	wide-versions    530.27 396.00    531.95 182.90   4566    4549    7206      7
//	backtracking      44.40  25.03     44.37  10.22    444     435     769      4
//	unsatisfiable      3.33   3.15      3.18   0.90     39      37     124      0
//
//	entry            warm B/op         warm allocs/op
//	                 before    after   before      after
//	single-no-deps     3.9 MB   2.1 MB    104,384     46,165
//	small-tree        27.1 MB  12.7 MB    511,426    144,260
//	extras            48.4 MB  21.5 MB    971,659    290,753
//	app-set          755.1 MB 443.8 MB 12,291,462  5,114,833
//	wide-versions    661.1 MB 357.5 MB 10,649,006  3,960,988
//	backtracking      44.1 MB  17.3 MB    822,959    214,226
//	unsatisfiable      3.9 MB   2.1 MB     70,828     21,405
//
// Index call counts are IDENTICAL before and after, which is the point: the memo
// makes each call cheaper and removes none. See the COUNT paragraph below.
//
// # What the defensive copy costs, measured rather than assumed
//
// Metadata copies RequiresDist, ProvidesExtra and each requirement's Extras
// before handing them back (see index/rsfindex.go's cloneMetadata). The Extras
// copy is the one with a per-element cost that varies by corpus, so it was
// counted rather than waved through: one allocation per requirement carrying a
// bracketed extra, and across the corpus that is 0% of requirements on five
// entries, 0.95% on app-set (630 per resolution) and 14.4% on wide-versions
// (2,430 per resolution). Those are 0.012% and 0.061% of each entry's warm
// allocations, and they account for the whole warm allocs/op delta against a
// build without the copy, to the allocation: app-set +628 observed against +630
// predicted, wide-versions +2,430 against +2,430.
//
// Opening the snapshot: 233 ms, 141 MB, for 932,861 records. Retained heap
// attributable to one resolve rose from 0.40 MB to 2.54 MB (app-set) and from
// 1.36 MB to 5.31 MB (wide-versions), against a ~64 MB post-open baseline --
// allocation churn and retained heap moved in opposite directions, so both are
// reported.
//
// # Verdict against the Phase 3 exit gate
//
// The gate in RFD 0001 Section 9 is <100 ms cold and <1 ms warm, and the RFD
// records both as estimates.
//
//   - COLD: met by five of seven entries, missed by two -- app-set at 302 ms
//     (3.0x, was 6.7x) and wide-versions at 396 ms (4.0x, was 5.3x).
//   - WARM: met by one of seven, and only just. unsatisfiable STRADDLES the
//     line: 0.90 ms here, and 0.97-1.03 ms across six runs of 500 in an earlier
//     session with a median near 0.98 -- one of those six is over. Call it "at
//     the line", not "passed". The other six miss by 1.9x (single-no-deps), 6.9x
//     (small-tree), 10.2x (backtracking), 13.6x (extras), 183x (wide-versions)
//     and 261x (app-set), against 3.2x to 678x before.
//
// ⚠️ Warm is 2.3x to 4.3x faster THAN IT WAS, which is not the same claim as
// warm being that much faster than cold, and an earlier draft of this note
// conflated the two. Warm against cold, after: 1.16x (app-set) to 3.5x
// (unsatisfiable). What changed is that the two benchmarks now measure
// different things at all -- before, warm was within 3% of cold everywhere.
//
// # Where the cost went, after the memo
//
// From `go tool pprof -top -cum` on BenchmarkResolveWarm/app-set, 2.49 s of
// samples inside Resolve. Percentages are OF RESOLVE, not of total samples:
//
//	Candidates                     2.49 s  100.0% of Resolve
//	  usable                       1.91 s   76.7%
//	    expandRequirements         1.32 s   53.0%
//	      marker.Evaluate          1.07 s   43.0%
//	      pep440set.FromSpecifiers 0.71 s   28.5%
//	    interpreterDependency      0.49 s   19.7%   (Specifiers.Check)
//	    Metadata                   0.10 s    4.0%
//	  candidate.Rank               0.48 s    19.3%  (sort.SliceStable)
//
// Metadata was 47.3% of Resolve and requirement.Parse alone was 41.0%. Metadata
// is now 4.0% and requirement.Parse does not appear in the top 250 nodes at all.
//
// ⚠️ An earlier draft of this note said Metadata was "below the profiler's
// cutoff", which was true only of the node count that draft happened to ask for.
// It is a real 4.0%, and a claim of the form "does not appear" is a claim about
// the flag, not about the code.
//
// What dominates instead is the work expandRequirements does WITH the parsed
// requirements: evaluating each one's PEP 508 marker against the target
// environment, and converting its specifiers into a pep440set. Both re-run per
// candidate version, and both are pure functions of (memoized requirement, fixed
// environment) -- so the next constant-factor win is a memo of the PROJECTION,
// keyed by (package, version, extra), not of the metadata. version.Parse is
// still 34% of Resolve, but it is now parsing SPECIFIER OPERANDS inside
// FromSpecifiers rather than version keys.
//
// ⚠️ HISTORICAL as of go-python-packaging v0.6.0. This paragraph used to warn
// that the projection memo would re-open a data race: a pep440set.Set holds
// bounds, a bound holds a version.Version and a *posKey whose pub is another, and
// Set is copied BY VALUE -- so a memoized Set shares parsed versions with every
// goroutine that reads it, and Set.Singleton() hands sp.lo.v straight out. That
// was safe under v0.5.0 only incidentally, because after #33 the sole surviving
// Compare call site was reached once the release lengths already matched, making
// Padding a no-op; reordering cmpBound's discriminators would have brought it
// back.
//
// Sharing a parsed version.Version is no longer a race at all. v0.6.0 pads into a
// fresh slice, and index.RSFIndex memoizes parsed versions on exactly that basis.
// So the projection memo is free of THIS objection, and cmpBound's discriminators
// can be reordered on their merits.
//
// ⚠️ What has not changed is that the memo would be keyed by (package, version,
// extra) and would retain parsed structure for the life of whatever holds it. See
// index/rsfindex.go's retention note: a bounded key set is not bounded memory,
// and that is the question that memo owns.
//
// Two upstream costs are now visible that the parse used to hide, and both are
// in go-python-packaging's dependency rather than in this module:
// version.Version.Compare is 26% of Resolve, and reflect.DeepEqual -- called as
// a fast path from go-version's part.Parts.Compare -- is 15% on its own.
//
// # What no amount of caching will fix — RESOLVED, and kept as the reasoning
//
// ⚠️ This section diagnosed the problem the found/rank change then fixed, so read it
// in the past tense. Candidates no longer returns an exact count and no longer walks
// every in-range version; the call count did fall, and it fell without the interface
// change this section anticipated needing, exactly as the closing paragraph
// predicted. What follows is why, kept because the diagnosis is the argument for the
// change and because its numbers are the BEFORE side.
//
// The COUNT: this provider returns an EXACT count, so it calls usable on every
// in-range version that pre-release policy admits, and usable computes the
// version's full dependencies. That is what makes index calls scale with candidate
// versions rather than with the closure -- certifi has no dependencies at all, 130
// in-range versions, and costs 131 Metadata calls: one per version to establish
// usability, plus one for the version actually decided. Caching cannot remove
// them, because it is a call count rather than a constant.
//
// ⚠️ What forces the exact count is NOT the zero-exactness rule, and an earlier
// version of this comment said it was ("a count that is zero exactly when
// nothing satisfies, SO an exact count means testing every version"). That does
// not follow, and the distinction is directional:
//
//   - A NONZERO answer is existence, and existence is settled by finding one
//     usable version and stopping. This is the common case.
//   - A ZERO answer cannot be short-circuited. Proving nothing in range is usable
//     requires testing all of it, and that half IS correctness-bearing --
//     go-pubgrub derives KindNoVersions from exactly this. That cost is
//     irreducible.
//
// So it is the MAGNITUDE of a nonzero count that forces the walk in the cases that
// dominate, and go-pubgrub consumes the magnitude only in its PACKAGE-choice
// heuristic -- which package to work on next, not which version, since the
// provider hands back best itself. Its own documentation and both prose sources
// agree that heuristic is tunable rather than correctness-bearing. What an exact
// count costs, then, is paying the zero-case walk on every package instead of only
// on the packages where the answer really is "nothing".
//
// This is what the warm target turns on. At app-set's 4,837 index calls, a 1 ms
// warm resolution allows 207 ns per call end to end; the memo brought the cost
// per call down by a factor of 2.6 and it needs another factor of 261. Caching
// cannot get there; the call count has to fall.
//
// ⚠️ And it can fall WITHOUT an interface change. go-pubgrub already documents the
// magnitude as approximable, so a provider may rank the in-range versions, stop at
// the first usable one, and report the pre-usability in-range count as the
// magnitude -- all inside the existing contract. Measured that way against the
// production snapshot it read 31.6x fewer metadata records across 200 packages with
// identical pins and identical failure text. Changing the interface is worth doing
// to stop the contract from reading as though an exact count were required, which
// is what this comment got wrong; it is not what unblocks the call count.
//
// Note which entry cleared the warm bar: unsatisfiable, the one that resolves
// nothing, at 39 index calls. The bar is a function of the call count, and only
// the entry with the fewest calls is anywhere near it.
//
// # A second cost profile, when the index is INCOMPLETE
//
// The same benchmark against the committed 139-package excerpt puts the
// backtracking entry at 16.7 s, 24.7 GB and 556 million allocations for ONE
// resolution -- 370x its cost against the full snapshot, on a smaller index. It
// is not a fixture artifact worth dismissing: an index whose packages are
// present but whose transitive dependencies are not is exactly the shape of a
// curated or air-gapped Package Manager repository.
//
// The cost moves somewhere else entirely. `pprof -cum` on that run:
//
//	Resolve                       5.25 s   of 21.1 s of samples
//	  term.Intersect              5.09 s   97% of Resolve
//	    pep440set.Set.Intersect   4.79 s
//	      cmpBound                4.86 s
//	        releaseKey            3.35 s
//
// Index calls are 11,029 and barely register. The work is version-set algebra
// inside the solver's conflict resolution, and under it a `releaseKey` helper
// that re-derived its ordering key from version.BaseVersion() -- a string
// render -- on every bound comparison. So the two regimes have two different
// dominant costs, and a fix aimed at one does nothing for the other.
//
// ⚠️ Those figures are the PRE-FIX baseline: they were taken before
// rstudio/package-manager#19713 derived a bound's key once, which took the same
// resolution to 2.1 s and 4.2 GB. They are kept because the point they make --
// that an incomplete index has a completely different dominant cost from a
// complete one, so the memo above does nothing for it -- survives the fix.
//
// ⚠️ `releaseKey` no longer exists at all: the release-key change above replaced
// it with gpp's version.ReleaseKey, which derives the same key from the parsed
// fields without rendering anything. The profile is kept as history, and the
// frame name in it will not be found in the tree.
//
// The measurement remains the deliverable of rstudio/package-manager#18651. The
// two optimizations now in the module (#19713's set algebra, and the parsed memo
// this file re-baselines) were each landed because this benchmark named them,
// and each is measured here before and after rather than asserted.
package resolver_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/posit-dev/go-pyresolver/candidate"
	"github.com/posit-dev/go-pyresolver/index"
	"github.com/posit-dev/go-pyresolver/pypirsf"
	"github.com/posit-dev/go-pyresolver/resolver"
	"github.com/posit-dev/go-python-packaging/version"
)

// benchFixturePath is the committed excerpt, and benchFileEnv is the SAME env
// var index's and pep440set's real-corpus tests read. One convention across the
// module: whatever snapshot you point those at, you point this at.
const (
	benchFixturePath = "../index/testdata/pypi-trimmed.rsf"
	benchFileEnv     = "PYPIRSF_TEST_FILE"
)

// benchSnapshot opens the snapshot once for the whole benchmark binary.
//
// ⚠️ A MISSING FILE IS A FAILURE, NOT A SKIP, following index/rsfindex_real_test.go:
// a skip would report a green run for a benchmark that measured nothing.
func benchSnapshot(b *testing.B) (*pypirsf.File, bool) {
	b.Helper()

	path := os.Getenv(benchFileEnv)
	excerpt := path == ""
	if excerpt {
		path = benchFixturePath
	} else if strings.HasPrefix(path, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			b.Fatalf("cannot expand %q: %v", path, err)
		}
		path = filepath.Join(home, path[2:])
	}

	file, err := pypirsf.Open(path)
	if err != nil {
		b.Fatalf("pypirsf.Open(%s): %v\n\nThe committed excerpt at %s is what makes this "+
			"benchmark runnable anywhere. Set %s to a full snapshot for the real numbers.",
			path, err, benchFixturePath, benchFileEnv)
	}
	b.Cleanup(func() { _ = file.Close() })
	return file, excerpt
}

// freshIndex is a brand-new RSFIndex over an open file: same bytes, empty
// decode cache. This is what "cold" is.
func freshIndex(b *testing.B, file *pypirsf.File) *index.RSFIndex {
	b.Helper()
	idx, err := index.NewRSFIndex(file, "production")
	if err != nil {
		b.Fatalf("NewRSFIndex: %v", err)
	}
	return idx
}

// checkOutcome fails the benchmark when a resolution did not do what the corpus
// says it does.
//
// Enforced only against a full snapshot. An entry that errors out after two
// index calls produces a beautifully fast number that measures nothing, and
// that is exactly what every entry does against the 139-package excerpt -- so
// there, the outcome is reported rather than asserted.
func checkOutcome(
	b *testing.B, entry benchEntry, idx index.MetadataIndex,
	res *resolver.Resolution, err error, excerpt bool,
) {
	b.Helper()

	if excerpt {
		return
	}
	var re *resolver.ResolutionError
	switch {
	case entry.WantFailure && !errors.As(err, &re):
		b.Fatalf("%s: want a ResolutionError, got err=%v", entry.Name, err)
	case !entry.WantFailure && err != nil:
		b.Fatalf("%s: Resolve: %v", entry.Name, err)
	case !entry.WantFailure && len(res.Pinned) == 0:
		b.Fatalf("%s: resolved to nothing; the benchmark would be timing an empty walk", entry.Name)
	}

	if entry.MustNotBeNewest != "" && !entry.WantFailure {
		checkBackedOut(b, entry, idx, res)
	}
}

// checkBackedOut enforces MustNotBeNewest: the named package must be pinned below
// the newest version this resolution could have SELECTED.
//
// The alternative to asserting this is what already happened once -- an entry named
// `backtracking` that had quietly become an ordinary resolve, still passing.
//
// # ⚠️ Necessary, not sufficient
//
// Pinning below the newest selectable version is evidence that the first choice was
// abandoned only when the constraint driving it is INDIRECT. Bound the driver
// directly -- `pandas<3` rather than `numpy<1.26` -- and the solver picks an older
// pandas on the first try, backing out of nothing, while this check passes happily.
// Measured: `pandas<3, numpy` costs 28 Metadata calls against the real entry's 42.
//
// TestBenchCorpusIsWellFormed is what closes that hole, by refusing an entry whose
// own requirements bound the package named here. The two checks are meant to be read
// together; neither is enough alone.
//
// # ⚠️ The comparand is the newest SELECTABLE version, not the newest published
//
// index.Versions returns everything in the snapshot, pre-releases included, but a
// bare requirement cannot select a pre-release. So comparing against the published
// maximum makes this vacuous for any package whose newest release is an alpha, beta
// or rc: the equality can never hold and the guard passes unconditionally.
//
// That is not hypothetical. The snapshot this was written against carries pandas
// 3.0.0rc0, rc1 and rc2, so during an rc window the published maximum IS a
// pre-release -- and the guard would have switched itself off in exactly the same
// silent way the entry it protects went stale. Six of twenty-eight popular packages
// sampled in that snapshot currently have a pre-release maximum.
func checkBackedOut(b *testing.B, entry benchEntry, idx index.MetadataIndex, res *resolver.Resolution) {
	b.Helper()

	pinned, ok := res.Pinned[entry.MustNotBeNewest]
	if !ok {
		b.Fatalf("%s: %s is not in the resolution, so this entry cannot be measuring a "+
			"back-out of it", entry.Name, entry.MustNotBeNewest)
	}

	all, err := idx.Versions(context.Background(), entry.MustNotBeNewest)
	if err != nil {
		b.Fatalf("%s: versions of %s: %v", entry.Name, entry.MustNotBeNewest, err)
	}

	// The same admission the provider applies, built from the same requirements, so
	// "newest" means the same thing here as it does to the resolution.
	admits := candidate.EnabledPrereleases(mustRequirements(b, entry.Requirements...), nil)

	var newest version.Version
	var found bool
	for _, v := range all {
		if !admits.Admits(entry.MustNotBeNewest, v) {
			continue
		}
		if !found || v.Compare(newest) > 0 {
			newest, found = v, true
		}
	}
	if !found {
		b.Fatalf("%s: no selectable version of %s in the index, so there is nothing for "+
			"MustNotBeNewest to compare against", entry.Name, entry.MustNotBeNewest)
	}

	if pinned.Compare(newest) == 0 {
		b.Fatalf("%s: pinned %s %s, which IS the newest selectable version — so nothing was "+
			"backed out of and this entry is timing an ordinary resolve under a name that "+
			"claims otherwise. That is exactly how it went stale before.\n\n"+
			"⚠️ Fix it by tightening the constraint on what %s DEPENDS ON, not on %s itself. "+
			"Bounding %s directly would make this check pass while still backing out of "+
			"nothing, and TestBenchCorpusIsWellFormed will reject it. Record the new bound "+
			"and the date in the entry's Why.",
			entry.Name, entry.MustNotBeNewest, pinned,
			entry.MustNotBeNewest, entry.MustNotBeNewest, entry.MustNotBeNewest)
	}
}

// report attaches the counted work to the benchmark line.
//
// pinned/op is not a performance number: it is the check that the iteration
// actually resolved something, which matters most on the excerpt where the
// outcome is not asserted.
func report(b *testing.B, c *counts, iters int, pinned int) {
	b.Helper()

	n := float64(iters)
	b.ReportMetric(float64(c.total())/n, "idxcalls/op")
	b.ReportMetric(float64(c.versions)/n, "versions/op")
	b.ReportMetric(float64(c.metadata)/n, "metadata/op")
	b.ReportMetric(float64(c.candidates)/n, "candvers/op")
	b.ReportMetric(float64(c.errs)/n, "idxerrs/op")
	b.ReportMetric(float64(pinned), "pinned")
}

// BenchmarkResolveCold resolves each corpus entry against a freshly created
// index, so no dependency blob has been decoded before the timer starts.
//
// The RSFIndex is created inside the timed region on purpose. It is a struct
// and a map, nanoseconds, and stopping the timer around it per iteration would
// add more noise than it removes.
//
// ⚠️ Cold here is cold in the process, not cold in the kernel. The snapshot's
// pages are in the OS page cache after the first iteration, so this is the cost
// of decoding, not of reading from a disk that has never been read. That is the
// right measurement for a server that has the file open, and it is the wrong
// one for a cold boot; a cold-boot figure would need the page cache purged
// between iterations, which no portable Go benchmark can do.
func BenchmarkResolveCold(b *testing.B) {
	file, excerpt := benchSnapshot(b)
	ctx := context.Background()

	for _, entry := range benchCorpus {
		b.Run(entry.Name, func(b *testing.B) {
			reqs := mustRequirements(b, entry.Requirements...)
			opts := benchOptions(b)

			var (
				c      counts
				iters  int
				pinned int
			)
			b.ReportAllocs()
			for b.Loop() {
				fresh := freshIndex(b, file)
				counting := newCountingIndex(fresh)
				res, err := resolver.Resolve(ctx, reqs, counting, opts)

				b.StopTimer()
				checkOutcome(b, entry, fresh, res, err, excerpt)
				if res != nil {
					pinned = len(res.Pinned)
				}
				c.add(counting)
				iters++
				b.StartTimer()
			}
			report(b, &c, iters, pinned)
			// The loop already checked each outcome; a failing entry still has counts.
			reportSolverStats(b, func() {
				_, _ = resolver.Resolve(ctx, reqs, freshIndex(b, file), opts)
			})
		})
	}
}

// BenchmarkResolveWarm resolves each corpus entry repeatedly against ONE index,
// primed by a resolution that runs before the timer starts.
//
// What is warm is the index's caches: the per-package decode cache, and the
// parsed memos above it. The resolution itself is redone from scratch every
// iteration: nothing memoizes a solve, and nothing memoizes usability across
// resolutions, so the index call COUNT is expected to be identical to cold, and
// is. Only the cost of each call falls. That gap -- same calls, cheaper calls --
// is what the two benchmarks together are for, and it is what was missing when
// the index cached raw strings only.
func BenchmarkResolveWarm(b *testing.B) {
	file, excerpt := benchSnapshot(b)
	ctx := context.Background()

	for _, entry := range benchCorpus {
		b.Run(entry.Name, func(b *testing.B) {
			reqs := mustRequirements(b, entry.Requirements...)
			opts := benchOptions(b)
			idx := freshIndex(b, file)

			// Prime it. Everything the corpus entry touches is decoded once
			// here, outside the timer, which is what makes the loop warm.
			warm, err := resolver.Resolve(ctx, reqs, idx, opts)
			checkOutcome(b, entry, idx, warm, err, excerpt)

			var (
				c      counts
				iters  int
				pinned int
			)
			b.ReportAllocs()
			for b.Loop() {
				counting := newCountingIndex(idx)
				res, err := resolver.Resolve(ctx, reqs, counting, opts)

				b.StopTimer()
				checkOutcome(b, entry, idx, res, err, excerpt)
				if res != nil {
					pinned = len(res.Pinned)
				}
				c.add(counting)
				iters++
				b.StartTimer()
			}
			report(b, &c, iters, pinned)
			reportSolverStats(b, func() {
				_, _ = resolver.Resolve(ctx, reqs, idx, opts)
			})
		})
	}
}

// BenchmarkOpenSnapshot measures pypirsf.Open plus NewRSFIndex: the once-per-
// process cost of making a snapshot resolvable.
//
// Reported separately because it is not part of any resolution, and because it
// is the one number in this file that scales with the size of the corpus rather
// than with the size of the request. Run it with -benchtime=1x against a full
// snapshot unless you want to wait.
func BenchmarkOpenSnapshot(b *testing.B) {
	path := os.Getenv(benchFileEnv)
	if path == "" {
		path = benchFixturePath
	} else if strings.HasPrefix(path, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			b.Fatalf("cannot expand %q: %v", path, err)
		}
		path = filepath.Join(home, path[2:])
	}

	b.ReportAllocs()
	var records int
	for b.Loop() {
		file, err := pypirsf.Open(path)
		if err != nil {
			b.Fatalf("pypirsf.Open(%s): %v", path, err)
		}
		if _, err := index.NewRSFIndex(file, "production"); err != nil {
			b.Fatalf("NewRSFIndex: %v", err)
		}
		records = file.Len()
		if err := file.Close(); err != nil {
			b.Fatalf("Close: %v", err)
		}
	}
	b.ReportMetric(float64(records), "records")
}

// benchOptions is testOptions, with YankExemptTransitivePins on when
// BENCH_YANK_TRANSITIVE is set, so the option's cost can be measured.
func benchOptions(b testing.TB) resolver.Options {
	b.Helper()
	opts := testOptions(b)
	opts.YankExemptTransitivePins = os.Getenv("BENCH_YANK_TRANSITIVE") != ""
	return opts
}
