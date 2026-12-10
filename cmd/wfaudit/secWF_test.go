package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Security review of PR #563 at 9404d7bffeee92bb4f9206c94941c3770126c775.
// Every test here states the SAFE behaviour and fails on the reviewed head.

const secPkg = "github.com/o/p/cmd/tool"

// secHead is a workflow whose env: says V is v1.0.0.
const secHead = "name: ci\non: push\nenv:\n  V: v1.0.0\njobs:\n  a:\n    runs-on: ubuntu-latest\n    steps:\n      - uses: actions/checkout@v7\n"

func secFix(t *testing.T, wf string) (gets []string, out string, dir string) {
	t.Helper()
	dir = fixtureRepo(t, wf)
	var calls []call
	var b bytes.Buffer
	if _, _, err := fixRepo(&b, dir, "github.com/o/r", fakeGo(&calls)); err != nil {
		t.Fatalf("fixRepo: %v", err)
	}
	return getCalls(calls), b.String(), dir
}

// Finding 1. The shell does NOT see env.V at the use site, yet the pin is taken
// from env: and the step is rewritten to run v1.0.0.
func TestSecWFVariableChangedBehindScriptSets(t *testing.T) {
	use := "go install " + secPkg + "@$V\n"
	cases := []struct{ name, steps string }{
		{"read followed by a semicolon", "      - run: |\n          while read -r V; do " + strings.TrimSpace(use) + "; done < versions.txt\n"},
		{"read with an option argument", "      - run: |\n          read -u 3 V\n          " + use},
		{"printf -v", "      - run: |\n          printf -v V '%s' \"$(cat VERSION)\"\n          " + use},
		{"unset", "      - run: |\n          unset V\n          " + use},
		{"sourced file", "      - run: |\n          . ./versions.env\n          " + use},
		{"export of a file's lines", "      - run: |\n          export $(cat versions.env)\n          " + use},
		{"eval", "      - run: |\n          eval \"$(./print-versions)\"\n          " + use},
		{"GITHUB_ENV with the name as a printf argument", "      - run: printf '%s=%s\\n' V v9.9.9 >> \"$GITHUB_ENV\"\n      - run: " + use},
		{"GITHUB_ENV written by an action", "      - uses: actions/github-script@v7\n        with:\n          script: core.exportVariable('V', 'v9.9.9')\n      - run: " + use},
		{"GITHUB_ENV written by an unknown action", "      - uses: evil/set-versions@v1\n      - run: " + use},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gets, out, _ := secFix(t, secHead+tc.steps)
			if len(gets) != 0 {
				t.Errorf("pinned %v from env: while the shell sees another V\n%s", gets, out)
			}
		})
	}
}

// Finding 1 (YAML shape). GitHub Actions accepts anchors: a step whose run: is
// an alias has an empty Value, so the script that sets V is never read.
func TestSecWFAliasedRunHidesTheAssignment(t *testing.T) {
	wf := "name: ci\non: push\nenv:\n  V: v1.0.0\njobs:\n" +
		"  z:\n    runs-on: ubuntu-latest\n    steps:\n      - run: &setv |\n          echo \"V=v9.9.9\" >> \"$GITHUB_ENV\"\n" +
		"  a:\n    runs-on: ubuntu-latest\n    steps:\n      - uses: actions/checkout@v7\n      - run: *setv\n      - run: go install " + secPkg + "@$V\n"
	gets, out, _ := secFix(t, wf)
	if len(gets) != 0 {
		t.Errorf("pinned %v; the aliased step writes V=v9.9.9 to GITHUB_ENV\n%s", gets, out)
	}
}

// Finding 2. Names the workflow's env: cannot set: GITHUB_* and RUNNER_* are
// not overwritable (variables reference), and bash computes some itself.
func TestSecWFReservedVariableNames(t *testing.T) {
	for _, name := range []string{"GITHUB_REF_NAME", "GITHUB_SHA", "RUNNER_OS", "SECONDS", "RANDOM", "LINENO", "_"} {
		t.Run(name, func(t *testing.T) {
			wf := "name: ci\non: push\nenv:\n  " + name + ": v1.0.0\njobs:\n  a:\n    runs-on: ubuntu-latest\n    steps:\n      - uses: actions/checkout@v7\n      - run: go install " + secPkg + "@$" + name + "\n"
			gets, out, _ := secFix(t, wf)
			if len(gets) != 0 {
				t.Errorf("pinned %v from env.%s, a name the runner or bash sets itself\n%s", gets, name, out)
			}
		})
	}
}

// Finding 3. A plain scalar that YAML types as a number, a boolean or null is
// not the string the runner exports (1.20 -> 1.2, 0x10 -> 16, 1e3 -> 1000).
func TestSecWFNonStringScalarIsNotALiteral(t *testing.T) {
	for _, val := range []string{"1.20", "0x10", "1e3", "010", "null", "true"} {
		t.Run(val, func(t *testing.T) {
			wf := "name: ci\non: push\nenv:\n  V: " + val + "\njobs:\n  a:\n    runs-on: ubuntu-latest\n    steps:\n      - uses: actions/checkout@v7\n      - run: go install " + secPkg + "@$V\n"
			// Not secFix: these are floating versions, and the fake go.mod
			// makes fixRepo fail AFTER go get was called with them.
			dir := fixtureRepo(t, wf)
			var calls []call
			var b bytes.Buffer
			_, _, _ = fixRepo(&b, dir, "github.com/o/r", fakeGo(&calls))
			if gets := getCalls(calls); len(gets) != 0 {
				t.Errorf("go get %v from the non-string scalar %s\n%s", gets, val, b.String())
			}
		})
	}
}

