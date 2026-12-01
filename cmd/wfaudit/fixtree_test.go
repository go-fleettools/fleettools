package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func jobWith(steps string) string {
	return "on: push\njobs:\n  j:\n    runs-on: x\n    steps:\n" + steps
}

const pinStep = "      - run: go install example.com/m/cmd/t@v1.0.0\n"

// go-vcs/docs, before go-vcs/docs#20: the deploy job checks the repository out
// at path: gh-pages, switches that tree to the gh-pages branch, and only then
// runs the pinned tools. ${{ github.workspace }}/tools/<name> did not exist
// there; pull requests skip the deploy job, so only main went red.
const goVCSDocsDeploy = `on: push
jobs:
  deploy:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v7
        with:
          path: gh-pages
          fetch-depth: 0

      - name: Switch to gh-pages
        working-directory: gh-pages
        run: |
          git checkout gh-pages

      - name: Publish
        run: >-
          go run github.com/go-fleettools/fleettools/cmd/pagespublish@v0.150.0
          site gh-pages
`

// Every case where the tree at the workspace root is not provably the
// triggering commit: the step is refused, named by file:line with the reason,
// and the file is left byte for byte as it was.
func TestFixRefusesAStepWhoseTreeMayNotBeThere(t *testing.T) {
	for _, c := range []struct{ name, wf, line, why string }{
		{"no checkout", jobWith(pinStep), "ci.yml:6", "no actions/checkout"},
		{"checkout after the step", jobWith(pinStep + "      - uses: actions/checkout@v7\n"), "ci.yml:6", "no actions/checkout"},
		{"checkout with path", jobWith("      - uses: actions/checkout@v7\n        with:\n          path: src\n" + pinStep), "ci.yml:9", "path: src"},
		{"checkout of another repository", jobWith("      - uses: actions/checkout@v7\n        with:\n          repository: o/other\n" + pinStep), "ci.yml:9", "another repository"},
		{"checkout of another ref", jobWith("      - uses: actions/checkout@v7\n        with:\n          ref: gh-pages\n" + pinStep), "ci.yml:9", "ref is gh-pages"},
		{"second checkout with path", jobWith("      - uses: actions/checkout@v7\n      - uses: actions/checkout@v7\n        with:\n          path: gh-pages\n" + pinStep), "ci.yml:10", "path: gh-pages"},
		{"git checkout in an earlier step", jobWith("      - uses: actions/checkout@v7\n      - run: git checkout gh-pages\n" + pinStep), "ci.yml:8", "git checkout or git switch"},
		{"git switch in an earlier step", jobWith("      - uses: actions/checkout@v7\n      - run: git switch -c x\n" + pinStep), "ci.yml:8", "git checkout or git switch"},
		{"git checkout earlier in the same step", jobWith("      - uses: actions/checkout@v7\n      - run: |\n          git checkout gh-pages\n          go install example.com/m/cmd/t@v1.0.0\n"), "ci.yml:9", "git checkout or git switch"},
		{"go-vcs/docs before #20", goVCSDocsDeploy, "ci.yml:", "path: gh-pages"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := fixtureRepo(t, c.wf)
			var out bytes.Buffer
			var calls []call
			changed, _, err := fixRepo(&out, dir, "github.com/o/r", fakeGo(&calls))
			if err != nil {
				t.Fatal(err)
			}
			if len(changed) != 0 || len(calls) != 0 {
				t.Errorf("a refused step still changed %v, ran %v", changed, calls)
			}
			if !strings.Contains(out.String(), "left alone: "+c.line) || !strings.Contains(out.String(), c.why) || !strings.Contains(out.String(), "nothing fixed") {
				t.Errorf("output %q lacks %q and %q", out.String(), c.line, c.why)
			}
			b, _ := os.ReadFile(filepath.Join(dir, ".github", "workflows", "ci.yml"))
			if string(b) != c.wf {
				t.Errorf("the workflow was rewritten:\n%s", b)
			}
			if _, err := os.Stat(filepath.Join(dir, "tools")); err == nil {
				t.Error("a refused run still wrote tools/")
			}
		})
	}
}

// What happens before the checkout, and after the pin, does not move the tree
// the step sees; an unrelated `uses:` step in between does not hide a later move.
func TestFixTreeRefusalReadsTheRightSteps(t *testing.T) {
	co := "      - uses: actions/checkout@v7\n"
	for _, c := range []struct {
		name, wf string
		refused  bool
	}{
		{"git switch before the checkout", jobWith("      - run: git switch x\n" + co + pinStep), false},
		{"git checkout after the pin, same step", jobWith(co + "      - run: |\n          go install example.com/m/cmd/t@v1.0.0\n          git checkout x\n"), false},
		{"earlier multi-line step with git checkout late", jobWith(co + "      - run: |\n          echo a\n          echo b\n          echo c\n          git checkout x\n" + pinStep), true},
		{"a uses step between checkout and the move", jobWith(co + "      - uses: actions/setup-go@v6\n      - run: git checkout x\n" + pinStep), true},
		{"a uses step between, no move", jobWith(co + "      - uses: actions/setup-go@v6\n" + pinStep), false},
		{"ref github.ref", jobWith("      - uses: actions/checkout@v7\n        with:\n          ref: ${{ github.ref }}\n" + pinStep), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := fixtureRepo(t, c.wf)
			var out bytes.Buffer
			if _, _, err := fixRepo(&out, dir, "github.com/o/r", fakeGo(new([]call))); err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(out.String(), "left alone"); got != c.refused {
				t.Errorf("refused = %v, want %v: %q", got, c.refused, out.String())
			}
		})
	}
}

// A refused step does not stop the others: the job that checks out normally is
// rewritten, the deploy job is left alone.
func TestFixRewritesWhatItCanAndRefusesTheRest(t *testing.T) {
	wf := "on: push\njobs:\n  a:\n    runs-on: x\n    steps:\n      - uses: actions/checkout@v7\n        with:\n          ref: ${{ github.sha }}\n" + pinStep +
		"  b:\n    runs-on: x\n    steps:\n      - uses: actions/checkout@v7\n        with:\n          path: src\n      - run: go install example.com/m/cmd/u@v1.0.0\n"
	dir := fixtureRepo(t, wf)
	var out bytes.Buffer
	if _, _, err := fixRepo(&out, dir, "github.com/o/r", fakeGo(new([]call))); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, ".github", "workflows", "ci.yml"))
	s := string(b)
	if !strings.Contains(s, "go -C \"${{ github.workspace }}/tools/t\" install example.com/m/cmd/t\n") ||
		!strings.Contains(s, "go install example.com/m/cmd/u@v1.0.0\n") {
		t.Errorf("rewritten workflow:\n%s", s)
	}
	if !strings.Contains(out.String(), "left alone: ci.yml:16 its job's checkout uses path: src") || strings.Contains(out.String(), "nothing fixed") {
		t.Errorf("output %q", out.String())
	}
}
