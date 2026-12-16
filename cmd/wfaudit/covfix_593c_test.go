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
		{"P a variable read but never set", step("t="+pctExpr) + step("[ \"$t\" = \"100.0%\" ] || [ \"$t\" = \"$WANT\" ] || exit 1"), "which it does not set"},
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
	// Absolute times move with the runner (-race, a loaded host), so the
	// SHAPE is asserted: 4x the lines costs about 4x when linear and about
	// 16x when quadratic. The best of three runs of each size is compared.
	best := func(n int) time.Duration {
		m := time1(n)
		for i := 0; i < 2; i++ {
			if d := time1(n); d < m {
				m = d
			}
		}
		return m
	}
	small := best(8000)
	// a quadratic planGate would otherwise run into go test's 10-minute
	// timeout: the large runs get a cap relative to the small one (three
	// linear runs cost about 12x small; a quadratic one costs about 48x)
	done := make(chan time.Duration, 1)
	go func() { done <- best(32000) }()
	var large time.Duration
	select {
	case large = <-done:
	case <-time.After(100*small + 20*time.Second):
		// the channel is buffered: the measuring goroutine ends by itself
		t.Fatalf("32000 continued lines took more than 100x the %v of 8000 plus 20s: planGate is not linear", small)
	}
	if large > 9*small {
		t.Errorf("8000 continued lines took %v and 32000 took %v: more than 9x for 4x the lines, it must be linear", small, large)
	}
}

// The scanners the gate relies on, asserted one by one.
func TestScannerEdges(t *testing.T) {
	if !awkExits("awk 'BEGIN{exit 1}'") || awkExits("awk 'BEGIN{print 1}'") {
		t.Errorf("awkExits does not tell an exit from a print")
	}
	if f, sw := stepFails(rawSegments("[ a = b ] || awk 'BEGIN{exit 1}'"), true); !f || sw != "" {
		t.Errorf("an awk exit after || was judged fails=%v swallowed=%q", f, sw)
	}
	if got := withoutSingles("a 'b $x"); got != "a " {
		t.Errorf("an unclosed quote: withoutSingles = %q, want %q", got, "a ")
	}
	if got := withoutSingles("a 'b' $x"); got != "a   $x" {
		t.Errorf("withoutSingles = %q", got)
	}
	if n := testing.AllocsPerRun(20, func() { _ = withoutSingles("a $x b") }); n != 0 {
		t.Errorf("a text with no quote allocated %v times: the fast path is gone", n)
	}
	begin := map[string]bool{
		"awk 'BEGIN{x=1}'": true, "gawk 'BEGIN{x=1}'": true, "awk '{print}'": false,
		"awk 'END{print}'": false, "awk 'BEGIN{x=1} END{print x}'": false,
		"grep 'BEGIN' f": false,
	}
	for cmd, want := range begin {
		cw, why := cmdWords(rawSegments(cmd)[0])
		if why != "" {
			t.Fatalf("cmdWords(%q): %s", cmd, why)
		}
		if _, got, _, why := filterShape(cw); why != "" || got != want {
			t.Errorf("filterShape(%q) begin = %v (%s), want %v", cmd, got, why, want)
		}
	}
	for _, c := range []struct {
		s    string
		i, w int
	}{{`'a'`, 0, 2}, {`$'a\'b'`, 1, 6}, {`x'a\'b'`, 1, 4}, {`x'ab`, 1, -1}, {`$'ab\'`, 1, -1}} {
		if got := closeSingle(c.s, c.i); got != c.w {
			t.Errorf("closeSingle(%q, %d) = %d, want %d", c.s, c.i, got, c.w)
		}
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
