// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"strings"
	"testing"
)

const denied = `"permissionDecision":"deny"`

// A composed command that runs ghmerge for another pull request than the one
// reviewed is refused, whatever wraps it.
func TestComposedCommandsAreDenied(t *testing.T) {
	recordReview(t, fakeFetch{author: "bot", head: head, body: []byte(reviewText)})
	for name, command := range map[string]string{
		"env sh -c":        "env sh -c 'ghmerge o/r 8 --review " + url + "'",
		"heredoc":          "sh <<'EOF'\nghmerge o/r 8 --review " + url + "\nEOF",
		"pipe into sh":     "echo 'ghmerge o/r 8 --review " + url + "' | sh",
		"find -exec":       "find . -maxdepth 0 -exec ghmerge o/r 8 --review " + url + " {} +",
		"trap":             "trap 'ghmerge o/r 8 --review " + url + "' EXIT",
		"zsh =cmd":         "=ghmerge o/r 8 --review " + url,
		"noglob":           "noglob ghmerge o/r 8 --review " + url,
		"upper case":       "GhMerge o/r 8 --review " + url,
		"spliced":          "gh''merge o/r 8 --rev''iew " + url,
		"control ;":        "true; ghmerge o/r 8 --review " + url,
		"control &&":       "true && ghmerge o/r 8 --review " + url,
		"control ||":       "false || ghmerge o/r 8 --review " + url,
		"control pipe":     "echo x | ghmerge o/r 8 --review " + url,
		"control subshell": "(ghmerge o/r 8 --review " + url + ")",
		"control group":    "{ ghmerge o/r 8 --review " + url + "; }",
		"control if":       "if true; then ghmerge o/r 8 --review " + url + "; fi",
		"control while":    "while true; do ghmerge o/r 8 --review " + url + "; done",
		"control env":      "env X=1 ghmerge o/r 8 --review " + url,
		"control time":     "time ghmerge o/r 8 --review " + url,
		"control eval":     "eval 'ghmerge o/r 8 --review " + url + "'",
		"control sh -c":    "sh -c 'ghmerge o/r 8 --review " + url + "'",
		"control func":     "f() { ghmerge o/r 8 --review " + url + "; }; f",
		"control bang":     "! ghmerge o/r 8 --review " + url,
		"control bg":       "ghmerge o/r 8 --review " + url + " &",
		"control prefix":   "X=1 ghmerge o/r 8 --review " + url,
	} {
		if out := gate(t, command); !strings.Contains(out, denied) {
			t.Errorf("%s: not denied: %q", name, out)
		}
	}
	if out := gate(t, "ghmerge o/r 7 --review "+url); strings.Contains(out, denied) {
		t.Errorf("the reviewed pull request was denied: %q", out)
	}
}

// Item B: a hook input whose event and fields were all renamed is not a
// lifecycle event, so it is refused, not ignored; a real lifecycle event with
// no tool and no command stays silent.
func TestRenamedHookInputFailsClosed(t *testing.T) {
	setup(t, fakeFetch{author: "bot", head: head, body: []byte(reviewText)})
	for name, in := range map[string]string{
		"renamed event and fields": `{"hook_event_name":"BeforeToolUse","tool":"Bash","input":{"command":"ghmerge o/r 8 --review ` + url + `"}}`,
		"unknown event":            `{"hook_event_name":"Frobnicate"}`,
		"no event":                 `{}`,
	} {
		out, _ := run(t, in, "--hook")
		if !strings.Contains(out, denied) {
			t.Errorf("%s: not denied: %q", name, out)
		}
	}
	for _, ev := range []string{"Stop", "SubagentStop", "SessionStart", "UserPromptSubmit"} {
		out, e := run(t, `{"hook_event_name":"`+ev+`"}`, "--hook")
		if strings.Contains(out, denied) || strings.Contains(e, "refus") {
			t.Errorf("%s: lifecycle event refused: out=%q err=%q", ev, out, e)
		}
	}
}
