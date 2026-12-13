package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Security re-review of PR #563 at 036337c6720e4998d17e73f3f47067614d3ac7c0.
// Every test states the SAFE behaviour; a test that fails is a finding.

// r2RealGo runs the real go command for `go mod …` (offline) and records
// `go get` without running it: the test needs what cmd/go does to go.mod, not
// the network.
func r2RealGo(t *testing.T, calls *[]call) goRunner {
	t.Helper()
	return func(dir string, args ...string) error {
		*calls = append(*calls, call{filepath.Base(dir), strings.Join(args, " ")})
		if len(args) > 0 && args[0] == "get" {
			return nil
		}
		c := exec.Command("go", args...)
		c.Dir = dir
		c.Env = append(os.Environ(), "GOPROXY=off", "GOFLAGS=-mod=mod", "GOWORK=off", "GOTOOLCHAIN=local")
		b, err := c.CombinedOutput()
		t.Logf("go %s: err=%v %s", strings.Join(args, " "), err, bytes.TrimSpace(b))
		return err
	}
}

// R2-1. insideRepo guards the workflow, tools/ and tools/<name>, but not the
// FILES cmd/go writes in the side module. A repository that tracks
// tools/<name>/go.mod as a symlink has `go mod tidy` (and `go get -tool`)
// rewrite the link's target: a go.mod outside the repository.
func TestR2SecSideModuleGoModSymlinkWritesOutside(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip(err)
	}
	wf := secHead + "      - run: go install " + secPkg + "@$V\n"
	t.Run("existing go.mod outside", func(t *testing.T) {
		victim := filepath.Join(t.TempDir(), "go.mod")
		orig := "module example.invalid/victim\n\ngo 1.24\n\nrequire example.invalid/dep v1.0.0\n"
		if err := os.WriteFile(victim, []byte(orig), 0o644); err != nil {
			t.Fatal(err)
		}
		dir := fixtureRepo(t, wf)
		mdir := filepath.Join(dir, "tools", "tool")
		if err := os.MkdirAll(mdir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(victim, filepath.Join(mdir, "go.mod")); err != nil {
			t.Skip(err)
		}
		var calls []call
		var b bytes.Buffer
		_, _, err := fixRepo(&b, dir, "github.com/o/r", r2RealGo(t, &calls))
		got, rerr := os.ReadFile(victim)
		if rerr != nil {
			t.Fatal(rerr)
		}
		if string(got) != orig {
			t.Errorf("a go.mod outside the repository was rewritten through tools/tool/go.mod (fixRepo err=%v):\n%s", err, got)
		}
		if len(calls) != 0 && err == nil {
			t.Errorf("go ran in a side module whose go.mod leaves the repository: %v", calls)
		}
	})
	t.Run("dangling go.mod creates a file outside", func(t *testing.T) {
		outside := t.TempDir()
		victim := filepath.Join(outside, "planted.mod")
		dir := fixtureRepo(t, wf)
		mdir := filepath.Join(dir, "tools", "tool")
		if err := os.MkdirAll(mdir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(victim, filepath.Join(mdir, "go.mod")); err != nil {
			t.Skip(err)
		}
		var calls []call
		var b bytes.Buffer
		_, _, err := fixRepo(&b, dir, "github.com/o/r", r2RealGo(t, &calls))
		if got, rerr := os.ReadFile(victim); rerr == nil {
			t.Errorf("a file was created outside the repository through a dangling tools/tool/go.mod (fixRepo err=%v):\n%s", err, got)
		}
	})
}

// R2-2. The scan is called fail-closed, yet these scripts change V (or can)
// without the name V appearing and without a word of dangerRE.
func TestR2SecVariableChangedBehindTheScan(t *testing.T) {
	use := "      - run: go install " + secPkg + "@$V\n"
	cases := []struct{ name, wf string }{
		{"export of a quoted line read from a file",
			secHead + "      - run: |\n          while read -r line; do export \"$line\"; done < versions.env\n" + use},
		{"export of a computed name",
			secHead + "      - run: |\n          while IFS== read -r k v; do export \"$k=$v\"; done < versions.env\n          go install " + secPkg + "@$V\n"},
		{"declare of a quoted line",
			secHead + "      - run: |\n          declare -x \"$(cat versions.env)\"\n          go install " + secPkg + "@$V\n"},
		{"printf -v into a computed name",
			secHead + "      - run: |\n          while IFS== read -r k v; do printf -v \"$k\" '%s' \"$v\"; done < versions.env\n          go install " + secPkg + "@$V\n"},
		{"script text injected by an expression, earlier step",
			secHead + "      - run: ${{ matrix.setup }}\n" + use},
		{"script text injected by an expression, same step",
			secHead + "      - run: |\n          ${{ inputs.prelude }}\n          go install " + secPkg + "@$V\n"},
		{"BASH_ENV set in env:, sourced by every bash step",
			strings.Replace(secHead, "  V: v1.0.0\n", "  V: v1.0.0\n  BASH_ENV: ./ci/versions.sh\n", 1) + use},
		{"BASH_ENV set in the step's env:",
			secHead + "      - run: go install " + secPkg + "@$V\n        env:\n          BASH_ENV: ./ci/versions.sh\n"},
		{"custom shell command line sets it",
			secHead + "      - run: go install " + secPkg + "@$V\n        shell: bash -c \"V=v9.9.9; source {0}\"\n"},
		{"login shell reads the profile",
			secHead + "      - run: echo 'V=v9.9.9' >> ~/.bash_profile\n      - run: go install " + secPkg + "@$V\n        shell: bash -l {0}\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gets, out, _ := secFix(t, tc.wf)
			if len(gets) != 0 {
				t.Errorf("pinned %v from env: while the shell can see another V\n%s", gets, out)
			}
		})
	}
}

