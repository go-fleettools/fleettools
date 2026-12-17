package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// Each test here observes the cost of one guard of the cover-total rewrite: it
// is red with the guard's condition forced false and green with the guard.

const goodGate = "          test \"$(go tool cover -func=cover.out | tail -1 | awk '{print $3}')\" = \"100.0%\" || exit 1\n"

const covblocksGoMod = "module github.com/o/r/tools/covblocks\n\ngo 1.24\n\nrequire github.com/go-fleettools/fleettools v0.9.0\n\ntool github.com/go-fleettools/fleettools/cmd/covblocks\n"

// symlinkOrSkip makes a link, or skips a platform that cannot.
func symlinkOrSkip(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
}

// failOnCrash turns a crash inside the code under test into a failed
// assertion: a guard that exists to refuse input the code would crash on is
// then held by an assertion, not by the luck of a dying test binary. Use it as
// `defer failOnCrash(t)` first in a test.
func failOnCrash(t *testing.T) {
	t.Helper()
	if r := recover(); r != nil {
		t.Errorf("the code under test crashed on input a guard must refuse: %v", r)
	}
}

func writeOrFatal(t *testing.T, p string, data []byte, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, data, mode); err != nil {
		t.Fatal(err)
	}
}

// onceGet runs f the first time go is asked to `get -tool`, that is while the
// side module is being built and the workflows are in memory only.
func onceGet(inner goRunner, f func()) goRunner {
	done := false
	return func(dir string, args ...string) error {
		if err := inner(dir, args...); err != nil {
			return err
		}
		if !done && len(args) >= 2 && args[0] == "get" && args[1] == "-tool" {
			done = true
			f()
		}
		return nil
	}
}

func TestFixCoverGatesFailuresWriteNothing(t *testing.T) {
	covblocksQuery = "latest"
	wfText := covWorkflow(covStep(goodGate))
	cases := []struct {
		name  string
		setup func(t *testing.T, dir string) goRunner
		want  string
	}{
		{"workflow too large", func(t *testing.T, dir string) goRunner {
			writeOrFatal(t, filepath.Join(dir, ".github", "workflows", "ci.yml"), bytes.Repeat([]byte("#"), maxWorkflowBytes+10), 0o644)
			return fakeCovGo(new([]call))
		}, "larger than"},
		{"workflow does not parse", func(t *testing.T, dir string) goRunner {
			writeOrFatal(t, filepath.Join(dir, ".github", "workflows", "ci.yml"), []byte("on: [push\n"), 0o644)
			return fakeCovGo(new([]call))
		}, "ci.yml"},
		{"side module go.mod is a link", func(t *testing.T, dir string) goRunner {
			out := filepath.Join(t.TempDir(), "go.mod")
			writeOrFatal(t, out, []byte(covblocksGoMod), 0o644)
			if err := os.MkdirAll(filepath.Join(dir, "tools", "covblocks"), 0o755); err != nil {
				t.Fatal(err)
			}
			symlinkOrSkip(t, out, filepath.Join(dir, "tools", "covblocks", "go.mod"))
			return fakeCovGo(new([]call))
		}, "symlink"},
		{"side module go.mod too large", func(t *testing.T, dir string) goRunner {
			writeOrFatal(t, filepath.Join(dir, "tools", "covblocks", "go.mod"), bytes.Repeat([]byte("/"), maxWorkflowBytes+10), 0o644)
			return fakeCovGo(new([]call))
		}, "larger than"},
		{"side module directory is a link out of the repository", func(t *testing.T, dir string) goRunner {
			out := t.TempDir()
			writeOrFatal(t, filepath.Join(out, "go.mod"), []byte(covblocksGoMod), 0o644)
			if err := os.MkdirAll(filepath.Join(dir, "tools"), 0o755); err != nil {
				t.Fatal(err)
			}
			symlinkOrSkip(t, out, filepath.Join(dir, "tools", "covblocks"))
			return fakeCovGo(new([]call))
		}, "outside the repository"},
		{"go fails", func(t *testing.T, dir string) goRunner {
			return func(string, ...string) error { return errors.New("boom from go") }
		}, "boom from go"},
		{"workflow changed during the build", func(t *testing.T, dir string) goRunner {
			f := filepath.Join(dir, ".github", "workflows", "ci.yml")
			return onceGet(fakeCovGo(new([]call)), func() {
				b, _ := os.ReadFile(f)
				writeOrFatal(t, f, append(b, "# raced\n"...), 0o644)
			})
		}, "changed while the side module was built"},
		{"workflow unreadable after the build", func(t *testing.T, dir string) goRunner {
			f := filepath.Join(dir, ".github", "workflows", "ci.yml")
			return onceGet(fakeCovGo(new([]call)), func() {
				if err := os.Chmod(f, 0); err != nil {
					t.Skipf("no mode bits here: %v", err)
				}
				if _, err := os.ReadFile(f); err == nil {
					os.Chmod(f, 0o644)
					t.Skip("mode bits are not enforced for this user (root, or a platform without them)")
				}
			})
		}, "permission denied"},
		{"workflow read-only", func(t *testing.T, dir string) goRunner {
			f := filepath.Join(dir, ".github", "workflows", "ci.yml")
			if err := os.Chmod(f, 0o444); err != nil {
				t.Skipf("no mode bits here: %v", err)
			}
			return fakeCovGo(new([]call))
		}, "not writable"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := fixtureRepo(t, wfText)
			run := c.setup(t, dir)
			f := filepath.Join(dir, ".github", "workflows", "ci.yml")
			before, _ := os.ReadFile(f)
			var out bytes.Buffer
			changed, _, n, err := fixCoverGates(&out, dir, "github.com/o/r", run)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want one naming %q (output %q)", err, c.want, out.String())
			}
			if len(changed) != 0 || n != 0 {
				t.Errorf("a failure reported %v, %d gates", changed, n)
			}
			after, _ := os.ReadFile(f)
			if c.name == "workflow changed during the build" {
				before = append(before, "# raced\n"...)
			}
			if c.name != "workflow unreadable after the build" && !bytes.Equal(before, after) {
				t.Errorf("the failure changed the workflow:\n%s", after)
			}
		})
	}
}

