package main

import (
	"bytes"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Review of go-fleettools/fleettools#593 at cc04c9a, findings 1-5.

const pctExpr = "\"$(go tool cover -func=cover.out | tail -1 | awk '{print $3}')\""

// Finding 1: planGate took 6 min 7 s on 1000 lines (a regexp per variable per
// scan, inside a loop that rescans until nothing is added).
func TestPlanGateIsLinearOnAThousandLineChain(t *testing.T) {
	const n = 1000
	var b strings.Builder
	b.WriteString("go test -coverprofile=cover.out ./...\n")
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, "v%d=$(echo \"$v%d\" | grep total)\n", i, i+1)
	}
	fmt.Fprintf(&b, "v%d=$(go tool cover -func=cover.out)\n", n)
	b.WriteString("[ \"$v0\" = \"100.0%\" ] || exit 1\n")
	script := b.String()
	start := time.Now()
	plan, why := planGate(script, coverTotalLines(script), "")
	d := time.Since(start)
	if why != "" || len(plan.lines) < n {
		t.Fatalf("the chain was not followed (%d lines in the gate): %q", len(plan.lines), why)
	}
	if d > 3*time.Second {
		t.Errorf("planGate on %d lines took %v; it must be near-linear", n, d)
	}
}

func fixCov593(t *testing.T, wf string) (string, string, string) {
	t.Helper()
	covblocksQuery = "latest"
	dir := fixtureRepo(t, wf)
	var out bytes.Buffer
	if _, _, err := fixRepo(&out, dir, "github.com/o/r", fakeCovGo(new([]call))); err != nil {
		t.Fatal(err)
	}
	return dir, out.String(), readFile(t, filepath.Join(dir, ".github", "workflows", "ci.yml"))
}

// Findings 2, 3 and 4: each is a refusal that leaves the file unchanged.
func TestFixCoverGateReview593Refusals(t *testing.T) {
	cases := []struct{ name, body, reason string }{
		{"exit 1 in a single-quoted message", "          if [ " + pctExpr + " != \"100.0%\" ]; then echo '::warning::coverage low (CI will exit 1 later)'; fi\n", "only warns"},
		{"exit 1 in a double-quoted message", "          if [ " + pctExpr + " != \"100.0%\" ]; then echo \"::warning::coverage low (CI will exit 1 later)\"; fi\n", "only warns"},
		{"|| echo 'exit' single", "          test " + pctExpr + " = \"100.0%\" || echo 'exit 1'\n", "only warns"},
		{"|| echo \"exit\" double", "          test " + pctExpr + " = \"100.0%\" || echo \"exit 1\"\n", "only warns"},
		{"|| echo beside a real exit", "          test " + pctExpr + " = \"100.0%\" || echo low\n          if [ " + pctExpr + " != \"100.0%\" ]; then exit 1; fi\n", "swallowed"},
		{"sed -i in the success branch", "          if [ " + pctExpr + " != \"100.0%\" ]; then exit 1; else sed -i 's/unknown/100/' docs/coverage.txt; fi\n", "sed -i edits a file"},
		{"awk writes a file", "          go tool cover -func=cover.out | tail -1 | awk '{print $3 > \"coverage.txt\"; if ($3+0 < 100) exit 1}'\n", "awk program writes"},
		{"ALLOW_LOW_COVERAGE bypass", "          [ " + pctExpr + " = \"100.0%\" ] || [ -n \"$ALLOW_LOW_COVERAGE\" ] || exit 1\n", "$ALLOW_LOW_COVERAGE"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			wf := covWorkflow(covStep(c.body))
			_, out, got := fixCov593(t, wf)
			if !strings.Contains(out, "not rewritten: ") || !strings.Contains(out, c.reason) {
				t.Errorf("output lacks a refusal naming %q:\n%s", c.reason, out)
			}
			if got != wf {
				t.Errorf("a refused gate changed the file:\n%s", got)
			}
		})
	}
}

// A real exit outside quotes still counts.
func TestFixCoverGateReview593RealExitStillRewrites(t *testing.T) {
	body := "          if [ " + pctExpr + " != \"100.0%\" ]; then echo 'low'; exit 1; fi\n"
	_, out, got := fixCov593(t, covWorkflow(covStep(body)))
	if strings.Contains(out, "not rewritten") || !strings.Contains(got, "covblocks") {
		t.Errorf("a real exit was refused:\n%s\n%s", out, got)
	}
}

// Finding 5: a kept `go tool cover -func | tail -1` table line must not make a
// second run report or change anything.
func TestFixCoverGateIsIdempotentWithAKeptTableLine(t *testing.T) {
	body := "          go tool cover -func=cover.out | tail -1\n" + goodGate
	dir, out, once := fixCov593(t, covWorkflow(covStep(body)))
	if strings.Contains(out, "not rewritten") || !strings.Contains(once, "covblocks") || !strings.Contains(once, "cover.out | tail -1") {
		t.Fatalf("first run:\n%s\n%s", out, once)
	}
	var out2 bytes.Buffer
	changed, pinned, err := fixRepo(&out2, dir, "github.com/o/r", fakeCovGo(new([]call)))
	if err != nil {
		t.Fatal(err)
	}
	twice := readFile(t, filepath.Join(dir, ".github", "workflows", "ci.yml"))
	if twice != once || len(changed) != 0 || len(pinned) != 0 || strings.Contains(out2.String(), "not rewritten") {
		t.Errorf("second run changed %v pinned %v:\n%s\n%s", changed, pinned, out2.String(), twice)
	}
}

func TestAwkProgramsReadsOnlyTheProgramOfAnUnquotedAwk(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"awk '{exit 1}'", []string{"{exit 1}"}},
		{"awk -v p='x' 'BEGIN{exit 1}'", []string{"BEGIN{exit 1}"}},
		{"echo 'awk exit 1'", nil},
		{"echo \"awk 'exit 1'\"", nil},
		{"awk '{exit 1}' | sed 's/a/b/'", []string{"{exit 1}"}},
		{"awk '{exit 1", nil},
		{"awk '{a}' ; awk '{b", []string{"{a}"}},
	}
	for _, c := range cases {
		got, crashed := func() (g []string, crashed any) {
			defer func() { crashed = recover() }()
			return awkPrograms(c.in), nil
		}()
		if crashed != nil {
			t.Errorf("awkPrograms(%q) panicked on an unterminated quote: %v", c.in, crashed)
		} else if strings.Join(got, "|") != strings.Join(c.want, "|") {
			t.Errorf("awkPrograms(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestFixCoverGateRefusesASedThatWritesAFile(t *testing.T) {
	for _, sed := range []string{
		"sed -n '/total/w out.txt'",
		"sed 's/x/y/w out.txt'",
	} {
		body := "          go tool cover -func=cover.out | " + sed + " | tail -1\n          test \"$(go tool cover -func=cover.out | tail -1 | awk '{print $3}')\" = \"100.0%\" || exit 1\n"
		wf := covWorkflow(covStep(body))
		_, out, got := fixCov593(t, wf)
		if got != wf || !strings.Contains(out, "a sed command writes or runs something") {
			t.Errorf("%s: output %q, changed %v", sed, out, got != wf)
		}
	}
}
