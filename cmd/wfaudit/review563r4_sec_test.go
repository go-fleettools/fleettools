package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Round 4 security review of #563 (head 98ad518). Not pushed.

func r4Pins(t *testing.T, wf string) []pin {
	t.Helper()
	f := filepath.Join(t.TempDir(), "ci.yml")
	if err := os.WriteFile(f, []byte(wf), 0o644); err != nil {
		t.Fatal(err)
	}
	pins, _, err := findPins([]string{f})
	if err != nil {
		t.Fatal(err)
	}
	if len(pins) == 0 {
		t.Fatal("fixture: no pin found")
	}
	return pins
}

// One line of assigning-command words: every word restarts a walk to the end
// of the line, so the scan is quadratic in the line length and the 1 MiB bound
// does not contain it.
func TestR4SecDynamicTargetCostIsNotQuadratic(t *testing.T) {
	// The work is counted (scanSteps), not timed: a count does not move with
	// the machine's load.
	cost := func(n int) int64 {
		before := scanSteps.Load()
		scanScript(strings.Repeat("read ", n))
		return scanSteps.Load() - before
	}
	a, b, c := cost(2000), cost(4000), cost(8000)
	if a == 0 {
		t.Fatal("scanSteps counted nothing: the test measures no work")
	}
	t.Logf("2000 words %d steps, 4000 words %d, 8000 words %d (1 MiB holds 209715)", a, b, c)
	if float64(c) > 3*float64(b) || float64(b) > 3*float64(a) {
		t.Errorf("cost grows faster than the input: x%.1f then x%.1f for 2x the words", float64(b)/float64(a), float64(c)/float64(b))
	}
}

// An earlier step that runs a program can write GITHUB_ENV without the word
// appearing in the workflow: the env: value is no longer what the step reads.
func TestR4SecEarlierProgramCanWriteTheEnvFile(t *testing.T) {
	for name, earlier := range map[string]string{
		"repo script": "./ci/versions.sh",
		"make":        "make versions",
		"go run":      "go run ./internal/ci/setenv",
	} {
		t.Run(name, func(t *testing.T) {
			pins := r4Pins(t, "on: push\nenv:\n  GOVER: v1.0.0\njobs:\n  a:\n    runs-on: ubuntu-latest\n    steps:\n      - uses: actions/checkout@v7\n      - run: "+earlier+"\n      - run: go install example.com/x/cmd/tool@$GOVER\n")
			for _, p := range pins {
				if p.refuse == "" {
					t.Errorf("pinned %s@%s although `%s` ran before and can write $GITHUB_ENV", p.pkg, p.ver, earlier)
				}
			}
		})
	}
}

// Names the scan never sees as one word, set without an assigning builtin that
// dynamicTarget reads.
func TestR4SecNameNeverWrittenAsOneWord(t *testing.T) {
	for name, script := range map[string]string{
		"continuation inside the name": "GO\\\nVER=v9.9.9\ngo install example.com/x/cmd/tool@$GOVER\n",
		"nameref":                      "k=GO\ndeclare -n r=\"${k}VER\"\nr=v9.9.9\ngo install example.com/x/cmd/tool@$GOVER\n",
	} {
		t.Run(name, func(t *testing.T) {
			wf := "on: push\nenv:\n  GOVER: v1.0.0\njobs:\n  a:\n    runs-on: ubuntu-latest\n    steps:\n      - uses: actions/checkout@v7\n      - run: |\n"
			for _, l := range strings.Split(strings.TrimRight(script, "\n"), "\n") {
				wf += "          " + l + "\n"
			}
			for _, p := range r4Pins(t, wf) {
				if p.refuse == "" {
					t.Errorf("pinned %s@%s, bash runs v9.9.9", p.pkg, p.ver)
				}
			}
		})
	}
}

// defaults: given as an alias hides its shell from the job scan.
func TestR4SecAliasedDefaultsHideTheShell(t *testing.T) {
	wf := "on: push\nx-d: &d\n  run:\n    shell: bash -c '. ./versions.env; . {0}'\nenv:\n  GOVER: v1.0.0\njobs:\n  a:\n    runs-on: ubuntu-latest\n    defaults: *d\n    steps:\n      - uses: actions/checkout@v7\n      - run: go install example.com/x/cmd/tool@$GOVER\n"
	for _, p := range r4Pins(t, wf) {
		if p.refuse == "" {
			t.Errorf("pinned %s@%s under a custom shell that sources a file", p.pkg, p.ver)
		}
	}
}

// tools/<name> as a link to a place INSIDE the repository passes insideRepo:
// the go commands then run on the root module.
func TestR4SecSideModuleLinkedToTheRepoRoot(t *testing.T) {
	dir := t.TempDir()
	wfd := filepath.Join(dir, ".github", "workflows")
	if err := os.MkdirAll(wfd, 0o755); err != nil {
		t.Fatal(err)
	}
	wf := "on: push\njobs:\n  a:\n    runs-on: ubuntu-latest\n    steps:\n      - uses: actions/checkout@v7\n      - run: go install example.com/x/cmd/tool@v1.0.0\n"
	if err := os.WriteFile(filepath.Join(wfd, "ci.yml"), []byte(wf), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/root\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "tools"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("..", filepath.Join(dir, "tools", "tool")); err != nil {
		t.Fatal(err)
	}
	root, _ := filepath.EvalSymlinks(dir)
	var out strings.Builder
	_, _, err := fixRepo(&out, dir, "example.com/root", func(d string, args ...string) error {
		if real, _ := filepath.EvalSymlinks(d); real == root {
			t.Errorf("go %s ran on the ROOT module (%s)", strings.Join(args, " "), d)
		}
		return nil
	})
	t.Logf("err=%v\n%s", err, out.String())
}