// a second workflow turned into a link while go ran: the first must not be
// written either, the refusal comes before any write.
func TestFixCoverGatesRefuseALinkedWorkflowBeforeWritingAny(t *testing.T) {
	covblocksQuery = "latest"
	wfText := covWorkflow(covStep(goodGate))
	dir := fixtureRepo(t, wfText)
	wfdir := filepath.Join(dir, ".github", "workflows")
	writeOrFatal(t, filepath.Join(wfdir, "ci2.yml"), []byte(wfText), 0o644)
	outside := filepath.Join(t.TempDir(), "ci2.yml")
	writeOrFatal(t, outside, []byte(wfText), 0o644)
	run := onceGet(fakeCovGo(new([]call)), func() {
		os.Remove(filepath.Join(wfdir, "ci2.yml"))
		symlinkOrSkip(t, outside, filepath.Join(wfdir, "ci2.yml"))
	})
	_, _, _, err := fixCoverGates(new(bytes.Buffer), dir, "github.com/o/r", run)
	if err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("err = %v", err)
	}
	if got := readFile(t, filepath.Join(wfdir, "ci.yml")); got != wfText {
		t.Errorf("the first workflow was written before the second was refused:\n%s", got)
	}
	if got := readFile(t, outside); got != wfText {
		t.Errorf("a file outside the repository was written:\n%s", got)
	}
}

