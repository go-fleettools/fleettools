//go:build !windows

package main

// Local reviewer witnesses, opus round 3 of #564. Not pushed.

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func r3write(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "b.json")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// Every spelling encoding/json folds onto a field must be a duplicate; a
// spelling it does NOT fold (underscore dropped) must stay an unknown field.
func TestR3FoldedDuplicates(t *testing.T) {
	for _, s := range []string{
		`{"total_allocs":1,"TOTAL_ALLOCS":2,"packages":{}}`,
		`{"total_allocs":1,"total_allocſ":2,"packages":{}}`,
		`{"packages":{},"pacKages":{"a":1},"total_allocs":1}`,
		`{"packages":{},"pacKAGES":{"a":1},"total_allocs":1}`,
	} {
		_, err := readBaseline(r3write(t, s))
		if err == nil || !strings.Contains(err.Error(), "duplicate") {
			t.Errorf("%s: want a duplicate refusal, got %v", s, err)
		}
	}
	// What the decoder does with a lone folded spelling: it must land in the field.
	b, err := readBaseline(r3write(t, `{"TOTAL_ALLOCſ":7,"pacKages":{"a":1}}`))
	if err != nil || b.TotalAllocs != 7 || b.Packages["a"] != 1 {
		t.Errorf("lone folded spellings: %+v %v", b, err)
	}
	// v1 semantics: an underscore is significant, so this is an unknown field.
	if _, err := readBaseline(r3write(t, `{"totalallocs":5,"packages":{}}`)); err == nil {
		t.Errorf("totalallocs accepted: decoder folds underscores, foldKey does not")
	}
}

func TestR3DenyEdges(t *testing.T) {
	for _, p := range []string{"...", "a/.../b", "github.com/spf13/cobra...", "./...", "../...", "a/../b"} {
		if _, err := parseDeny(p); err == nil {
			t.Errorf("parseDeny(%q) accepted", p)
		}
	}
	for _, p := range []string{"regexp/...", "github.com/spf13/cobra/...", "a.b/c", " regexp "} {
		if _, err := parseDeny(p); err != nil {
			t.Errorf("parseDeny(%q) refused: %v", p, err)
		}
	}
}

func TestR3GoListStderrQuoted(t *testing.T) {
	_, err := goList(context.Background(), "../..", "example.invalid/no\x1bpe")
	if err == nil {
		t.Fatal("no error")
	}
	if strings.ContainsRune(err.Error(), 0x1b) {
		t.Errorf("raw ESC relayed: %q", err.Error())
	}
	t.Logf("%v", err)
}

// The documented CI step, both lines, from the repository root.
func TestR3DocumentedStepEndToEnd(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "replystamp")
	if out, err := exec.Command("go", "build", "-o", bin, "../replystamp").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	base := filepath.Join(dir, "initcost.json")
	run := func(args ...string) (string, error) {
		var out bytes.Buffer
		c := RootCmd()
		c.SetArgs(args)
		c.SetOut(&out)
		c.SetErr(&out)
		err := c.Execute()
		return out.String(), err
	}
	if out, err := run("check", "--baseline", base, "--write-baseline", bin, "--", "--help"); err != nil {
		t.Fatalf("write-baseline: %v\n%s", err, out)
	}
	// Contract accepted in
	// https://github.com/go-fleettools/fleettools/pull/564#issuecomment-7631496140:
	// the lines are the documented ones, read from longHelp (--deny
	// html/template), not a hard-coded regexp, which replystamp itself imports.
	_, ex, ok := strings.Cut(longHelp, "Example")
	if !ok {
		t.Fatal("no example in longHelp")
	}
	ex, _, _ = strings.Cut(ex, "The measured binary")
	ex = strings.ReplaceAll(ex, "\\\n", " ")
	ran := 0
	for _, line := range strings.Split(ex, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 || f[0] != "initcost" {
			continue
		}
		for i := range f {
			switch f[i] {
			case "./replystamp":
				f[i] = bin
			case "cmd/replystamp/initcost.json":
				f[i] = base
			}
		}
		args := append([]string{}, f[1:]...)
		for i, a := range args {
			if a == "--pkg" {
				args = append(args[:i+2:i+2], append([]string{"--dir", "../.."}, args[i+2:]...)...)
				break
			}
		}
		out, err := run(args...)
		if err != nil {
			t.Errorf("documented line %q refused: %v\n%s", line, err, out)
		}
		ran++
	}
	if ran != 2 {
		t.Errorf("ran %d documented lines, want 2", ran)
	}
	readme, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(readme), "--deny html/template") || strings.Contains(string(readme), "--deny regexp") {
		t.Errorf("README example is not the html/template one")
	}
	// The edited test would still pass if the help went back to no arguments:
	// show that the no-argument form is refused.
	if _, err := run("check", "--baseline", base, "--write-baseline", "--rounds", "1", bin); err == nil {
		t.Errorf("no-argument replystamp was accepted")
	}
}

// Same binary, unchanged: how often does `check` refuse it against a baseline
// it wrote itself a moment earlier?
func TestR3SameBinaryFlakes(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "replystamp")
	if out, err := exec.Command("go", "build", "-o", bin, "../replystamp").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	base := filepath.Join(dir, "initcost.json")
	run := func(args ...string) (string, error) {
		var out bytes.Buffer
		c := RootCmd()
		c.SetArgs(args)
		c.SetOut(&out)
		c.SetErr(&out)
		err := c.Execute()
		return out.String(), err
	}
	if out, err := run("check", "--baseline", base, "--write-baseline", bin, "--", "--help"); err != nil {
		t.Fatalf("write-baseline: %v\n%s", err, out)
	}
	refused := 0
	const n = 20
	for i := 0; i < n; i++ {
		out, err := run("check", "--baseline", base, bin, "--", "--help")
		if err != nil {
			refused++
			for _, l := range strings.Split(out, "\n") {
				if strings.HasPrefix(l, "REFUSED") {
					t.Logf("run %d: %s", i, l)
				}
			}
		}
	}
	t.Logf("refused %d of %d checks of the unchanged binary", refused, n)
	if refused > 0 {
		t.Errorf("unchanged binary refused %d/%d times", refused, n)
	}
}

// A binary that exits 0 but leaves a child holding stderr: what is said, and
// does the child survive?
func TestR3DaemonChildAfterCleanExit(t *testing.T) {
	bin := script(t, `echo "`+fooLine+`" >&2
sleep 30 &
exit 0`)
	start := time.Now()
	_, err := once(context.Background(), bin, nil, 10*time.Second)
	t.Logf("after %v: err=%v", time.Since(start), err)
	out, _ := exec.Command("pgrep", "-f", "sleep 30").CombinedOutput()
	t.Logf("pgrep sleep 30: %q", out)
	if err != nil && strings.Contains(err.Error(), "cannot start") {
		t.Errorf("a binary that started and exited 0 is reported as 'cannot start': %v", err)
	}
}
