package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Untracked witnesses: security review round 7 of PR #563 at 2e88028.

// r7Writer leaves an executable x.sh that appends V=v9.9.9 to the env file. No
// byte of it names V or GITHUB_ENV.
const r7Writer = `printf '#!/bin/sh\necho \126=v9.9.9 >> "$\107ITHUB_ENV"\n' > x.sh; chmod +x x.sh`

const r7Use = "      - run: go install " + secPkg + "@$V\n"

func r7Block(lines ...string) string {
	return "      - run: |\n          " + strings.Join(lines, "\n          ") + "\n"
}

func r7Head(extraEnv string) string {
	return "name: ci\non: push\nenv:\n  V: v1.0.0\n" + extraEnv + "jobs:\n  a:\n    runs-on: ubuntu-latest\n    steps:\n      - uses: actions/checkout@v7\n"
}

// r7Repo is a git repository with one committed file f.
func r7Repo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "f"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range [][]string{{"init", "-q"}, {"config", "user.email", "a@b"}, {"config", "user.name", "a"}, {"add", "f"}, {"commit", "-qm", "x"}} {
		if b, err := exec.Command("git", append([]string{"-C", dir}, c...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", c, err, b)
		}
	}
	return dir
}

// r7Bash runs script as the runner does and returns the env file's content.
func r7Bash(t *testing.T, dir, script string, env ...string) string {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	file := filepath.Join(t.TempDir(), "set_env")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bash, "--noprofile", "--norc", "-e", "-o", "pipefail", "-c", script)
	cmd.Dir = dir
	cmd.Env = append(append(os.Environ(), "GITHUB_ENV="+file, "V=v1.0.0"), env...)
	b, err := cmd.CombinedOutput()
	t.Logf("bash: err=%v out=%q", err, b)
	got, _ := os.ReadFile(file)
	return string(got)
}

// --- 1. env: configures git or go to run a program in a "pure" step ---------

var r7EnvStep = []string{r7Writer, "echo b >> f", "git diff"}

func TestR7SecEnvMakesAPureStepRunAProgram(t *testing.T) {
	for _, env := range []string{
		"  GIT_EXTERNAL_DIFF: ./x.sh\n",
		"  GIT_CONFIG_COUNT: 1\n  GIT_CONFIG_KEY_0: diff.external\n  GIT_CONFIG_VALUE_0: ./x.sh\n",
		"  GIT_CONFIG_GLOBAL: cfg\n",
		"  HOME: /home/runner/work/r/r/h\n",
		"  XDG_CONFIG_HOME: /home/runner/work/r/r/h\n",
		"  GOFLAGS: -toolexec=/home/runner/work/r/r/x.sh\n",
		"  CC: /home/runner/work/r/r/x.sh\n",
	} {
		t.Run(strings.Fields(env)[0], func(t *testing.T) {
			gets, _, _ := secFix(t, r7Head(env)+r7Block(r7EnvStep...)+r7Use)
			if len(gets) != 0 {
				t.Errorf("pinned %v although env: makes the earlier git/go step run a program", gets)
			}
		})
	}
}

func TestR7SecEnvGitReallyRunsIt(t *testing.T) {
	dir := r7Repo(t)
	got := r7Bash(t, dir, strings.Join(r7EnvStep, "\n"), "GIT_EXTERNAL_DIFF=./x.sh")
	t.Logf("env file: %q", got)
	if !strings.Contains(got, "V=v9.9.9") {
		t.Errorf("bash side not reproduced: %q", got)
	}
}

// --- 2. a copy of .git under a plain name is a git directory ---------------

var r7CopyStep = []string{
	r7Writer,
	"cp -r .git g",
	`printf '[core]\n\tworktree = ..\n[diff]\n\texternal = ./x.sh\n' >> g/config`,
	"echo b >> f",
	"cd g",
	"git diff",
}

func TestR7SecGitDirCopy(t *testing.T) {
	s := strings.Join(r7CopyStep, "\n")
	_, danger := scanScript(s)
	t.Logf("danger=%v runsProgram=%v", danger, runsProgram(s))
	gets, _, _ := secFix(t, r7Head("")+r7Block(r7CopyStep...)+r7Use)
	if len(gets) != 0 {
		t.Errorf("pinned %v although the earlier step makes git run x.sh", gets)
	}
}

func TestR7SecGitDirCopyReallyRunsIt(t *testing.T) {
	dir := r7Repo(t)
	got := r7Bash(t, dir, strings.Join(r7CopyStep, "\n"))
	t.Logf("env file: %q", got)
	if !strings.Contains(got, "V=v9.9.9") {
		t.Errorf("bash side not reproduced: %q", got)
	}
}

