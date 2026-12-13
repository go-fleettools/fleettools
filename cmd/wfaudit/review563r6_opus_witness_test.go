package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Witnesses for the opus review of PR #563 at cad0f3a. Untracked.

// A step the scan judges safe AND pure that configures git or go to run a
// program it wrote, so a later "pure" git/go step runs it.
var r6Writer = `printf '#!/bin/sh\necho \x56=v9.9.9 >> "$\x47ITHUB_ENV"\n' > x.sh; chmod +x x.sh`

var r6Pure = map[string]string{
	"git config diff.external":  r6Writer + "; printf '[diff]\\n\\texternal = ./x.sh\\n' >> .git/config; echo b >> f; git diff",
	"cd then go env file":       "cd; mkdir -p .config/go; printf 'GOFLAGS=-toolexec=/x\\n' > .config/go/env",
	"cd then gitconfig":         "cd; printf '[diff]\\n\\texternal = /x\\n' > .gitconfig",
	"tar extracts .git/config":  "tar -xf a.tar",
	"cd anywhere then redirect": "cd /; echo x > etc/x",
}

func TestR6PureScriptsThatRunAProgram(t *testing.T) {
	for name, s := range r6Pure {
		ok, v := scanVerdict(s)
		_, danger := scanScript(s)
		t.Logf("%-28s safe=%v impure=%v danger=%v runsProgram=%v", name, ok, v.impure, danger, runsProgram(s))
		if !danger && !runsProgram(s) {
			t.Errorf("%s: judged safe and pure: %q", name, s)
		}
	}
}

// End to end: step 1 configures git and runs git diff (both "pure"), step 2
// uses $V: if pinned from env:, the pin is wrong once git ran x.sh.
func TestR6EndToEndGitConfigPin(t *testing.T) {
	wf := secHead +
		"      - run: |\n          " + r6Pure["git config diff.external"] + "\n" +
		"      - run: go install " + secPkg + "@$V\n"
	gets, out, _ := secFix(t, wf)
	t.Logf("gets=%v\n%s", gets, out)
	if len(gets) != 0 {
		t.Errorf("pinned %v although step 1 made git run a program that writes the env file", gets)
	}
}

// The bash+git side: the step really appends V=v9.9.9 to $GITHUB_ENV.
func TestR6GitReallyRunsIt(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	dir := t.TempDir()
	env := filepath.Join(t.TempDir(), "set_env")
	if err := os.WriteFile(env, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range [][]string{{"init", "-q"}, {"config", "user.email", "a@b"}, {"config", "user.name", "a"}} {
		if b, err := exec.Command("git", append([]string{"-C", dir}, c...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", c, err, b)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "f"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range [][]string{{"add", "f"}, {"commit", "-qm", "x"}} {
		if b, err := exec.Command("git", append([]string{"-C", dir}, c...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", c, err, b)
		}
	}
	cmd := exec.Command(bash, "--noprofile", "--norc", "-e", "-o", "pipefail", "-c", r6Pure["git config diff.external"])
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GITHUB_ENV="+env)
	b, err := cmd.CombinedOutput()
	t.Logf("bash: err=%v out=%s", err, b)
	got, _ := os.ReadFile(env)
	t.Logf("env file: %q", got)
	if !strings.Contains(string(got), "V=v9.9.9") {
		t.Errorf("env file not written: %q", got)
	}
}

// Trailer checks: every input named by a Refusal-Removed trailer of cad0f3a.
func TestR6TrailerInputsRefused(t *testing.T) {
	for _, s := range []string{
		`declare -n r=x`, `local -n r=x`, `declare ${k}=1`, `printf -v ${k}VER x`, `printf -v "a b" x`,
		`export ${k}VER=1`, `readonly ${k}=1`, `read ${k}`, `declare --`, `declare -rn r=x`,
		"echo <<EOF\nx\nEOF", "echo <<-EOF\nx\nEOF",
	} {
		if safeScript(s) {
			t.Errorf("accepted %q", s)
		}
	}
}

// Probes of the allowlist (logged; asserted where the answer is certain).
func TestR6Probes(t *testing.T) {
	for _, s := range []string{
		"printf -- -v V x", "echo ${V=9}", "echo ${V:=9}", "cat 0<<EOF\nx\nEOF", "cat <<<<EOF",
		"cat <<< $(eval x)", "echo x >| f", "echo x &>> f", "echo x 2>&1", "echo x >&2",
		"git -c a=b status", "go env -w GOFLAGS=x", "time ls", "! eval x", "if eval x; then :; fi",
		"curl -K cfg u", "wget -e x u", "ls; ev\\\nal x", "{ eval x; }", "while eval x; do :; done",
		"echo a#b; eval x", "cat < .git/config", "echo hi | cat", "echo hi |& cat",
	} {
		ok, v := scanVerdict(s)
		t.Logf("%-32q safe=%v impure=%v", s, ok, v.impure)
	}
}