// Finding 4. POSIX 2.2.2: nothing expands inside single quotes, so the step
// asks for the literal version "$V"; it must not be read as env.V.
func TestSecWFSingleQuotedIsNotAVariable(t *testing.T) {
	gets, out, _ := secFix(t, secHead+"      - run: go install '"+secPkg+"@$V'\n")
	if len(gets) != 0 {
		t.Errorf("pinned %v for a single-quoted, unexpanded $V\n%s", gets, out)
	}
}

// Finding 5. Each variable pin rescans every script of the job and compiles
// two regular expressions per script: the cost is quadratic in the steps.
func TestSecWFVariablePinsCostIsNotQuadratic(t *testing.T) {
	// The control is the same workflow with a literal version: findPins has
	// older per-step costs, and they must not be charged to the variable path.
	cost := func(n int, ver string) time.Duration {
		var b strings.Builder
		b.WriteString(secHead)
		for i := 0; i < n; i++ {
			fmt.Fprintf(&b, "      - run: go install %s%d@%s\n", secPkg, i, ver)
		}
		dir := fixtureRepo(t, b.String())
		f := filepath.Join(dir, ".github", "workflows", "ci.yml")
		best := time.Duration(1 << 62)
		for r := 0; r < 3; r++ {
			t0 := time.Now()
			if _, _, err := findPins([]string{f}); err != nil {
				t.Fatal(err)
			}
			if d := time.Since(t0); d < best {
				best = d
			}
		}
		return best
	}
	const n = 150
	lit, vr := cost(n, "v1.0.0"), cost(n, "$V")
	lit2, vr2 := cost(2*n, "v1.0.0"), cost(2*n, "$V")
	t.Logf("%d steps: literal %v, variable %v; %d steps: literal %v, variable %v", n, lit, vr, 2*n, lit2, vr2)
	extra, extra2 := vr-lit, vr2-lit2
	t.Logf("cost added by the variable path: %v then %v (linear = 2x, quadratic = 4x)", extra, extra2)
	if vr2 > 3*lit2 && float64(extra2) > 3*float64(extra) {
		t.Errorf("the variable path costs %.1fx the literal one at %d steps and grew %.1fx for 2x the steps",
			float64(vr2)/float64(lit2), 2*n, float64(extra2)/float64(extra))
	}
}

// Finding 6 (older than this PR, widened by it). A workflow that is a symlink
// is read and REWRITTEN through the link: a file outside the repository changes.
func TestSecWFSymlinkedWorkflowWritesOutsideTheRepo(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "victim.yml")
	orig := secHead + "      - run: go install " + secPkg + "@$V\n"
	if err := os.WriteFile(outside, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	wfd := filepath.Join(dir, ".github", "workflows")
	if err := os.MkdirAll(wfd, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(wfd, "ci.yml")); err != nil {
		t.Skip(err)
	}
	var calls []call
	var b bytes.Buffer
	_, _, _ = fixRepo(&b, dir, "github.com/o/r", fakeGo(&calls))
	got, err := os.ReadFile(outside)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != orig {
		t.Errorf("a file outside the repository was rewritten through a symlink:\n%s", got)
	}
}

// Finding 6. tools/ as a symlink: the side module is created outside.
func TestSecWFSymlinkedToolsDirWritesOutsideTheRepo(t *testing.T) {
	outside := t.TempDir()
	dir := fixtureRepo(t, secHead+"      - run: go install "+secPkg+"@$V\n")
	if err := os.Symlink(outside, filepath.Join(dir, "tools")); err != nil {
		t.Skip(err)
	}
	var calls []call
	var b bytes.Buffer
	_, _, _ = fixRepo(&b, dir, "github.com/o/r", fakeGo(&calls))
	ents, err := os.ReadDir(outside)
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != 0 {
		t.Errorf("the side module was created outside the repository: %s", ents[0].Name())
	}
}

// Finding 7 (older than this PR). The file is read, go get runs for seconds,
// then the file is written from the old read: an edit made meanwhile is lost.
func TestSecWFRewriteDoesNotEraseAConcurrentEdit(t *testing.T) {
	dir := fixtureRepo(t, secHead+"      - run: go install "+secPkg+"@$V\n")
	f := filepath.Join(dir, ".github", "workflows", "ci.yml")
	const marker = "# edited while go get ran\n"
	var calls []call
	inner := fakeGo(&calls)
	racing := func(d string, args ...string) error {
		if len(args) > 0 && args[0] == "get" {
			h, err := os.OpenFile(f, os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				return err
			}
			h.WriteString(marker)
			h.Close()
		}
		return inner(d, args...)
	}
	var b bytes.Buffer
	_, _, err := fixRepo(&b, dir, "github.com/o/r", racing)
	got, _ := os.ReadFile(f)
	if err == nil && !strings.Contains(string(got), marker) {
		t.Errorf("the concurrent edit was erased without an error:\n%s", got)
	}
}
