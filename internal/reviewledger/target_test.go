// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package reviewledger

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestMergeTarget(t *testing.T) {
	for _, c := range []struct {
		command string
		repo    string
		n       int
		err     string // "" = ok
	}{
		{"ghmerge o/r 7 --review u", "o/r", 7, ""},
		{"ghrelease o/r 7 v1.0.0 --review u", "o/r", 7, ""},
		{"/home/x/.local/bin/ghmerge o/r 7", "o/r", 7, ""},
		{"ghmerge --wait 5m o/r 9", "o/r", 9, ""},
		{"ghmerge --wait=5m o/r 9", "o/r", 9, ""},
		{"ghmerge --squash o/r 9", "o/r", 9, ""},
		{`ghmerge "o/r" '12'`, "o/r", 12, ""},
		{"ghmerge o/r 7 && echo 8", "o/r", 7, ""},
		{"ghmerge o/r 7 && ghmerge o/r 8", "", 0, "more than one"},
		{"ls", "", 0, "no ghmerge"},
		{"ghmerge 7 --review u", "", 0, "owner/repo"},
		{"ghmerge", "", 0, "owner/repo"},
		{"ghmerge o/r", "", 0, "pull request number"},
		{"ghmerge o/r x7", "", 0, "pull request number"},
		{"ghmerge o/r 0", "", 0, "number 0"},
		{"ghmerge o/r 1234567890", "", 0, "pull request number"},
		{"ghmerge --frobnicate o/r 7", "", 0, "frobnicate"},
		{"ghmerge $(echo x) 7", "", 0, "command substitution"},
		{"ghmerge a/b/c 7", "", 0, "owner/repo"},
		// A quoted value is ONE word, whatever it holds: it cannot supply the
		// positionals (#587).
		{`ghmerge --issues-waiver "see o/r 7" o/r 8`, "o/r", 8, ""},
		{`ghmerge --issues-waiver="see o/r 7" o/r 8`, "o/r", 8, ""},
		{`ghmerge --issues-waiver 'see o/r 7' o/r 8`, "o/r", 8, ""},
		{`ghmerge --issues-waiver x"y o/r 7 z" o/r 8`, "o/r", 8, ""},
		{`ghmerge "--issues-waiver=see o/r 7" o/r 8`, "o/r", 8, ""},
		{`ghmerge --issues-waiver 'see'" o/r 7" o/r 8`, "o/r", 8, ""},
		{`ghmerge --issues-waiver "a \" o/r 7 \" b" o/r 8`, "o/r", 8, ""},
		{`ghmerge --issues-waiver $'a o/r 7' o/r 8`, "", 0, "ANSI-C"},
		{`ghmerge --issues-waiver $"a" o/r 8`, "", 0, "locale"},
		{`ghmerge o\/r 7`, "o/r", 7, ""},
		{`gh''merge o/r 7`, "o/r", 7, ""},
		{`echo ghmerge o/r 7; ghmerge o/r 8`, "o/r", 8, ""},
		{`echo ghmerge o/r 7`, "", 0, "no ghmerge"},
		{`(ghmerge o/r 9)`, "o/r", 9, ""},
		{`{ ghmerge o/r 9; }`, "o/r", 9, ""},
		{`false || ghmerge o/r 9`, "o/r", 9, ""},
		{`x | ghmerge o/r 9`, "o/r", 9, ""},
		{`for i in 1; do ghmerge o/r 9; done`, "o/r", 9, ""},
		{`f() { ghmerge o/r 9; }`, "o/r", 9, ""},
		{`echo $(ghmerge o/r 9)`, "o/r", 9, ""},
		{`env X=1 ghmerge o/r 9`, "o/r", 9, ""},
		{`sudo -n ghmerge o/r 9`, "o/r", 9, ""},
		{`brief -n 5 -- ghmerge o/r 9`, "o/r", 9, ""},
		{`bash -c 'ghmerge o/r 9'`, "o/r", 9, ""},
		{`sh -c "echo; ghmerge o/r 9"`, "o/r", 9, ""},
		{`bash -lc 'ghmerge o/r 9'`, "o/r", 9, ""},
		{`eval "ghmerge o/r 9"`, "o/r", 9, ""},
		{`eval ghmerge o/r 9`, "o/r", 9, ""},
		{`sh -c 'sh -c "ghmerge o/r 9"'`, "o/r", 9, ""},
		{`sh -c 'ghmerge o/r 7' && ghmerge o/r 8`, "", 0, "more than one"},
		{`sh -c "$C --review u"`, "", 0, "parameter expansion"},
		{`ghmerge o/r "$N"`, "", 0, "parameter expansion"},
		{`ghmerge o/r ${N}`, "", 0, "parameter expansion"},
		{`ghmerge o/r $((3+4))`, "", 0, "arithmetic"},
		{"ghmerge o/r `echo 7`", "", 0, "command substitution"},
		{`ghmerge o/r <(echo 7)`, "", 0, "process substitution"},
		{`ghmerge o/* 7`, "", 0, "glob"},
		{`ghmerge o/r [0-9]`, "", 0, "glob"},
		{`ghmerge o/r {7,8}`, "", 0, "brace"},
		{`ghmerge --wait $W o/r 7`, "", 0, "parameter expansion"},
		{`$P o/r 7 --review u`, "", 0, "parameter expansion"},
		{`ghmerge o/r 7 ) (`, "", 0, "does not parse"},
		{`ghmerge o/r 7 && echo $HOME`, "o/r", 7, ""},
		{`ghmerge --issues-waiver "refs" o/r 8`, "o/r", 8, ""},
		{`ghmerge --issues-waiver="refs" o/r 8`, "o/r", 8, ""},
		{`eval eval eval eval eval eval ghmerge o/r 8`, "", 0, "deeper"},
		{`eval "$X" ghmerge o/r 8`, "", 0, "eval of a parameter expansion"},
		{`sh -c 'eval "$X" ghmerge o/r 8'`, "", 0, "eval of a parameter expansion"},
		{`ghmerge --issues-waiver "a*b" o/r 8`, "o/r", 8, ""},
		{`ghmerge --issues-waiver "a{1,2}" o/r 8`, "o/r", 8, ""},
	} {
		repo, n, err := MergeTarget(c.command)
		if c.err == "" {
			if err != nil || repo != c.repo || n != c.n {
				t.Errorf("%q: got %q %d %v, want %q %d", c.command, repo, n, err, c.repo, c.n)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), c.err) {
			t.Errorf("%q: got %q %d %v, want error %q", c.command, repo, n, err, c.err)
		}
	}
}

