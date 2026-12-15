// SPDX-License-Identifier: Apache-2.0 OR MIT

package resolver_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/posit-dev/go-pyresolver/index"
)

// corpusUVGenEnv turns the uv recorder on. It runs the uv binary on every
// set's requirements.in and writes uv.txt next to golden.txt. It needs uv on
// PATH and network access to PyPI. GPR_CORPUS_SETS limits it to some sets.
//
//	GPR_UV_GEN=1 go test ./resolver/ -run TestGenerateCorpusUVPins -v -timeout 60m
const corpusUVGenEnv = "GPR_UV_GEN"

// corpusUVTarget is the uv wheel target that matches corpusOptions: linux
// x86_64 with glibc 2.28 tags.
const corpusUVTarget = "x86_64-manylinux_2_28"

// corpusUVArgs is the command line, after "uv", for one requirements file.
// The cache directory is a fresh empty one so no stale cache is read.
func corpusUVArgs(in, cacheDir string) []string {
	return []string{
		"pip", "compile", in,
		"--exclude-newer", corpusExcludeNewer,
		"--python-version", corpusPython,
		"--python-platform", corpusUVTarget,
		"--cache-dir", cacheDir,
		"--no-annotate", "--no-header",
		"--color", "never",
	}
}

// parseUVPins turns `uv pip compile` output into name==version lines sorted
// by normalised name, the way golden.txt is.
func parseUVPins(out string) ([]string, error) {
	pinned := map[string]string{}
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		name, ver, ok := strings.Cut(l, "==")
		if !ok {
			return nil, fmt.Errorf("not a pin: %q", l)
		}
		pinned[index.NewPackageName(name).String()] = ver
	}
	names := make([]string, 0, len(pinned))
	for n := range pinned {
		names = append(names, n)
	}
	sort.Strings(names)
	lines := make([]string, 0, len(names))
	for _, n := range names {
		lines = append(lines, n+"=="+pinned[n])
	}
	return lines, nil
}

func TestGenerateCorpusUVPins(t *testing.T) {
	if os.Getenv(corpusUVGenEnv) == "" {
		t.Skipf("set %s=1 to record %s/*/uv.txt with uv (needs uv and network)", corpusUVGenEnv, corpusDir)
	}
	only := map[string]bool{}
	for _, s := range strings.Split(os.Getenv("GPR_CORPUS_SETS"), ",") {
		if s != "" {
			only[s] = true
		}
	}
	for _, set := range corpusSets {
		if len(only) > 0 && !only[set.name] {
			continue
		}
		dir := filepath.Join(corpusDir, set.name)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		cmd := exec.CommandContext(ctx, "uv", corpusUVArgs(filepath.Join(dir, "requirements.in"), t.TempDir())...)
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		runErr := cmd.Run()
		cancel()

		// Keep stderr for a set that fails; drop a stale file otherwise. The
		// one warning every run prints is in the README.
		stderrPath := filepath.Join(dir, "uv.stderr.txt")
		if runErr != nil {
			if err := os.WriteFile(stderrPath, stderr.Bytes(), 0o644); err != nil {
				t.Fatal(err)
			}
		} else {
			_ = os.Remove(stderrPath)
		}
		if runErr != nil {
			t.Errorf("%s: uv failed: %v (stderr kept in %s)", set.name, runErr, stderrPath)
			continue
		}
		lines, err := parseUVPins(stdout.String())
		if err != nil {
			t.Fatalf("%s: %v", set.name, err)
		}
		body := strings.Join(lines, "\n") + "\n"
		if err := os.WriteFile(filepath.Join(dir, "uv.txt"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("%s: %d pins", set.name, len(lines))
	}
}
