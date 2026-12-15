package main

import (
	"strings"
	"testing"
	"time"
)

// Review of go-fleettools/fleettools#593 at 1c6a26c, findings 1-6. Each refusal
// case below was rewritten (the check deleted) before the fix.
func TestFixCoverGateReview593cRefusals(t *testing.T) {
	step := func(s string) string { return "          " + s + "\n" }
	cases := []struct{ name, body, reason string }{
		{"A unquoted exit word in an echo", step("if [ " + pctExpr + " != \"100.0%\" ]; then echo ::warning::coverage low, CI will exit 1 later; fi"), "only warns"},
		{"B elif independent check", step("if [ "+pctExpr+" != \"100.0%\" ]; then exit 1") + step("elif grep -q FAIL test.log; then exit 1") + step("fi"), "independent check"},
		{"C same-line independent check", step("[ " + pctExpr + " = \"100.0%\" ] || exit 1; grep -q PASS results.txt || exit 1"), "independent check"},
		{"D && independent check", step("[ " + pctExpr + " = \"100.0%\" ] && [ -f build/ok ] || exit 1"), "independent check or a bypass"},
		{"E file bypass", step("[ " + pctExpr + " = \"100.0%\" ] || [ -f .allow-low-coverage ] || exit 1"), "independent check or a bypass"},
		{"F &> redirect", step("t="+pctExpr) + step("if [ \"$t\" != \"100.0%\" ]; then echo \"low $t\" &>cov.txt; exit 1; fi"), "written to"},
		{"G gawk -i inplace", step("t="+pctExpr) + step("if [ \"$t\" != \"100.0%\" ]; then exit 1; else gawk -i inplace '{sub(/x/, \"y\")}' README.md; fi"), "awk -i"},
		{"H sed W", step("go tool cover -func=cover.out | sed -n '/total/W out.txt' | tail -1") + goodGate, "sed command writes"},
		{"I sed s///e", step("go tool cover -func=cover.out | sed -n 's/^total.*/touch pwned/e' | tail -1") + goodGate, "sed command writes"},
		{"J awk print to a variable pipe", step("go tool cover -func=cover.out | awk 'BEGIN{c=\"sh\"} /total/{print \"touch x\" | c; if ($3+0<100) exit 1}'"), "awk program writes"},
		{"K && exit 0 advisory", step("[ "+pctExpr+" = \"100.0%\" ] && exit 0") + step("echo after"), "only warns"},
		{"N $'..' does not end at an escaped quote", step("if [ " + pctExpr + " != \"100.0%\" ]; then echo $'don\\'t exit 1 now'; fi"), "only warns"},
		{"awk program not a single-quoted word", step("go tool cover -func=cover.out | awk \"/total/{if (\\$3+0<100) exit 1}\""), "single-quoted word"},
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

// Harmless programs stay rewritten: an awk field $NF is not a shell variable, a
// print to stderr writes no file, an awk before a head is a filter in a pipe.
func TestFixCoverGateReview593cStillRewrites(t *testing.T) {
	step := func(s string) string { return "          " + s + "\n" }
	cases := []struct{ name, body string }{
		{"L awk $NF", step("go tool cover -func=cover.out | grep total | awk '{if ($NF+0 < 100) exit 1}'")},
		{"M print to stderr", step("go tool cover -func=cover.out | awk '/total/{if ($3+0<100){print \"low\" > \"/dev/stderr\"; exit 1}}'")},
		{"O awk pipe then head", step("go tool cover -func=cover.out | awk '/total/{if ($3+0<100) exit 1; print}' | head -1")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, out, got := fixCov593(t, covWorkflow(covStep(c.body)))
			if strings.Contains(out, "not rewritten") || !strings.Contains(got, "covblocks") {
				t.Errorf("a harmless gate was refused:\n%s\n%s", out, got)
			}
		})
	}
}

// Finding 6: a script of backslash-continued lines cost four times as much each
// time it doubled.
func TestPlanGateCostIsLinearOnContinuedLines(t *testing.T) {
	time1 := func(n int) time.Duration {
		var b strings.Builder
		b.WriteString("go test -coverprofile=cover.out ./...\n")
		b.WriteString("[ \"$(go tool cover -func=cover.out | tail -1 | awk '{print $3}')\" = \"100.0%\" ] || exit 1\n")
		for i := 0; i < n; i++ {
			b.WriteString("echo aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa \\\n")
		}
		b.WriteString("echo end\n")
		s := b.String()
		start := time.Now()
		planGate(s, coverTotalLines(s), "")
		return time.Since(start)
	}
	if d := time1(32000); d > 1500*time.Millisecond {
		t.Errorf("32000 continued lines took %v; it must be linear", d)
	}
}

func TestSegmentsAndScanners(t *testing.T) {
	// a quote opened by $' closes at the first unescaped quote
	if got := skeleton(`echo $'a\'b' exit 1`); strings.Contains(got, "'") || !strings.Contains(got, "exit 1") {
		t.Errorf("skeleton = %q", got)
	}
	for _, flag := range []string{"-f", "-l", "--load", "--include", "-i"} {
		if why := sideEffect(rawSegments("awk " + flag + " x '{print}'")); why == "" {
			t.Errorf("awk %s was not refused", flag)
		}
	}
	if why := sideEffect(rawSegments("awk -F: -v a=1 '{print $1}'")); why != "" {
		t.Errorf("a plain awk was refused: %s", why)
	}
	if got := refNames(`awk '{print $NF}' "$x"`); len(got) != 1 || got[0] != "x" {
		t.Errorf("refNames = %v, want [x]", got)
	}
	if got := awkPrograms(`awk -F'[ ]' '{print $1}'`); len(got) != 1 || got[0] != "{print $1}" {
		t.Errorf("awkPrograms = %q", got)
	}
	if got := awkPrograms(`awk $'{print \'x\'}'`); len(got) != 0 && got[0] == "{print \\" {
		t.Errorf("awkPrograms cut a $'...' at its escaped quote: %q", got)
	}
}