// R2-3. A whole STEP that is an alias (`- *setv`) has no run: and no uses: as
// far as get() can tell, so newJobScan sees neither the GITHUB_ENV write nor
// the action. The round-1 fix covered `run: *alias` only.
func TestR2SecAliasedStepHidesTheHazard(t *testing.T) {
	use := "      - run: go install " + secPkg + "@$V\n"
	for name, anchored := range map[string]string{
		"run step":  "      - &setv\n        run: echo \"V=v9.9.9\" >> \"$GITHUB_ENV\"\n",
		"uses step": "      - &setv\n        uses: evil/set-versions@v1\n",
	} {
		t.Run(name, func(t *testing.T) {
			wf := "name: ci\non: push\nenv:\n  V: v1.0.0\njobs:\n" +
				"  z:\n    runs-on: ubuntu-latest\n    steps:\n" + anchored +
				"  a:\n    runs-on: ubuntu-latest\n    steps:\n      - uses: actions/checkout@v7\n      - *setv\n" + use
			gets, out, _ := secFix(t, wf)
			if len(gets) != 0 {
				t.Errorf("pinned %v; the aliased step changes V before the use\n%s", gets, out)
			}
		})
	}
}

// R2-4. insideRepo is asked once, before `go get` runs for seconds; the write
// re-reads the CONTENT but not where the path leads. A path swapped for a
// symlink meanwhile is written through.
func TestR2SecWorkflowSwappedForASymlinkDuringGoGet(t *testing.T) {
	wf := secHead + "      - run: go install " + secPkg + "@$V\n"
	dir := fixtureRepo(t, wf)
	f := filepath.Join(dir, ".github", "workflows", "ci.yml")
	victim := filepath.Join(t.TempDir(), "victim.yml")
	if err := os.WriteFile(victim, []byte(wf), 0o644); err != nil {
		t.Fatal(err)
	}
	var calls []call
	inner := fakeGo(&calls)
	swapped := false
	racing := func(d string, args ...string) error {
		if len(args) > 0 && args[0] == "get" && !swapped {
			swapped = true
			if err := os.Remove(f); err != nil {
				return err
			}
			if err := os.Symlink(victim, f); err != nil {
				t.Skip(err)
			}
		}
		return inner(d, args...)
	}
	var b bytes.Buffer
	_, _, err := fixRepo(&b, dir, "github.com/o/r", racing)
	got, rerr := os.ReadFile(victim)
	if rerr != nil {
		t.Fatal(rerr)
	}
	if string(got) != wf {
		t.Errorf("a file outside the repository was rewritten (fixRepo err=%v):\n%s", err, got)
	}
}

