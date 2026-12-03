// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	cli "github.com/go-fleettools/fleettools/internal/hcli"
	"github.com/go-fleettools/fleettools/internal/raceon"
)

// ⛔ This hook starts once per tool call of every session on the machine, so
// the allocations of building its command tree and running one hook argument
// are part of the contract: cobra v1.10.2 measured 71 here, hamadryad
// v0.5.1 measures 52 (darwin/arm64, Go 1.27.4). The run is closed over
// the host: stdin is an empty reader and HOME, the XDG directories and the
// Windows profile variables point at an empty temp directory, so no file of
// the host's changes the count. CI runs "go test -race", and the race
// detector's instrumentation adds 0 to 7 allocations to the same run, so there
// are two ceilings. The plain one is the measurement plus 3. Under -race
// sync.Pool drops items at random (src/sync/pool.go), so the count moves from
// run to run: the race ceiling is the MAXIMUM of 30 runs ("gotest -race
// -count=30", darwin/arm64, hamadryad v0.5.1) plus 3. A return to the old
// figure fails both.
func TestHookStartAllocs(t *testing.T) {
	home := t.TempDir()
	for _, k := range []string{"HOME", "USERPROFILE", "APPDATA", "LOCALAPPDATA",
		"XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME"} {
		t.Setenv(k, home)
	}
	f, err := os.Create(filepath.Join(home, "stdin"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	old := os.Stdin
	os.Stdin = f
	defer func() { os.Stdin = old }()
	args := []string{"--memory", home, "--hook"}
	var code int
	n := testing.AllocsPerRun(50, func() {
		var out, errOut bytes.Buffer
		root := RootCmd()
		root.SetIn(strings.NewReader(""))

		code = cli.Drive(root, args, &out, &errOut)
	})
	t.Logf("allocations per hook start: %.0f (exit %d)", n, code)
	ceil := 55
	if raceon.Enabled {
		ceil = 57
	}
	if n > float64(ceil) {
		t.Errorf("a hook start made %.0f allocations, above the ceiling of %d", n, ceil)
	}
}
