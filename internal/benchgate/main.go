// SPDX-License-Identifier: Apache-2.0 OR MIT

package main

import (
	"flag"
	"fmt"
	"os"
)

// Usage: go run ./internal/benchgate [-allocs-pct 2] [-bytes-pct 3] main.txt pr.txt
// Exit 0 pass, 1 regression, 2 bad input.
func main() {
	tol := DefaultTolerances
	flag.Float64Var(&tol.AllocsPct, "allocs-pct", tol.AllocsPct, "allowed allocs/op growth, percent")
	flag.Float64Var(&tol.BytesPct, "bytes-pct", tol.BytesPct, "allowed B/op growth, percent")
	flag.Parse()
	if flag.NArg() != 2 {
		fmt.Fprintln(os.Stderr, "usage: benchgate [flags] main.txt pr.txt")
		os.Exit(2)
	}
	base, err := load(flag.Arg(0))
	if err != nil {
		fmt.Fprintln(os.Stderr, "benchgate:", err)
		os.Exit(2)
	}
	pr, err := load(flag.Arg(1))
	if err != nil {
		fmt.Fprintln(os.Stderr, "benchgate:", err)
		os.Exit(2)
	}
	fails, err := Compare(base, pr, tol)
	if err != nil {
		fmt.Fprintln(os.Stderr, "benchgate:", err)
		os.Exit(2)
	}
	if len(fails) > 0 {
		fmt.Printf("FAIL: %d regression(s) over main\n", len(fails))
		for _, f := range fails {
			fmt.Println("  " + f)
		}
		os.Exit(1)
	}
	fmt.Printf("PASS: %d benchmarks, no gated metric rose over main\n", len(base))
}

func load(path string) (Results, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return Parse(f)
}
