// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package reviewledger

import (
	"runtime"
	"runtime/debug"
	"strings"
	"testing"
)

const composedURL = "https://github.com/o/r/pull/7#issuecomment-99"

// The 18 spellings of review #574 at 2fc14fb: each runs ghmerge with --review
// in a real shell, and each returned no URL and no error. A gated call must be
// SEEN (urls) or REFUSED (err), never silent.
var composedBypass = map[string]string{
	"wrapper env + sh -c":     `env sh -c 'ghmerge o/r 7 --review ` + composedURL + `'`,
	"wrapper timeout + bash":  `timeout 900 bash -c 'ghmerge o/r 7 --review ` + composedURL + `'`,
	"wrapper nohup + sh -c":   `nohup sh -c 'ghmerge o/r 7 --review ` + composedURL + `'`,
	"wrapper command + eval":  `command eval 'ghmerge o/r 7 --review ` + composedURL + `'`,
	"builtin eval":            `builtin eval 'ghmerge o/r 7 --review ` + composedURL + `'`,
	"env -S split string":     `env -S 'ghmerge o/r 7 --review ` + composedURL + `'`,
	"xargs value from stdin":  `echo ` + composedURL + ` | xargs ghmerge o/r 7 --review`,
	"xargs all args stdin":    `echo o/r 7 --review ` + composedURL + ` | xargs ghmerge`,
	"find -exec":              `find . -maxdepth 0 -exec ghmerge o/r 7 --review ` + composedURL + ` {} +`,
	"trap string":             `trap 'ghmerge o/r 7 --review ` + composedURL + `' EXIT`,
	"heredoc into sh":         "sh <<'EOF'\nghmerge o/r 7 --review " + composedURL + "\nEOF",
	"herestring into bash":    `bash <<< 'ghmerge o/r 7 --review ` + composedURL + `'`,
	"pipe into sh":            `echo 'ghmerge o/r 7 --review ` + composedURL + `' | sh`,
	"zsh =cmd expansion":      `=ghmerge o/r 7 --review ` + composedURL,
	"zsh noglob modifier":     `noglob ghmerge o/r 7 --review ` + composedURL,
	"alias on a later line":   "alias m=ghmerge\nm o/r 7 --review " + composedURL,
	"spliced names, dyn prog": `P=gh''merge; $P o/r 7 --rev''iew ` + composedURL,
	"zsh-only syntax, splice": `() { gh''merge o/r 7 --rev''iew ` + composedURL + ` }`,
}

// More shapes the fail-closed walk must hold (review of the security pass).
var composedMore = map[string]string{
	"env + nice + sh -c --": `nice env sh -c -- 'ghmerge o/r 7 --review ` + composedURL + `'`,
	"exec bash -c":          `exec bash -c 'ghmerge o/r 7 --review ` + composedURL + `'`,
	"sh -s with stdin":      `echo 'ghmerge o/r 7 --review ` + composedURL + `' | sh -s`,
	"source /dev/stdin":     `echo 'ghmerge o/r 7 --review ` + composedURL + `' | source /dev/stdin`,
	"function wrapper":      `f() { command "$@"; }; f ghmerge o/r 7 --review ` + composedURL,
	"upper case name":       `GhMerge o/r 7 --review ` + composedURL,
	"spliced flag, static":  `gh''merge o/r 7 --rev''iew ` + composedURL,
	"unparsable, names it":  `ghmerge o/r 7 --review ` + composedURL + ` )(`,
	"assignment holds it":   `X='ghmerge o/r 7' ; sh -c "$X --review ` + composedURL + `"`,
	"redirect target":       `ghmerge o/r 7 --review ` + composedURL + ` > /dev/null; true; cat <<E` + "\nghmerge\nE",
}

func TestComposedGatedCallIsSeen(t *testing.T) {
	for _, set := range []map[string]string{composedBypass, composedMore} {
		for name, cmd := range set {
			urls, _, err := ReviewURLs(cmd)
			if err == nil && len(urls) == 0 {
				t.Errorf("%s: silent pass (no url, no refusal)", name)
			}
		}
	}
}

// Plain direct invocations are still read, and words that only NAME a file
// are not refused.
func TestComposedPlainStaysUnderstood(t *testing.T) {
	for _, c := range []string{
		`ghmerge o/r 7 --review ` + composedURL,
		`env X=1 ghmerge o/r 7 --review ` + composedURL,
		`sh -c 'ghmerge o/r 7 --review ` + composedURL + `'`,
		`eval 'ghmerge o/r 7 --review ` + composedURL + `'`,
		`true && ghmerge o/r 7 --review ` + composedURL,
	} {
		urls, _, err := ReviewURLs(c)
		if err != nil || len(urls) != 1 {
			t.Errorf("%q: urls=%v err=%v, want one url", c, urls, err)
		}
	}
	for _, c := range []string{
		`ls cmd/ghmerge`,
		`cat internal/ghissue/x.go`,
		`git status`,
		`echo hello`,
	} {
		urls, gate, err := ReviewURLs(c)
		if err != nil || len(urls) != 0 || gate {
			t.Errorf("%q: urls=%v gate=%v err=%v, want untouched", c, urls, gate, err)
		}
	}
}

// Item 2: splicing quotes must not defeat the mention test.
func TestMentionsGateSeesThroughSplicing(t *testing.T) {
	for _, c := range []string{`gh''merge`, `--rev''iew`, `GH"M"ERGE`, `ghm\erge`, `--BODY-fi''le`} {
		if !mentionsGate(c) {
			t.Errorf("mentionsGate(%q) = false", c)
		}
	}
	if mentionsGate(`echo hello`) {
		t.Error("mentionsGate(echo hello) = true")
	}
}

