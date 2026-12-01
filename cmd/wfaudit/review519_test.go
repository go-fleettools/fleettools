package main

// Adversarial review of #519 (v0.206.0): each case is a step that --fix
// rewrites although the rewritten step cannot work. A failing subtest is a
// defect.

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

const runPin = "      - run: go run example.com/m/cmd/t@v1.0.0 ./...\n"

func TestReview519RewritesThatBreak(t *testing.T) {
	co := "      - uses: actions/checkout@v7\n"
	for _, c := range []struct{ name, wf string }{
		// github.* in a called workflow is the CALLER's: the checkout gets the
		// caller's repository, which has no tools/<name>.
		{"reusable workflow_call", "on: workflow_call\njobs:\n  j:\n    runs-on: x\n    steps:\n" + co + runPin},
		// ${{ github.workspace }} is the HOST path in a container job
		// (/home/runner/work/r/r), the container sees /__w/r/r.
		{"container job", "on: push\njobs:\n  j:\n    runs-on: ubuntu-latest\n    container: golang:1.25\n    steps:\n" + co + runPin},
		// sparse-checkout leaves tools/ out of the tree.
		{"sparse-checkout", jobWith("      - uses: actions/checkout@v7\n        with:\n          sparse-checkout: docs\n" + runPin)},
		// the only checkout may be skipped.
		{"checkout with if", jobWith("      - uses: actions/checkout@v7\n        if: github.event_name == 'push'\n" + runPin)},
		// pwsh: "$(...)" a b is a string expression followed by tokens: parse error.
		{"windows default shell pwsh", "on: push\njobs:\n  j:\n    runs-on: windows-latest\n    steps:\n" + co + runPin},
		{"defaults shell pwsh", "on: push\ndefaults:\n  run:\n    shell: pwsh\njobs:\n  j:\n    runs-on: ubuntu-latest\n    steps:\n" + co + runPin},
		// moves the regexp does not see.
		{"git -c checkout", jobWith(co + "      - run: git -c advice.detachedHead=false checkout gh-pages\n" + runPin)},
		{"git reset --hard", jobWith(co + "      - run: git fetch origin gh-pages && git reset --hard origin/gh-pages\n" + runPin)},
		// a merge key hides path: from get().
		{"merge key hides path", "x-w: &w\n  path: src\non: push\njobs:\n  j:\n    runs-on: x\n    steps:\n      - uses: actions/checkout@v7\n        with:\n          <<: *w\n" + runPin},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := fixtureRepo(t, c.wf)
			var out bytes.Buffer
			if _, _, err := fixRepo(&out, dir, "github.com/o/r", fakeGo(new([]call))); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out.String(), "left alone") {
				b, _ := os.ReadFile(filepath.Join(dir, ".github", "workflows", "ci.yml"))
				t.Errorf("rewritten, not refused:\n%s", b)
			}
		})
	}
}

// A double-quoted run: scalar is rewritten into YAML that no longer parses.
func TestReview519DoubleQuotedRun(t *testing.T) {
	wf := jobWith("      - uses: actions/checkout@v7\n      - run: \"go run example.com/m/cmd/t@v1.0.0 ./...\"\n")
	dir := fixtureRepo(t, wf)
	var out bytes.Buffer
	if _, _, err := fixRepo(&out, dir, "github.com/o/r", fakeGo(new([]call))); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, ".github", "workflows", "ci.yml"))
	var n yaml.Node
	if err := yaml.Unmarshal(b, &n); err != nil {
		t.Errorf("rewritten workflow no longer parses: %v\n%s", err, b)
	}
}

// --trailer is checked at its start only: a newline smuggles more lines in.
func TestReview519TrailerNewline(t *testing.T) {
	for _, s := range []string{"A: b\nSigned-off-by: Mallory <m@x>", "A: b\n\nnew paragraph"} {
		if trailerRE.MatchString(s) {
			t.Errorf("accepted %q", s)
		}
	}
}
