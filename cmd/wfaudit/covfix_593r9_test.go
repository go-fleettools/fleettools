package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The round-9 review: an awk exit counts only where its status is the step's
// (H1), and only when the awk reads the total line itself (H2). Each case is run
// under `bash -e`, GitHub's default shell, on a table whose total is 85.0%: a
// gate that exits 0 there is no gate, and --fix must refuse it.

const (
	gate593 = `go tool cover -func=cover.out | awk '/^total:/{ if ($3+0 < 100) exit 1 }'`
	feed593 = `go tool cover -func=cover.out`
)

func table593(t *testing.T) string {
	t.Helper()
	var b strings.Builder
	b.WriteString("pkg/a.go:1:\tf0\t100.0%\n")
	for i := 1; i <= 120; i++ {
		fmt.Fprintf(&b, "pkg/a.go:%d:\tf%d\t50.0%%\n", i+1, i)
	}
	b.WriteString("total:\t\t(statements)\t85.0%\n")
	p := filepath.Join(t.TempDir(), "table.txt")
	if err := os.WriteFile(p, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// bashE runs body under bash -e with the cover table in place of go tool cover.
func bashE(t *testing.T, table, body string) int {
	t.Helper()
	script := strings.ReplaceAll(body, "go tool cover -func=cover.out", "cat "+table)
	err := exec.Command("bash", "--noprofile", "--norc", "-e", "-c", script).Run()
	if err == nil {
		return 0
	}
	if ee, ok := err.(*exec.ExitError); ok {
		return ee.ExitCode()
	}
	t.Fatal(err)
	return -1
}

func indent593(body string) string {
	var b strings.Builder
	for _, l := range strings.Split(body, "\n") {
		b.WriteString("          " + l + "\n")
	}
	return b.String()
}

func TestGateStepShape593r9(t *testing.T) {
	table := table593(t)
	// the control: the plain gate fails the step at 85% and is rewritten
	if bashE(t, table, gate593) == 0 {
		t.Fatal("the control gate exits 0 at 85%")
	}
	for _, ok := range []string{
		gate593,
		`go tool cover -func=cover.out | grep '^total:' | awk '{ if ($3+0 < 100) exit 1 }'`,
		`go tool cover -func=cover.out | grep total: | awk '{ if ($3+0 < 100) exit 1 }'`,
		`go tool cover -func=cover.out | tail -1 | awk '{ if ($3+0 < 100) exit 1 }'`,
	} {
		wf := covWorkflow(covStep("          go test -coverprofile=cover.out ./...\n" + indent593(ok)))
		if _, out, _ := fixCov593(t, wf); strings.Contains(out, "not rewritten") {
			t.Errorf("a sound gate was refused:\n%s\n%s", ok, out)
		}
		if bashE(t, table, ok) == 0 {
			t.Errorf("a sound gate exits 0 at 85%%: %s", ok)
		}
	}
	awkTail := `awk '/^total:/{ if ($3+0 < 100) exit 1 }'`
	for _, c := range []struct{ name, body string }{
		{"H1 command substitution", `echo "$(` + gate593 + `)"`},
		{"H1 if condition", "if " + gate593 + "; then\n  echo ok\nfi"},
		{"H1 negation", "! " + gate593},
		{"H1 && list then a line", gate593 + " && echo ok\necho done"},
		{"H1 || exit 0", gate593 + " || exit 0"},
		{"H2 grep -q", feed593 + " | grep -q total | " + awkTail},
		{"H2 grep -v", feed593 + " | grep -v total | " + awkTail},
		{"H2 head -1", feed593 + ` | head -1 | awk '{ if ($3+0 < 100) exit 1 }'`},
		{"H2 grep -c", feed593 + ` | grep -c . | awk '{ if ($1+0 < 100) exit 1 }'`},
		{"H2 sed rewrite", feed593 + ` | sed 's/[0-9.]*%/100.0%/' | ` + awkTail},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := bashE(t, table, c.body); got != 0 {
				t.Fatalf("the gate fails the step (exit %d): the case is not a hole", got)
			}
			wf := covWorkflow(covStep("          go test -coverprofile=cover.out ./...\n" + indent593(c.body)))
			_, out, got := fixCov593(t, wf)
			if !strings.Contains(out, "not rewritten") || got != wf {
				t.Errorf("accepted or changed:\n%s\n%s", out, got)
			}
		})
	}
}

// An awk with no command before it reads no pipe: refused, never an index of an
// empty pipeline.
func TestGateWholeStepNoFeed593r9(t *testing.T) {
	guardCase(t, "awk alone", func() any {
		return strings.Contains(gateWholeStep(rawSegments(`awk '{ exit 1 }'`)), "it reads no go tool cover -func pipe")
	}, true)
}

// gateWholeStep, one shape at a time, without the rest of the check.
func TestGateWholeStepShapes593r9(t *testing.T) {
	for _, c := range []struct {
		name, script, want string
	}{
		{"no awk exit", "go test ./...\ntest 1 = 1", ""},
		{"plain", gate593, ""},
		{"trailing newline", gate593 + "\n", ""},
		{"after a test run", "go test ./...\n" + gate593, ""},
		{"-func FILE", `go tool cover -func cover.out | awk '{ exit 1 }'`, ""},
		{"tail -n 1", `go tool cover -func=c.out | tail -n 1 | awk '{ exit 1 }'`, ""},
		{"double-quoted grep", `go tool cover -func=c.out | grep "^total:" | awk '{ exit 1 }'`, ""},
		{"awk alone", `awk '{ exit 1 }' c.out`, "fed by exactly go tool cover"},
		{"two filters", feed593 + ` | grep total: | tail -1 | awk '{ exit 1 }'`, "more than one filter"},
		{"other feed", `cat c.out | awk '{ exit 1 }'`, "not fed by go tool cover -func=FILE"},
		{"cover extra word", `go tool cover -func=c.out -x | awk '{ exit 1 }'`, "not fed by go tool cover -func=FILE"},
		{"filter hides", feed593 + ` | head -1 | awk '{ exit 1 }'`, "may hide the total line"},
		{"background", gate593 + " &", "followed by another command"},
		{"in a group", "{ " + gate593 + "; }", "followed by another command"},
		{"after &&", "go test ./... && " + gate593, "listed with && or ||"},
		{"after ||", "go test ./... || " + gate593, "listed with && or ||"},
		{"pipeline negated", "! " + feed593 + ` | awk '{ exit 1 }'`, "conditional or negated"},
		{"if on the pipeline", "if " + feed593 + ` | awk '{ exit 1 }'; then true; fi`, "followed by another command"},
		{"nested", `x="$(` + gate593 + `)"`, "followed by another command"},
		{"another command after", gate593 + "\necho done", "followed by another command"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := gateWholeStep(rawSegments(c.script))
			if c.want == "" {
				if got != "" {
					t.Errorf("refused: %s", got)
				}
				return
			}
			if !strings.Contains(got, c.want) {
				t.Errorf("got %q, want it to contain %q", got, c.want)
			}
		})
	}
}
