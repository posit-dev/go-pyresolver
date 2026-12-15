// SPDX-License-Identifier: Apache-2.0 OR MIT

package resolver_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/posit-dev/go-pyresolver/resolver"
)

// corpusGenEnv turns the corpus recorder on. It needs network access to PyPI.
// GPR_CORPUS_SETS limits it to a comma-separated list of sets.
//
//	GPR_CORPUS_GEN=1 go test ./resolver/ -run TestGenerateCorpusFixtures -v -timeout 60m
const corpusGenEnv = "GPR_CORPUS_GEN"

func TestGenerateCorpusFixtures(t *testing.T) {
	if os.Getenv(corpusGenEnv) == "" {
		t.Skipf("set %s=1 to record %s/*/fixture.json.gz from PyPI (needs network)", corpusGenEnv, corpusDir)
	}
	cutoff, err := time.Parse(time.RFC3339, corpusExcludeNewer)
	if err != nil {
		t.Fatal(err)
	}
	only := map[string]bool{}
	for _, s := range strings.Split(os.Getenv("GPR_CORPUS_SETS"), ",") {
		if s != "" {
			only[s] = true
		}
	}

	projects := map[string]*pypiProject{}
	for _, set := range corpusSets {
		if len(only) > 0 && !only[set.name] {
			continue
		}
		rec := &ecosystemRecorder{
			cutoff: cutoff, client: &http.Client{Timeout: 2 * time.Minute},
			projects: projects, fx: ecosystemFixture{Packages: map[string]*ecosystemPackage{}},
		}
		dir := filepath.Join(corpusDir, set.name)
		roots := mustRequirements(t, readLines(t, filepath.Join(dir, "requirements.in"))...)
		opts, err := corpusOptions()
		if err != nil {
			t.Fatal(err)
		}
		res, err := resolver.Resolve(context.Background(), roots, rec, opts)
		if err != nil {
			t.Fatalf("%s: Resolve: %v", set.name, err)
		}

		var buf bytes.Buffer
		zw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.NewEncoder(zw).Encode(corpusFixture{ExcludeNewer: corpusExcludeNewer, ecosystemFixture: rec.fx}); err != nil {
			t.Fatal(err)
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "fixture.json.gz"), buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}

		pinned := pins(t, res)
		names := make([]string, 0, len(pinned))
		for n := range pinned {
			names = append(names, n)
		}
		sort.Strings(names)
		var golden strings.Builder
		for _, n := range names {
			fmt.Fprintf(&golden, "%s==%s\n", n, pinned[n])
		}
		if err := os.WriteFile(filepath.Join(dir, "golden.txt"), []byte(golden.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("%s: %d packages recorded, %d bytes gz, %d pins", set.name, len(rec.fx.Packages), buf.Len(), len(pinned))
	}
}
