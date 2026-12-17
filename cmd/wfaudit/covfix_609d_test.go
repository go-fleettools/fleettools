package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Round 3 of the review of #609: a step that sets a name the shell or a tool
// reads (the command search path above all), alone or as the prefix of a
// command, can send a gate command to a wrapper of the repository; the rewrite
// drops the gate lines and would pass where the original stops the step.
func TestAssignmentNamesAreJudged609d(t *testing.T) {
	for name, s := range map[string]string{
		"path alone":      "PATH=./bin:$PATH\n",
		"path prefix":     "PATH=./bin:$PATH awk '{print}'\n",
		"path in group":   "{ PATH=./bin:$PATH; }\n",
		"goflags":         "GOFLAGS=-x go test ./...\n",
		"go toolchain":    "GOTOOLCHAIN=local go test ./...\n",
		"bash env":        "BASH_ENV=./x.sh\n",
		"env":             "ENV=./x.sh\n",
		"ifs":             "IFS=:\n",
		"cdpath":          "CDPATH=sub\n",
		"second prefix":   "t=1 PATH=./bin go test ./...\n",
		"read a name":     "read PATH\n",
		"printf -v":       "printf -v PATH %s ./bin\n",
		"mixed case name": "Path=./bin\n",
	} {
		if why := stepHazard(codeLines(s)); !strings.Contains(why, "the step sets ") {
			t.Errorf("%s: %q", name, why)
		}
	}
	// the names a coverage step uses stay accepted
	for _, s := range []string{
		"t=100.0%\n", "total=$(echo 1)\n", "TOTAL=1\n", "pct=1 go test ./...\n", "read line\n",
		"printf -v t %s 1\n", "cov_1=2\n",
	} {
		if why := stepHazard(codeLines(s)); why != "" {
			t.Errorf("%q refused: %q", s, why)
		}
	}
}

// Each clause of assignNameOK on its own: a leading digit or underscore, an
// upper-case or odd letter later in the name, and the empty name.
func TestAssignNameOK609d(t *testing.T) {
	for n, want := range map[string]bool{
		"t": true, "total": true, "a1_b": true, "TOTAL": true, "COV": true,
		"": false, "PATH": false, "Path": false, "_x": false, "1a": false,
		"aB": false, "a-b": false, "a.b": false, "a b": false, "GOFLAGS": false,
	} {
		if got := assignNameOK(n); got != want {
			t.Errorf("assignNameOK(%q) = %v, want %v", n, got, want)
		}
	}
}

// A quote or a backslash in a ${ } operand can end the form where the segment
// reader does not, and hide a command after it.
func TestBraceOperandQuotesRefused609d(t *testing.T) {
	for name, s := range map[string]string{
		"double quote": "echo ${X:-\"a\"}\n",
		"single quote": "echo ${X:-'a'}\n",
		"backslash":    "echo ${X:-a\\}b}\n",
	} {
		if why := stepHazard(codeLines(s)); !strings.Contains(why, "${ } form") {
			t.Errorf("%s: %q", name, why)
		}
	}
	if why := stepHazard(codeLines("echo ${X:-y} ${#X} ${X%%.*}\n")); why != "" {
		t.Errorf("plain forms refused: %q", why)
	}
}

// End to end: the original stops the step (exit 1), the rewrite would not, so
// the workflow is left alone and the reason names the assignment.
func TestSearchPathAssignmentRefused609d(t *testing.T) {
	d := rvStubs(t)
	os.MkdirAll(filepath.Join(d, "w", "bin"), 0o755)
	os.WriteFile(filepath.Join(d, "w", "bin", "awk"), []byte("#!/bin/sh\nexit 1\n"), 0o755)
	set := "t=$(go tool cover -func=cover.out | tail -1 | awk '{print $3}')\n"
	gate := "[ \"$t\" = \"100.0%\" ] || exit 1"
	for name, body := range map[string]string{
		"alone":  "PATH=./bin:$PATH\n" + set + gate,
		"prefix": "t=$(go tool cover -func=cover.out | tail -1 | PATH=./bin:$PATH awk '{print $3}')\n" + gate,
	} {
		t.Run(name, func(t *testing.T) {
			orig := "go test -coverprofile=cover.out ./...\n" + body
			if st := rvRun(t, d, orig, "100.0%", ""); st != 1 {
				t.Fatalf("the original exits %d, want 1", st)
			}
			wf := covWorkflow(covStep(indent593(body)))
			_, out, got := fixCov593(t, wf)
			if got != wf {
				t.Errorf("rewritten:\n%s", got)
			}
			if !strings.Contains(out, "the step sets PATH") {
				t.Errorf("refused for another reason: %s", out)
			}
		})
	}
}
