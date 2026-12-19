// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"bytes"
	"strings"
	"testing"

	cli "github.com/go-fleettools/fleettools/internal/hcli"
	"github.com/go-fleettools/fleettools/internal/raceon"
)

// ⛔ This hook starts once per Stop of every session on the machine, so the
// allocations of building its command tree and running one hook argument are
// part of the contract (hamadryad cobra; see replystamp and quotaclaim for the
// same test). The run is closed over the host: stdin is an empty reader and the
// state directories point at an empty temp directory. The ceiling is the
// measurement plus 3; under -race sync.Pool drops items at random, so the race
// ceiling is higher.
func TestHookStartAllocs(t *testing.T) {
	home := t.TempDir()
	for _, k := range []string{"HOME", "USERPROFILE", "APPDATA", "LOCALAPPDATA",
		"XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME"} {
		t.Setenv(k, home)
	}
	args := []string{"--hook"}
	var code int
	n := testing.AllocsPerRun(50, func() {
		var out, errOut bytes.Buffer
		root := RootCmd()
		root.SetIn(strings.NewReader(""))
		code = cli.Drive(root, args, &out, &errOut)
	})
	t.Logf("allocations per hook start: %.0f (exit %d)", n, code)
	ceil := allocCeil
	if raceon.Enabled {
		ceil = allocCeilRace
	}
	if n > float64(ceil) {
		t.Errorf("a hook start made %.0f allocations, above the ceiling of %d", n, ceil)
	}
}

// Measured 61 plain (replystamp and quotaclaim: see their tests; quotaclaim
// measures 78); the maximum of 30 runs of "gotest -race -count=30" is 68
// (darwin/arm64, hamadryad cobra). Each ceiling is the measurement plus 3.
const (
	allocCeil     = 64
	allocCeilRace = 71
)
