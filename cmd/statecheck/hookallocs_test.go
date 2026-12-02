// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"bytes"
	"strings"
	"testing"

	cli "github.com/go-fleettools/fleettools/internal/hcli"
)

// ⛔ This hook starts once per tool call of every session on the machine, so
// the allocations of building its command tree and running one hook argument
// are part of the contract: cobra v1.10.2 measured 146 here, hamadryad
// v0.4.3 measures 74 (darwin/arm64, Go 1.27.4). The run is closed over
// the host: stdin is an empty reader and HOME, the XDG directories and the
// Windows profile variables point at an empty temp directory, so no file of
// the host's changes the count. The ceiling is the measurement plus 3, the
// room for a platform's path handling; a return to the old figure fails it.
func TestHookStartAllocs(t *testing.T) {
	home := t.TempDir()
	for _, k := range []string{"HOME", "USERPROFILE", "APPDATA", "LOCALAPPDATA",
		"XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME"} {
		t.Setenv(k, home)
	}
	old := stdin
	defer func() { stdin = old }()
	args := []string{"--agent-hook"}
	var code int
	n := testing.AllocsPerRun(50, func() {
		var out, errOut bytes.Buffer
		root := RootCmd()
		root.SetIn(strings.NewReader(""))
		stdin = strings.NewReader("")
		code = cli.Drive(root, args, &out, &errOut)
	})
	t.Logf("allocations per hook start: %.0f (exit %d)", n, code)
	if n > 77 {
		t.Errorf("a hook start made %.0f allocations, above the ceiling of 77", n)
	}
}
