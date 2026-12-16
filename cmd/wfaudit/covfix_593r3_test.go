package main

import (
	"strings"
	"testing"
)

// Round 3 of the review of #593: each case passed before the fix.
func TestFixCoverGateReview593r3Refusals(t *testing.T) {
	step := func(s string) string { return "          " + s + "\n" }
	cases := []struct{ name, body, reason string }{
		{"1a test mixes the total with -a -f", step("[ " + pctExpr + " = \"100.0%\" -a -f build/ok ] || exit 1"), "primary"},
		{"1b test mixes -f with -o", step("t="+pctExpr) + step("[ -f build/ok -o \"$t\" = \"100.0%\" ] || exit 1"), "primary"},
		{"1c [[ cut by &&", step("t="+pctExpr) + step("[[ \"$t\" = \"100.0%\" && -f build/ok ]] || exit 1"), "shares its lines"},
		{"2a file operand after a pipe", step("[ " + pctExpr + " = \"100.0%\" ] || exit 1; true | grep -q PASS results.txt || exit 1"), "reads a file"},
		{"2b file operand after echo", step("[ " + pctExpr + " = \"100.0%\" ] || exit 1; echo | grep -q FAIL test.log && exit 1"), "reads a file"},
		{"3a awk getline from a file", step("go tool cover -func=cover.out | awk 'BEGIN{while (getline l < \"test.log\") if (l ~ /FAIL/) exit 1} /total/{if ($3+0 < 100) exit 1}'"), "awk program writes a file or runs a command"},
		{"3b awk nested in a substitution", step("[ " + pctExpr + " = \"100.0%\" ] || exit 1; grep -q PASS results.txt $(awk 'BEGIN{print \"\"}') || exit 1"), "reads a file"},
		{"4a ENVIRON switch", step("go tool cover -func=cover.out | awk '/total/{if ($3+0 < 100 && ENVIRON[\"ALLOW\"] == \"\") exit 1}'"), "ENVIRON"},
		{"4b gate in the background", step("go tool cover -func=cover.out | awk '/total/{if ($3+0<100) exit 1}' &"), "background"},
		{"4c set +e then a bare test", step("set +e") + step("[ "+pctExpr+" = \"100.0%\" ]"), "set +e"},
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

func TestScannerEdges593r3(t *testing.T) {
	for _, c := range []struct {
		w    string
		args []string
		want int
	}{
		{"grep", []string{"grep", "-q", "PASS", "results.txt"}, 1},
		{"grep", []string{"grep", "-q", "PASS"}, 0},
		{"grep", []string{"grep", "-e", "PASS", "-e", "OK"}, 0},
		{"grep", []string{"grep", "-ePASS", "a", "b"}, 2},
		{"grep", []string{"grep", "-q", "--", "-x", "f"}, 1},
		{"awk", []string{"awk", "{print $3}"}, 0},
		{"awk", []string{"awk", "-F:", "{print $3}", "x.txt"}, 1},
		{"awk", []string{"awk", "{print v}", "v=1"}, 0},
		{"head", []string{"head", "-n", "1"}, 0},
		{"head", []string{"head", "-n", "1", "f"}, 1},
		{"grep", []string{"grep", "-q", "PASS", "<f"}, 0},
	} {
		if got := fileOperands(c.w, c.args); got != c.want {
			t.Errorf("fileOperands(%v) = %d, want %d", c.args, got, c.want)
		}
	}
	for _, c := range []struct {
		src  string
		want bool
	}{
		{`[ "$t" = "100.0%" ]`, false},
		{`[ "$t" -eq 100 ]`, false},
		{`[ "$t" = x -a -f y ]`, true},
		{`[ -z "$t" ]`, true},
		{`[[ "$t" = x ]]`, false},
		{`[[ "$t" = x -o -n y ]]`, true},
	} {
		got := testPrimaries(rawSegments(c.src)[0]) != ""
		if got != c.want {
			t.Errorf("testPrimaries(%s) refused=%v, want %v", c.src, got, c.want)
		}
	}
}
