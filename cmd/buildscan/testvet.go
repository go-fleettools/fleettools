// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"os/exec"
	"regexp"
	"strings"
	"sync"
)

// ⛔ `go test` runs `go vet` with a HIGH-CONFIDENCE SUBSET of the analyzers, and
// a lane the CI runs only as `go test` is judged by that subset, not by the full
// `go vet` (go-simd/highway's goat lane: asmdecl flagged an assembly file no CI
// step ever vetted). The list is read from `go help test` of the toolchain in
// use; fallbackTestVet is the list that text gave on go1.27 and is used only
// when the text cannot be read.
var fallbackTestVet = []string{"atomic", "bools", "buildtag", "directive", "errorsas",
	"ifaceassert", "nilfunc", "printf", "stdversion", "stringintconv", "tests"}

var testVetRE = regexp.MustCompile(`(?s)That subset is:\s*(.+?)\.\s`)

// parseTestVet reads the analyzer names out of `go help test` text.
func parseTestVet(help string) []string {
	m := testVetRE.FindStringSubmatch(help)
	if m == nil {
		return nil
	}
	var out []string
	for _, w := range strings.FieldsFunc(m[1], func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == '\t' }) {
		if w != "and" && w != "" {
			out = append(out, w)
		}
	}
	return out
}

var (
	testVetOnce sync.Once
	testVetList []string
)

// testVetFlags are the `go vet` flags that select go test's own subset.
func testVetFlags() []string {
	testVetOnce.Do(func() {
		if b, err := exec.Command("go", "help", "test").Output(); err == nil {
			testVetList = parseTestVet(string(b))
		}
		if len(testVetList) == 0 {
			testVetList = fallbackTestVet
		}
	})
	flags := make([]string, 0, len(testVetList))
	for _, a := range testVetList {
		flags = append(flags, "-"+a)
	}
	return flags
}
