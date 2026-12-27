package main

import (
	"bytes"
	"strings"
	"testing"
)

// Both sides of each new refusal: the variant that must be left alone and the
// near-identical one that must still be rewritten.
func TestFixRefusalBothSides(t *testing.T) {
	co := "      - uses: actions/checkout@v7\n"
	win := "on: push\njobs:\n  j:\n    runs-on: ubuntu-latest\n    strategy:\n      matrix:\n        os: [windows-latest]\n    steps:\n"
	for _, c := range []struct {
		name, wf string
		refused  bool
	}{
		{"on list with workflow_call", "on: [push, workflow_call]\njobs:\n  j:\n    runs-on: x\n    steps:\n" + co + runPin, true},
		{"on list without workflow_call", "on: [push, pull_request]\njobs:\n  j:\n    runs-on: x\n    steps:\n" + co + runPin, false},
		{"on map with workflow_call", "on:\n  workflow_call:\njobs:\n  j:\n    runs-on: x\n    steps:\n" + co + runPin, true},
		{"on map without workflow_call", "on:\n  push:\njobs:\n  j:\n    runs-on: x\n    steps:\n" + co + runPin, false},
		{"matrix with windows", win + co + runPin, true},
		{"matrix with windows and bash default", "defaults:\n  run:\n    shell: bash\n" + win + co + runPin, false},
		{"matrix with windows and step shell bash", win + co + "      - shell: bash\n        run: go run example.com/m/cmd/t@v1.0.0 ./...\n", false},
		{"matrix with windows and step shell bash -e", win + co + "      - shell: bash -e {0}\n        run: go run example.com/m/cmd/t@v1.0.0 ./...\n", false},
		{"matrix with windows and step shell sh", win + co + "      - shell: sh\n        run: go run example.com/m/cmd/t@v1.0.0 ./...\n", true},
		{"matrix with windows, bash on another step only", win + co + "      - shell: bash\n        run: echo hi\n" + runPin, true},
		{"windows runner and step shell bash", "on: push\njobs:\n  j:\n    runs-on: windows-latest\n    steps:\n" + co + "      - shell: bash\n        run: go run example.com/m/cmd/t@v1.0.0 ./...\n", false},
		{"windows runner and bash default", "on: push\ndefaults:\n  run:\n    shell: bash\njobs:\n  j:\n    runs-on: windows-latest\n    steps:\n" + co + runPin, false},
		{"job default shell cmd", "on: push\njobs:\n  j:\n    runs-on: x\n    defaults:\n      run:\n        shell: cmd\n    steps:\n" + co + runPin, true},
		{"job default shell bash -e", "on: push\njobs:\n  j:\n    runs-on: x\n    defaults:\n      run:\n        shell: bash -e {0}\n    steps:\n" + co + runPin, false},
		{"step shell pwsh", jobWith(co + "      - shell: pwsh\n        run: go run example.com/m/cmd/t@v1.0.0 ./...\n"), true},
		{"step shell bash", jobWith(co + "      - shell: bash\n        run: go run example.com/m/cmd/t@v1.0.0 ./...\n"), false},
		{"earlier step shell pwsh", jobWith(co + "      - shell: pwsh\n        run: echo hi\n" + runPin), true},
		{"container job", "on: push\njobs:\n  j:\n    runs-on: x\n    container: golang\n    steps:\n" + co + runPin, true},
		{"checkout with sparse cone mode", jobWith("      - uses: actions/checkout@v7\n        with:\n          sparse-checkout-cone-mode: false\n" + runPin), true},
		{"checkout with if", jobWith("      - uses: actions/checkout@v7\n        if: always()\n" + runPin), true},
		{"checkout with other with", jobWith("      - uses: actions/checkout@v7\n        with:\n          fetch-depth: 0\n" + runPin), false},
		{"git worktree", jobWith(co + "      - run: git worktree add ../x\n" + runPin), true},
		{"git reset soft", jobWith(co + "      - run: git reset --soft HEAD~1\n" + runPin), false},
		{"git status", jobWith(co + "      - run: git -C . status\n" + runPin), false},
		{"git with only global options", jobWith(co + "      - run: git --no-pager\n" + runPin), false},
		{"git -c checkout", jobWith(co + "      - run: git -C sub -c a=b checkout x\n" + runPin), true},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := fixtureRepo(t, c.wf)
			var out bytes.Buffer
			if _, _, err := fixRepo(&out, dir, "github.com/o/r", fakeGo(new([]call))); err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(out.String(), "left alone"); got != c.refused {
				t.Errorf("refused = %v, want %v\n%s", got, c.refused, out.String())
			}
		})
	}
}

func TestTrailerShapes(t *testing.T) {
	for s, want := range map[string]bool{
		"Co-Authored-By: A <a@x>": true,
		"A:b":                     true,
		"A: b\r":                  false,
		"A:":                      false,
		"A: ":                     false,
		"no colon":                false,
	} {
		if got := trailerRE.MatchString(s); got != want {
			t.Errorf("%q: %v, want %v", s, got, want)
		}
	}
}