// the workflows directory turned into a link out of the repository while go ran
func TestFixCoverGatesRefuseAWorkflowsDirectoryMovedOutside(t *testing.T) {
	covblocksQuery = "latest"
	wfText := covWorkflow(covStep(goodGate))
	dir := fixtureRepo(t, wfText)
	wfdir := filepath.Join(dir, ".github", "workflows")
	outside := filepath.Join(t.TempDir(), "workflows")
	run := onceGet(fakeCovGo(new([]call)), func() {
		if err := os.Rename(wfdir, outside); err != nil {
			t.Fatal(err)
		}
		symlinkOrSkip(t, outside, wfdir)
	})
	_, _, _, err := fixCoverGates(new(bytes.Buffer), dir, "github.com/o/r", run)
	if err == nil || !strings.Contains(err.Error(), "outside the repository") {
		t.Fatalf("err = %v", err)
	}
	if got := readFile(t, filepath.Join(outside, "ci.yml")); got != wfText {
		t.Errorf("a file outside the repository was written:\n%s", got)
	}
}

// a fault in tools/covblocks fails a run that has a gate to rewrite, and a
// repository without a gate is not looked at: the module is not read at all.
func TestFixCoverGatesOnlyLooksAtTheModuleWhenThereIsAGate(t *testing.T) {
	covblocksQuery = "latest"
	out := filepath.Join(t.TempDir(), "go.mod")
	writeOrFatal(t, out, []byte(covblocksGoMod), 0o644)
	linked := func(t *testing.T, dir string) {
		if err := os.MkdirAll(filepath.Join(dir, "tools", "covblocks"), 0o755); err != nil {
			t.Fatal(err)
		}
		symlinkOrSkip(t, out, filepath.Join(dir, "tools", "covblocks", "go.mod"))
	}
	t.Run("no gate", func(t *testing.T) {
		dir := fixtureRepo(t, covWorkflow("      - run: go test ./...\n"))
		linked(t, dir)
		var calls []call
		if _, _, n, err := fixCoverGates(new(bytes.Buffer), dir, "github.com/o/r", fakeCovGo(&calls)); err != nil || n != 0 || len(calls) != 0 {
			t.Errorf("n %d err %v calls %v", n, err, calls)
		}
	})
	t.Run("a gate, through fixRepo", func(t *testing.T) {
		wfText := covWorkflow(covStep(goodGate))
		dir := fixtureRepo(t, wfText)
		linked(t, dir)
		_, _, err := fixRepo(new(bytes.Buffer), dir, "github.com/o/r", fakeCovGo(new([]call)))
		if err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("err = %v", err)
		}
		if got := readFile(t, filepath.Join(dir, ".github", "workflows", "ci.yml")); got != wfText {
			t.Errorf("the workflow changed:\n%s", got)
		}
	})
}

func TestFixCoverGatesToleratesWorkflowsWithoutJobs(t *testing.T) {
	covblocksQuery = "latest"
	for name, wf := range map[string]string{
		"empty file":       "",
		"only a comment":   "# nothing here\n",
		"no jobs":          "on: push\n",
		"jobs not a map":   "on: push\njobs: 3\n",
		"job without step": "on: push\njobs:\n  a:\n    runs-on: x\n",
	} {
		t.Run(name, func(t *testing.T) {
			defer failOnCrash(t)
			dir := fixtureRepo(t, wf)
			var calls []call
			_, _, n, err := fixCoverGates(new(bytes.Buffer), dir, "github.com/o/r", fakeCovGo(&calls))
			if err != nil || n != 0 || len(calls) != 0 {
				t.Errorf("n %d err %v calls %v", n, err, calls)
			}
		})
	}
}

func TestFindPinsAndFixPinsFailOnWhatTheyCannotRead(t *testing.T) {
	dir := fixtureRepo(t, "on: [push\n")
	f := filepath.Join(dir, ".github", "workflows", "ci.yml")
	if _, _, err := findPins([]string{f}); err == nil || !strings.Contains(err.Error(), "ci.yml") {
		t.Errorf("an unparsable workflow: %v", err)
	}
	if _, _, err := findPins([]string{filepath.Join(dir, "absent.yml")}); err == nil {
		t.Error("a missing workflow is not an error")
	}
	if _, _, err := fixPins(new(bytes.Buffer), dir, "github.com/o/r", fakeGo(new([]call))); err == nil || !strings.Contains(err.Error(), "ci.yml") {
		t.Errorf("fixPins on an unparsable workflow: %v", err)
	}
	big := fixtureRepo(t, "on: push\n")
	writeOrFatal(t, filepath.Join(big, ".github", "workflows", "ci.yml"), bytes.Repeat([]byte("#"), maxWorkflowBytes+10), 0o644)
	if _, _, err := fixPins(new(bytes.Buffer), big, "github.com/o/r", fakeGo(new([]call))); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("fixPins on an oversize workflow: %v", err)
	}
}