// A word with no backslash is returned as it is, without building a copy: the
// judge runs once per hook call on every Bash command.
func TestUnescapeCopiesNothingWithoutABackslash(t *testing.T) {
	if got := unescape("plain", false); got != "plain" {
		t.Fatal(got)
	}
	if n := testing.AllocsPerRun(100, func() { _ = unescape("plain", false) }); n != 0 {
		t.Fatalf("%v allocations for a word without a backslash", n)
	}
}

func TestEventHint(t *testing.T) {
	for in, want := range map[string]string{
		`{"hook_event_name":"PostToolUse"}`:                    "PostToolUse",
		`{"a":[1,{"b":2}],"hook_event_name":"PreToolUse","c":`: "PreToolUse",
		`{"hook_event_name":5}`:                                "",
		`{"hook_event_name":"x"`:                               "x",
		`[]`:                                                   "",
		`["hook_event_name","PostToolUse"]`:                    "",
		`{"a":1 "hook_event_name":"PostToolUse"}`:              "",
		``:            "",
		`not json`:    "",
		`{"other":1}`: "",
		`{5:1}`:       "",
	} {
		if got := EventHint([]byte(in)); got != want {
			t.Errorf("%q: got %q want %q", in, got, want)
		}
	}
}

func TestResolveBodyFile(t *testing.T) {
	abs := filepath.Join(t.TempDir(), "b.md")
	if got, err := ResolveBodyFile(abs, ""); err != nil || got != abs {
		t.Errorf("absolute: %q %v", got, err)
	}
	dir := t.TempDir()
	if got, err := ResolveBodyFile("sub/b.md", dir); err != nil || got != filepath.Join(dir, "sub", "b.md") {
		t.Errorf("relative with cwd: %q %v", got, err)
	}
	for _, cwd := range []string{"", "rel/dir"} {
		if got, err := ResolveBodyFile("b.md", cwd); err == nil || got != "" {
			t.Errorf("relative with cwd %q: %q %v", cwd, got, err)
		}
	}
}

func TestCheckOneRepoFoldsCaseNotName(t *testing.T) {
	for name, c := range map[string]struct {
		f    Facts
		want string
	}{
		"same":       {facts(nil), ""},
		"case":       {facts(func(f *Facts) { f.Repo = "O/R" }), ""},
		"other repo": {facts(func(f *Facts) { f.Repo = "o/q" }), "another pull request"},
		"other n":    {facts(func(f *Facts) { f.Number = 8 }), "another pull request"},
	} {
		err := CheckOne(key, rec(nil), url, c.f, Caller{AgentID: "impl"})
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