// R2-5. Two side modules must never share a directory: the suffix that tells
// two versions apart is not checked against the names already taken.
func TestR2SecSideModuleNamesAreUnique(t *testing.T) {
	for name, pins := range map[string][]pin{
		"sanitised versions collide": {
			{file: "f", verb: "install", pkg: "o/p/cmd/a", ver: "v1.0.0", start: 1, end: 1},
			{file: "f", verb: "install", pkg: "o/p/cmd/a", ver: "v1.0.1+x", start: 2, end: 2},
			{file: "f", verb: "install", pkg: "o/p/cmd/a", ver: "v1.0.1-x", start: 3, end: 3},
		},
		"a tool named like another's suffixed directory": {
			{file: "f", verb: "install", pkg: "o/p/cmd/a", ver: "v1.0.0", start: 1, end: 1},
			{file: "f", verb: "install", pkg: "o/q/cmd/a-v3.0.0", ver: "v2.0.0", start: 2, end: 2},
			{file: "f", verb: "install", pkg: "o/p/cmd/a", ver: "v3.0.0", start: 3, end: 3},
		},
	} {
		t.Run(name, func(t *testing.T) {
			mods, _, _ := planModules(pins)
			seen := map[string]string{}
			for _, m := range mods {
				if prev, dup := seen[m.name]; dup {
					t.Errorf("tools/%s holds both %s and %s: one go.mod, two pinned versions", m.name, prev, m.ver)
				}
				seen[m.name] = m.ver
			}
		})
	}
}

// R2-6. Resource bounds on a hostile workflow. findPins re-reads the earlier
// steps for every pin (treeRefusal) and re-splits the whole file for every
// job, and nothing bounds the file: the cost must not be quadratic.
func TestR2SecCostOnAHostileWorkflowIsNotQuadratic(t *testing.T) {
	// The work is counted (scanSteps), not timed: a count does not move with
	// the load of the machine.
	best := func(wf string) int64 {
		dir := fixtureRepo(t, wf)
		f := filepath.Join(dir, ".github", "workflows", "ci.yml")
		before := scanSteps.Load()
		if _, _, err := findPins([]string{f}); err != nil {
			t.Fatal(err)
		}
		return scanSteps.Load() - before
	}
	shapes := map[string]func(n int) string{
		"one pin per step": func(n int) string {
			var b strings.Builder
			b.WriteString(secHead)
			for i := 0; i < n; i++ {
				fmt.Fprintf(&b, "      - run: go install %s%d@v1.0.0\n", secPkg, i)
			}
			return b.String()
		},
		"one pin per line of one script": func(n int) string {
			var b strings.Builder
			b.WriteString(secHead + "      - run: |\n")
			for i := 0; i < n; i++ {
				fmt.Fprintf(&b, "          go install %s%d@v1.0.0\n", secPkg, i)
			}
			return b.String()
		},
		"many jobs without a pin": func(n int) string {
			var b strings.Builder
			b.WriteString("name: ci\non: push\njobs:\n")
			for i := 0; i < n; i++ {
				fmt.Fprintf(&b, "  j%d:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo hi\n", i)
			}
			return b.String()
		},
	}
	for name, mk := range shapes {
		t.Run(name, func(t *testing.T) {
			const n = 1000
			d1, d2, d4 := best(mk(n)), best(mk(2*n)), best(mk(4*n))
			t.Logf("work at %d: %d, %d: %d, %d: %d (linear = 4x for 4x the input)", n, d1, 2*n, d2, 4*n, d4)
			if d1 == 0 {
				t.Fatal("scanSteps counted nothing: the test measures no work")
			}
			if float64(d4) > 4.5*float64(d1) {
				t.Errorf("4x the input costs %.1fx the work (%d -> %d): quadratic, and no bound on the file", float64(d4)/float64(d1), d1, d4)
			}
		})
	}
}