func TestSkeletonKeepsWhatFollowsAnExpansionInQuotes(t *testing.T) {
	for _, s := range []string{`echo "${X}" ; rm y`, `echo "${{ github.sha }}" ; rm y`} {
		if got := skeleton(s); !strings.Contains(got, "rm") {
			t.Errorf("skeleton(%q) = %q lost the command after the expansion", s, got)
		}
	}
	// an expansion that is never closed ends the line, it does not panic
	for _, s := range []string{`echo "${X`, `echo "${{ github.sha`} {
		if got := skeleton(s); strings.Contains(got, "github") {
			t.Errorf("skeleton(%q) = %q", s, got)
		}
	}
}

func parseRun(t *testing.T, src string) (*yaml.Node, []string) {
	t.Helper()
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(src), &doc); err != nil {
		t.Fatal(err)
	}
	_, steps := get(doc.Content[0], "steps")
	_, run := get(steps.Content[0], "run")
	return run, strings.Split(src, "\n")
}

func TestPlaceGateRefusesWhatItCannotMap(t *testing.T) {
	defer failOnCrash(t)
	// the file is shorter than the script: the second x has no line
	src := "steps:\n  - run: |\n      x\n      x\n"
	run, flines := parseRun(t, src)
	plan := gatePlan{first: 1, lines: []int{1}, profile: "cover.out"}
	if _, why := placeGate("f", flines, run, plan); why != "" {
		t.Fatalf("a mappable gate was refused: %s", why)
	}
	if _, why := placeGate("f", flines[:3], run, plan); !strings.Contains(why, "not the file's lines") {
		t.Errorf("a script line past the end of the file: why = %q", why)
	}
	// the file line has other text than the script line
	other := append([]string(nil), flines...)
	other[3] = "      y"
	if _, why := placeGate("f", other, run, plan); !strings.Contains(why, "not the file's lines") {
		t.Errorf("a script line that is not the file's: why = %q", why)
	}

	// a plain scalar holding a blank line has two script lines
	run, flines = parseRun(t, "steps:\n  - run: foo\n\n      bar\n")
	if run.Value != "foo\nbar" {
		t.Fatalf("value %q", run.Value)
	}
	if _, why := placeGate("f", flines, run, gatePlan{first: 0, lines: []int{0}, profile: "cover.out"}); !strings.Contains(why, "multi-line plain scalar") {
		t.Errorf("multi-line plain scalar: why = %q", why)
	}

	// a value that is not on the line as it is (a node a parser would not make)
	node := &yaml.Node{Kind: yaml.ScalarNode, Value: "cmd ", Line: 1}
	if _, why := placeGate("f", []string{"run: cmd"}, node, gatePlan{first: 0, lines: []int{0}, profile: "cover.out"}); !strings.Contains(why, "not on one line") {
		t.Errorf("a value missing from its line: why = %q", why)
	}
}

