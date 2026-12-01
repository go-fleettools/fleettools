package main

import (
	"bytes"
	"strings"
	"testing"
)

// A usage error under --hook is exit 1: never 0 (a typo in the settings file
// would be swallowed), never 2 (a PreToolUse exit 2 blocks every tool call).
func TestR19HookUsageErrorsExitOne(t *testing.T) {
	for _, args := range [][]string{
		{"--hook", "./..."},
		{"--hook", "somedir"},
		{"--hook", "--rules", "per-item"},
		{"--hook", "--rules", "bogus"},
		{"--hook", "--no-such-flag"},
		{"--rules", "bogus", "--hook"},
	} {
		var o, e bytes.Buffer
		if code := run(args, &o, &e); code != 1 {
			t.Errorf("%v: exit %d, want 1 (stdout %q stderr %q)", args, code, o.String(), e.String())
		}
		if o.Len() != 0 {
			t.Errorf("%v: a usage error wrote a hook answer on stdout: %q", args, o.String())
		}
		if !strings.Contains(e.String(), "budgetgate") && !strings.Contains(e.String(), "flag") {
			t.Errorf("%v: no reason on stderr: %q", args, e.String())
		}
	}
}