// Item 3: depth alone must not refuse a command that names nothing gated.
func TestDepthRefusesOnlyWhatMentionsTheGate(t *testing.T) {
	if _, gate, err := ReviewURLs(`eval eval eval eval eval true`); err != nil || gate {
		t.Errorf("harmless deep eval: gate=%v err=%v", gate, err)
	}
	if _, _, err := ReviewURLs(`eval eval eval eval eval 'ghmerge o/r 7 --review ` + composedURL + `'`); err == nil {
		t.Error("deep eval naming ghmerge: no refusal")
	}
}

// Item 4: the removed metacharacter check of MergeTarget is held by the tree:
// an operator ends the call, and a substitution is dynamic.
func TestMergeTargetOperatorsEndTheCall(t *testing.T) {
	if repo, num, _ := MergeTarget(`ghmerge && echo o/r 7`); repo != "" || num != 0 {
		t.Errorf("took %q %d from after &&", repo, num)
	}
	if repo, num, _ := MergeTarget(`ghmerge; echo o/r 7`); repo != "" || num != 0 {
		t.Errorf("took %q %d from after ;", repo, num)
	}
	if _, _, err := MergeTarget("ghmerge $(echo o/r) 7"); err == nil {
		t.Error("a substitution target was accepted")
	}
}

// A command only zsh parses is read through the zsh grammar, not refused.
func TestZshOnlySyntaxIsRead(t *testing.T) {
	urls, _, err := ReviewURLs(`() { ghmerge o/r 7 --review ` + composedURL + ` }`)
	if err != nil || len(urls) != 1 {
		t.Errorf("urls=%v err=%v, want one url", urls, err)
	}
}

// The budget of parsed bytes is shared by nested texts: over it, a command that
// names a gate is refused and one that does not is left alone.
func TestParseBudget(t *testing.T) {
	if _, err := calls(`sh -c 'true'; ghmerge o/r 7`, 0, &budget{10}); err == nil {
		t.Error("over budget, naming a gate: no refusal")
	}
	if cs, err := calls(`echo hello, hello`, 0, &budget{10}); err != nil || cs != nil {
		t.Errorf("over budget, naming nothing: calls=%v err=%v", cs, err)
	}
	if _, err := calls(`ghmerge o/r 7`, 0, &budget{len(`ghmerge o/r 7`)}); err != nil {
		t.Errorf("exactly the budget: %v", err)
	}
}

// A command over the per-command size is refused before it is parsed, even
// when the shared budget would take it.
func TestOversizeCommandIsRefusedUpFront(t *testing.T) {
	filler := strings.Repeat("a;", (maxJudgedBytes+1)/2+1)
	if _, _, err := ReviewURLs(filler + `ghmerge o/r 7 --review ` + composedURL); err == nil {
		t.Error("oversize command naming a gate: no refusal")
	}
	if _, gate, err := ReviewURLs(filler); err != nil || gate {
		t.Errorf("oversize command naming nothing: gate=%v err=%v", gate, err)
	}
}

// A word that only CONTAINS a gated name is a file, not the tool.
func TestWordContainingAGatedNameIsNotTheTool(t *testing.T) {
	for _, c := range []string{`git add ghissue-body.md`, `git add cmd/ghmerge/main.go`, `go install example.com/x/ghmerge@latest`} {
		if _, gate, err := ReviewURLs(c); err != nil || gate {
			t.Errorf("%q: gate=%v err=%v, want untouched", c, gate, err)
		}
	}
	if _, _, err := ReviewURLs(`git ghmerge o/r 7 --review ` + composedURL); err == nil {
		t.Error("git ghmerge: a bare gated name as the argument of git is not a file")
	}
}

func TestClip(t *testing.T) {
	if got := clip(strings.Repeat("a", 60)); len(got) != 60 {
		t.Errorf("60 bytes clipped to %d", len(got))
	}
	if got := clip(strings.Repeat("a", 61)); !strings.HasSuffix(got, "…") || len(got) >= 61+len("…") {
		t.Errorf("61 bytes: %q", got)
	}
}

// Item D: a flood is refused up front and costs a bounded allocation.
func TestFloodIsBoundedInAllocation(t *testing.T) {
	old := debug.SetMemoryLimit(512 << 20)
	defer debug.SetMemoryLimit(old)
	for name, flood := range map[string]string{
		"nested sh -c":  strings.Repeat("sh -c 'eval true'; ", 4<<20/19),
		"statements":    strings.Repeat("a;", 1<<20),
		"one big paren": strings.Repeat("(", 1<<20),
	} {
		cmd := flood + " ghmerge o/r 7 --review " + composedURL
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		_, _, err := ReviewURLs(cmd)
		runtime.ReadMemStats(&after)
		if err == nil {
			t.Errorf("%s: no refusal", name)
		}
		if got := after.TotalAlloc - before.TotalAlloc; got > 96<<20 {
			t.Errorf("%s: %d MiB allocated, want under 96", name, got>>20)
		}
	}
	// the same flood naming nothing gated is not judged and is not refused
	if _, gate, err := ReviewURLs(strings.Repeat("a;", 1<<20)); err != nil || gate {
		t.Errorf("harmless flood: gate=%v err=%v", gate, err)
	}
}
