// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"bytes"
	"testing"

	cli "github.com/go-fleettools/fleettools/internal/hcli"
)

// ⛔ This hook starts once per tool call of every session on the machine, so
// the allocations of building its command tree and running one hook argument
// are part of the contract: cobra v1.10.2 measured 70 here, hamadryad
// v0.4.3 measures 59. The ceiling is the measured value plus a little
// slack; a regression to the old figure fails it.
func TestHookStartAllocs(t *testing.T) {
	args := []string{"--memory", t.TempDir(), "--hook"}
	var code int
	n := testing.AllocsPerRun(50, func() {
		var out, errOut bytes.Buffer
		code = cli.Drive(RootCmd(), args, &out, &errOut)
	})
	t.Logf("allocations per hook start: %.0f (exit %d)", n, code)
	if n > 64 {
		t.Errorf("a hook start made %.0f allocations, above the ceiling of 64", n)
	}
}