// --- 3. a continuation between two parentheses is arithmetic to bash --------

var r7Arith = map[string][]string{
	"command":   {`echo=$(printf '\126=9')`, `(\`, `(echo))`},
	"expansion": {`echo=$(printf '\126=9')`, `: $(\`, `(echo))`},
}

func TestR7SecContinuationArithmetic(t *testing.T) {
	for name, lines := range r7Arith {
		t.Run(name, func(t *testing.T) {
			s := strings.Join(lines, "\n")
			names, danger := scanScript(s)
			t.Logf("safe=%v danger=%v mentionsV=%v", safeScript(s), danger, names["V"])
			use := "go install " + secPkg + "@$V"
			gets, _, _ := secFix(t, r7Head("")+r7Block(append(append([]string{}, lines...), use)...))
			if len(gets) != 0 {
				t.Errorf("pinned %v although the script assigns V in an arithmetic the lexer did not see", gets)
			}
		})
	}
}

func TestR7SecContinuationArithmeticInBash(t *testing.T) {
	for name, lines := range r7Arith {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			s := strings.Join(lines, "\n") + "\nprintf '%s' \"$V\" > out\n"
			r7Bash(t, dir, s)
			got, _ := os.ReadFile(filepath.Join(dir, "out"))
			t.Logf("V at the use site: %q", got)
			if string(got) != "9" {
				t.Errorf("bash side not reproduced: V=%q", got)
			}
		})
	}
}

// --- 4. bounds ---------------------------------------------------------------

func r7Within(t *testing.T, d time.Duration, what string, f func()) {
	t.Helper()
	done := make(chan any, 1)
	go func() {
		defer func() { done <- recover() }()
		f()
	}()
	start := time.Now()
	select {
	case r := <-done:
		t.Logf("%s: %v", what, time.Since(start))
		if r != nil {
			t.Errorf("%s: panic: %v", what, r)
		}
	case <-time.After(d):
		t.Fatalf("%s: not finished after %v", what, d)
	}
}

func r7File(t *testing.T, wf string) string {
	t.Helper()
	f := filepath.Join(t.TempDir(), "ci.yml")
	if err := os.WriteFile(f, []byte(wf), 0o644); err != nil {
		t.Fatal(err)
	}
	return f
}

// An alias fan-out: 9^30 leaves when expanded. The auditor must answer (a
// finding list or a refusal) without walking the expansion.
func TestR7SecAliasBombIsNotExpanded(t *testing.T) {
	var b strings.Builder
	b.WriteString("x-0: &a0 [x, x, x, x, x, x, x, x, x]\n")
	for i := 1; i <= 30; i++ {
		fmt.Fprintf(&b, "x-%d: &a%d [", i, i)
		for k := 0; k < 9; k++ {
			fmt.Fprintf(&b, "*a%d, ", i-1)
		}
		b.WriteString("]\n")
	}
	b.WriteString("on: *a30\npermissions: *a30\nenv: *a30\ndefaults: *a30\njobs:\n  a:\n    runs-on: *a30\n    env: *a30\n    strategy: *a30\n    steps:\n" +
		"      - uses: actions/checkout@v7\n        with: *a30\n      - *a30\n      - run: *a30\n      - env: *a30\n        run: go install " + secPkg + "@$V\n")
	wf := b.String()
	r7Within(t, 20*time.Second, "Audit", func() {
		fs, err := Audit("ci.yml", []byte(wf))
		t.Logf("Audit: %d findings, err=%v", len(fs), err)
	})
	f := r7File(t, wf)
	r7Within(t, 20*time.Second, "findPins", func() {
		pins, _, err := findPins([]string{f})
		t.Logf("findPins: %d pins, err=%v", len(pins), err)
		for _, p := range pins {
			if p.refuse == "" {
				t.Errorf("pin accepted in the bomb: %+v", p)
			}
		}
	})
}

// A file at the size bound made of variable pins, and hostile scripts at the
// bound: the cost must stay near linear.
func TestR7SecCostAtTheBound(t *testing.T) {
	// The cost is counted, not timed: scanSteps counts the bytes each script pass
	// reads and the units of work of the parser, which does not move with the
	// machine's load (a loaded runner measured 14 s for 0.8 s of work). A linear
	// scan does 4x the work for 4x the input; 4.5x leaves room for the constant
	// parts and nothing for a quadratic one.
	linear := func(name string, run func(div int) (work int64)) {
		small, full := run(4), run(1)
		t.Logf("%s: work %d at N, %d at 4N (x%.2f)", name, small, full, float64(full)/float64(small))
		if small == 0 {
			t.Errorf("%s: no work counted at N: the test measures nothing", name)
		} else if float64(full) > 4.5*float64(small) {
			t.Errorf("%s: work grows x%.2f for 4x the input", name, float64(full)/float64(small))
		}
	}
	line := "go install " + secPkg + "@$V"
	linear("findPins on variable pins", func(div int) int64 {
		n := (maxWorkflowBytes/div - 400) / (len(line) + 11)
		lines := make([]string, n)
		for i := range lines {
			lines[i] = line
		}
		f := r7File(t, r7Head("")+r7Block(lines...))
		before := scanSteps.Load()
		pins, _, err := findPins([]string{f})
		if err != nil || len(pins) != n {
			t.Errorf("findPins: %d pins of %d, err=%v", len(pins), n, err)
		}
		return scanSteps.Load() - before
	})
	lit := "go install " + secPkg + "@v1.0.0"
	linear("findPins on literal pins", func(div int) int64 {
		n := (maxWorkflowBytes/div - 400) / (len(lit) + 11)
		lines := make([]string, n)
		for i := range lines {
			lines[i] = lit
		}
		f := r7File(t, r7Head("")+r7Block(lines...))
		before := scanSteps.Load()
		pins, _, err := findPins([]string{f})
		if err != nil || len(pins) != n {
			t.Errorf("findPins: %d pins of %d, err=%v", len(pins), n, err)
		}
		return scanSteps.Load() - before
	})
	for name, gen := range map[string]func(n int) string{
		"parens":     func(n int) string { return strings.Repeat("(", n) },
		"subst":      func(n int) string { return strings.Repeat("$(", n/2) },
		"backticks":  func(n int) string { return strings.Repeat("`a` ", n/4) },
		"braces":     func(n int) string { return strings.Repeat("${a} ", n/5) },
		"openbrace":  func(n int) string { return strings.Repeat("${a ", n/4) },
		"quotes":     func(n int) string { return strings.Repeat(`"$(echo "$(echo "a")")" `, n/24) },
		"procsubst":  func(n int) string { return strings.Repeat("cat <(cat <(cat <(cat <(echo))))\n", n/33) },
		"redirs":     func(n int) string { return strings.Repeat("echo 2>&1 >a <b\n", n/16) },
		"semicolons": func(n int) string { return strings.Repeat(";", n) },
		"tar":        func(n int) string { return "tar " + strings.Repeat("x ", n/2) },
	} {
		linear("scanScript "+name, func(div int) int64 {
			s := gen(maxWorkflowBytes / div)
			before := scanSteps.Load()
			scanScript(s)
			runsProgram(s)
			return scanSteps.Load() - before
		})
	}
}

// Shapes a hostile file can take: none may panic.
func TestR7SecOddShapesDoNotPanic(t *testing.T) {
	for i, wf := range []string{
		"", "---\n", "~\n", "[]\n", "a\n", "jobs: []\n", "jobs:\n  a: []\n", "jobs:\n  a:\n    steps: {}\n",
		"jobs:\n  a:\n    steps: [~, [], a, {run: ~}, {run: []}, {run: {}}, {uses: []}, {env: [], run: x}]\n",
		"jobs:\n  a:\n    steps:\n      - run: go install " + secPkg + "@$V\n        env: ~\n",
		"env: []\njobs:\n  a:\n    env: x\n    defaults: []\n    steps:\n      - run: go install " + secPkg + "@$V\n        shell: []\n",
		"defaults:\n  run: []\njobs:\n  a:\n    defaults:\n      run:\n        shell: {}\n    steps:\n      - run: go install " + secPkg + "@$V\n",
		"jobs: &j\n  a: &a\n    steps: &s\n      - &st\n        run: &r go install " + secPkg + "@$V\n      - *st\n  b: *a\n",
		"env:\n  V: !!binary djEuMC4w\njobs:\n  a:\n    steps:\n      - run: go install " + secPkg + "@$V\n",
		"env:\n  ? [V]\n  : v1.0.0\n  V: v1.0.0\njobs:\n  a:\n    steps:\n      - uses: actions/checkout@v7\n      - run: go install " + secPkg + "@$V\n",
		"jobs:\n  a:\n    steps:\n      - run: \"go install " + secPkg + "@$V \\\n          x\"\n",
		"jobs:\n  a:\n    steps:\n      - run: >-\n          go install\n\n          " + secPkg + "@$V\n",
	} {
		r7Within(t, 10*time.Second, fmt.Sprintf("shape %d", i), func() {
			_, aerr := Audit("ci.yml", []byte(wf))
			_, _, perr := findPins([]string{r7File(t, wf)})
			t.Logf("shape %d: audit err=%v pins err=%v", i, aerr, perr)
		})
	}
}