func TestApplyCoverEditsChecksItsOwnResult(t *testing.T) {
	src := "jobs:\n  a:\n    steps:\n      - run: |\n          x\n"
	ok := coverEdit{flines: []int{4}, first: 4, repl: "          x", want: "x", path: [2]int{1, 0}}
	if next, why := applyCoverEdits([]byte(src), []coverEdit{ok}); why != "" || string(next) != src {
		t.Fatalf("a consistent edit was refused: %q %q", why, next)
	}
	cases := []struct {
		name string
		src  string
		es   []coverEdit
		want string
	}{
		{"two gates share a line", src, []coverEdit{ok, ok}, "share a line"},
		{"rewrite does not parse", src, []coverEdit{{flines: []int{4}, first: 4, repl: "a: [", want: "x", path: [2]int{1, 0}}}, "does not parse"},
		{"no jobs", "on: push\n", []coverEdit{{flines: []int{0}, first: 0, repl: "on: push", want: "x", path: [2]int{1, 0}}}, "changed the shape"},
		{"job past the end", src, []coverEdit{{flines: []int{4}, first: 4, repl: "          x", want: "x", path: [2]int{9, 0}}}, "changed the shape"},
		{"step past the end", src, []coverEdit{{flines: []int{4}, first: 4, repl: "          x", want: "x", path: [2]int{1, 9}}}, "changed the shape"},
		{"step without steps", "jobs:\n  a:\n    runs-on: x\n", []coverEdit{{flines: []int{0}, first: 0, repl: "jobs:", want: "x", path: [2]int{1, 0}}}, "changed the shape"},
		{"step reads back otherwise", src, []coverEdit{{flines: []int{4}, first: 4, repl: "          x", want: "z", path: [2]int{1, 0}}}, "read back as planned"},
		{"step without run", "jobs:\n  a:\n    steps:\n      - name: n\n", []coverEdit{{flines: []int{0}, first: 0, repl: "jobs:", want: "x", path: [2]int{1, 0}}}, "read back as planned"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			defer failOnCrash(t)
			if next, why := applyCoverEdits([]byte(c.src), c.es); next != nil || !strings.Contains(why, c.want) {
				t.Errorf("why = %q, want one naming %q (next %q)", why, c.want, next)
			}
		})
	}
}

func TestFixCoverGatesBuildsNoModuleWhenEveryRewriteIsRefused(t *testing.T) {
	covblocksQuery = "latest"
	old := applyCover
	applyCover = func([]byte, []coverEdit) ([]byte, string) { return nil, "refused for the test" }
	t.Cleanup(func() { applyCover = old })
	wf := covWorkflow(covStep("          if [ \"$(go tool cover -func=cover.out | tail -1 | awk '{print $3}')\" != \"100.0%\" ]; then exit 1; fi\n"))
	dir := fixtureRepo(t, wf)
	var calls []call
	var out bytes.Buffer
	changed, pinned, n, err := fixCoverGates(&out, dir, "github.com/o/r", fakeCovGo(&calls))
	if err != nil || len(changed) != 0 || len(pinned) != 0 || n != 0 || len(calls) != 0 {
		t.Errorf("changed %v pinned %v n %d calls %v err %v", changed, pinned, n, calls, err)
	}
	if !strings.Contains(out.String(), "not rewritten: refused for the test") {
		t.Errorf("output %q", out.String())
	}
	if _, serr := os.Lstat(filepath.Join(dir, "tools", "covblocks")); serr == nil {
		t.Error("a module was built for a workflow nothing rewrote")
	}
}

func TestCovblocksModuleRefusesASideDirectoryHoldingALinkedGoSum(t *testing.T) {
	dir := t.TempDir()
	mdir := filepath.Join(dir, "tools", "covblocks")
	writeOrFatal(t, filepath.Join(dir, "elsewhere"), []byte("x\n"), 0o644)
	if err := os.MkdirAll(mdir, 0o755); err != nil {
		t.Fatal(err)
	}
	symlinkOrSkip(t, filepath.Join(dir, "elsewhere"), filepath.Join(mdir, "go.sum"))
	if exists, why, err := covblocksModule(dir); err == nil || exists || why != "" {
		t.Errorf("exists %v why %q err %v, want a refusal error", exists, why, err)
	}
}

func TestCovblocksModuleRefusesAGoModThatDoesNotParse(t *testing.T) {
	defer failOnCrash(t)
	dir := t.TempDir()
	mdir := filepath.Join(dir, "tools", "covblocks")
	writeOrFatal(t, filepath.Join(mdir, "go.mod"), []byte("module x/y\nthis is not a directive (\n"), 0o644)
	exists, why, err := covblocksModule(dir)
	if err != nil || exists || !strings.Contains(why, "does not parse") {
		t.Errorf("exists %v why %q err %v", exists, why, err)
	}
}
