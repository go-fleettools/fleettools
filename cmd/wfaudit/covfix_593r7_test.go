package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Rounds 7 and 8 of the review of #593: an awk program that holds an exit must
// be one of three closed shapes, and the shape fixes the meaning: the measure is
// a field of the input line, the threshold a number or the one -v variable, the
// gate exits 1 below the threshold. Anything else is refused, even when it would
// be right (the fleet's own `-v t=... 'BEGIN { exit !(t+0 >= 100.0) }'` too).
const gateRefusedShape = "not one of the gate shapes"

func TestGateWhy593r8(t *testing.T) {
	min := []string{"min"}
	for _, c := range []struct {
		p    string
		call awkCall
		want string // "" = accepted
	}{
		// accepted
		{"{ if ($3+0 < 100) exit 1 }", awkCall{}, ""},
		{"{ if ($NF+0 < 99.9) exit 1 }", awkCall{}, ""},
		{"/^total:/ { if ($3+0 < 100) exit 1 }", awkCall{}, ""},
		{"/^total:/ { exit !($3+0 >= 100.0) }", awkCall{}, ""},
		{"/^total:/ { exit ($NF+0 >= 90) ? 0 : 1 }", awkCall{}, ""},
		{"/^total:/{ if ($3+0 < min+0) exit 1 }", awkCall{vars: min}, ""},
		{"/^total:/ { exit !($3+0 >= min+0) }", awkCall{vars: min}, ""},
		{"/^total:/ { exit ($3+0 >= min+0) ? 0 : 1 }", awkCall{vars: min}, ""},
		// an exit that passes ends awk at the first line: without /^total:/ the
		// exit forms judge whichever line comes first
		{"{ exit !($3+0 >= 100.0) }", awkCall{}, gateRefusedShape},
		{"{ exit ($NF+0 >= 90) ? 0 : 1 }", awkCall{}, gateRefusedShape},
		// H1: a -v variable or a literal as the measure, a BEGIN-only program
		{"{ if (m+0 < $3+0) exit 1 }", awkCall{vars: []string{"m"}}, gateRefusedShape},
		{"BEGIN { exit !(m+0 >= p+0) }", awkCall{vars: []string{"p", "m"}}, gateRefusedShape},
		{"BEGIN { exit (m+0 >= p+0) ? 0 : 1 }", awkCall{vars: []string{"p", "m"}}, gateRefusedShape},
		{"BEGIN { exit !(t+0 >= 100.0) }", awkCall{vars: []string{"t"}}, gateRefusedShape},
		{"BEGIN { if (p+0 < 100) exit 1 }", awkCall{vars: []string{"p"}}, gateRefusedShape},
		{"{if (100 > $3+0) exit 1}", awkCall{}, gateRefusedShape},
		{"{if (100 < $3+0) exit 1}", awkCall{}, gateRefusedShape},
		{"{ if (1 < 2) exit 1 }", awkCall{}, gateRefusedShape},
		// H2: a variable bound on the command line
		{"{ if (c+0 < 100) exit 1 }", awkCall{vars: []string{"c"}}, gateRefusedShape},
		{"{ if ($3+0 < 100) exit 1 }", awkCall{assigns: true}, "operand assignment"},
		{"{ if ($3+0 < min+0) exit 1 }", awkCall{vars: min, assigns: true}, "operand assignment"},
		{"{ if ($3+0 < 100) exit 1 }", awkCall{fs: true}, "-F"},
		// the threshold variable must be the one -v variable
		{"{ if ($3+0 < min+0) exit 1 }", awkCall{}, "not the one -v variable"},
		{"{ if ($3+0 < min+0) exit 1 }", awkCall{vars: []string{"max"}}, "not the one -v variable"},
		{"{ if ($3+0 < min+0) exit 1 }", awkCall{vars: []string{"min", "max"}}, "not the one -v variable"},
		{"{ if ($3+0 < 100) exit 1 }", awkCall{vars: min}, "does not use"},
		// M1: a pattern that does not match the total line
		{"/^$/ { if ($3+0 < 100) exit 1 }", awkCall{}, gateRefusedShape},
		{"/total$/{ if ($3+0 < 100) exit 1 }", awkCall{}, gateRefusedShape},
		{"/total/{ if ($3+0 < 100) exit 1 }", awkCall{}, gateRefusedShape},
		{"/^total/{ if ($3+0 < 100) exit 1 }", awkCall{}, gateRefusedShape},
		{"BEGIN { if ($3+0 < 100) exit 1 }", awkCall{}, gateRefusedShape},
		// a second block, an assignment, a string, a bare variable
		{"{c = $3; if (c < 100) exit 1}", awkCall{}, gateRefusedShape},
		{`{c = "100"; if ($3+0 < c) exit 1}`, awkCall{}, gateRefusedShape},
		{"{if (x > 100) exit 1}", awkCall{}, gateRefusedShape},
		{"{if ($3+0 < 100) exit 1} END {exit 0}", awkCall{}, gateRefusedShape},
		{"END {exit 0}", awkCall{}, gateRefusedShape},
		{"BEGIN { exit 0 } { if ($3+0 < 100) exit 1 }", awkCall{}, gateRefusedShape},
		// the wrong direction, or a comparison that fails at 100
		{"{if ($3+0 > 100) exit 1}", awkCall{}, gateRefusedShape},
		{"{if ($3+0 >= 100) exit 1}", awkCall{}, gateRefusedShape},
		{"{ if ($NF+0 <= 99.9) exit 1 }", awkCall{}, gateRefusedShape},
		{"{ exit !($3+0 > 100) }", awkCall{}, gateRefusedShape},
		{"{ exit !($3+0 <= 100) }", awkCall{}, gateRefusedShape},
		{"{ exit ($3+0 < 100) ? 1 : 0 }", awkCall{}, gateRefusedShape},
		// a bare field is a string, not a number
		{"{ if ($3 < 100) exit 1 }", awkCall{}, gateRefusedShape},
	} {
		got := gateWhy(awkSpaceRE.ReplaceAllString(c.p, " "), c.call)
		if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("gateWhy(%q, %+v) = %q; want %q", c.p, c.call, got, c.want)
		}
	}
}

// L2: the refusal names the program and the accepted shapes alone.
func TestGateRefusalWording593r8(t *testing.T) {
	why, _ := awkProgramWhy("{ exit (p+0 < 100.0) ? 1 : 0 }", awkCall{})
	if !strings.Contains(why, "{ exit (p+0 < 100.0) ? 1 : 0 }") || !strings.Contains(why, "(accepted: ") ||
		strings.Contains(why, "unrelated") || strings.Contains(why, "shares") {
		t.Errorf("the refusal is %q: it must name the program and the accepted shapes", why)
	}
}

// The same wording survives planGate: an awk refusal is not wrapped.
func TestGateRefusalWordingWhole593r8(t *testing.T) {
	_, out, _ := fixCov593(t, covWorkflow(covStep("          go tool cover -func=cover.out | awk '{ if ($3+0 > 100) exit 1 }'\n")))
	if !strings.Contains(out, "not one of the gate shapes") || strings.Contains(out, "unrelated work") {
		t.Errorf("the awk refusal was wrapped or lost:\n%s", out)
	}
}

// Every accepted shape is run by /usr/bin/awk on a real total line: it exits
// non-zero at 85 % with a threshold of 90, and 0 at 95 %.
func TestGateAcceptedProgramsRun593r8(t *testing.T) {
	awk, err := exec.LookPath("awk")
	if err != nil {
		t.Skip("no awk")
	}
	for _, c := range []struct {
		p    string
		vars []string // name=value
	}{
		{"{ if ($3+0 < 90) exit 1 }", nil},
		{"{ if ($NF+0 < 90.0) exit 1 }", nil},
		{"/^total:/ { if ($3+0 < 90) exit 1 }", nil},
		{"/^total:/{ exit !($3+0 >= 90) }", nil},
		{"/^total:/ { exit !($NF+0 >= 90.0) }", nil},
		{"/^total:/ { exit ($NF+0 >= 90) ? 0 : 1 }", nil},
		{"/^total:/ { exit ($3+0 >= 90) ? 0 : 1 }", nil},
		{"{ if ($3+0 < min+0) exit 1 }", []string{"min=90"}},
		{"/^total:/{ exit !($3+0 >= min+0) }", []string{"min=90"}},
		{"/^total:/ { exit ($3+0 >= min+0) ? 0 : 1 }", []string{"min=90"}},
	} {
		var names, args []string
		for _, v := range c.vars {
			name, _, _ := strings.Cut(v, "=")
			names = append(names, name)
			args = append(args, "-v", v)
		}
		if why, _ := awkProgramWhy(c.p, awkCall{vars: names}); why != "" {
			t.Errorf("awkProgramWhy(%q) = %q; want accepted", c.p, why)
			continue
		}
		for _, r := range []struct {
			pct  string
			exit int
		}{{"85.0%", 1}, {"95.0%", 0}, {"100.0%", 0}} {
			cmd := exec.Command(awk, append(append([]string{}, args...), c.p)...)
			cmd.Stdin = strings.NewReader("example.com/x/a.go:3:\tf\t100.0%\ntotal:\t(statements)\t" + r.pct + "\n")
			code := 0
			if err := cmd.Run(); err != nil {
				ee, ok := err.(*exec.ExitError)
				if !ok {
					t.Fatalf("awk %q: %v", c.p, err)
				}
				code = ee.ExitCode()
			}
			if (code != 0) != (r.exit != 0) {
				t.Errorf("awk %q at %s exited %d; want exit != 0 is %v", c.p, r.pct, code, r.exit != 0)
			}
		}
	}
}

// M1: the only pattern the allowlist takes matches the line go tool cover -func
// prints for the total. The pattern is run on the output of a real go tool cover.
func TestGatePatternMatchesRealTotal593r8(t *testing.T) {
	awk, err := exec.LookPath("awk")
	if err != nil {
		t.Skip("no awk")
	}
	dir := t.TempDir()
	for name, body := range map[string]string{
		"go.mod":    "module example.com/x\n\ngo 1.21\n",
		"a.go":      "package x\n\nfunc F(b bool) int {\n\tif b {\n\t\treturn 1\n\t}\n\treturn 2\n}\n",
		"a_test.go": "package x\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) { F(true) }\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run := func(name string, args ...string) string {
		cmd := exec.Command(name, args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Skipf("%s %v: %v\n%s", name, args, err, out)
		}
		return string(out)
	}
	run("go", "test", "-coverprofile=c.out", "./...")
	table := run("go", "tool", "cover", "-func=c.out")
	if !strings.Contains(table, "total:") {
		t.Fatalf("no total line in:\n%s", table)
	}
	// the number of lines the pattern selects: one, the total
	count := func(pat string) string {
		cmd := exec.Command(awk, pat+" { n++ } END { print n+0 }")
		cmd.Stdin = strings.NewReader(table)
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	if got := count("/^total:/"); got != "1" {
		t.Errorf("/^total:/ selects %s lines of the real table, want 1:\n%s", got, table)
	}
	for _, pat := range []string{"/^$/", "/total$/", "/^total/ && 0"} {
		if got := count(pat); got != "0" {
			t.Errorf("control %s selects %s lines, want 0: the table is not what the test assumes", pat, got)
		}
	}
	// the pattern of the accepted shape is exactly /^total:/
	if gateWhy("/^total:/ { if ($3+0 < 100) exit 1 }", awkCall{}) != "" {
		t.Errorf("the /^total:/ prefix is refused")
	}
}

// M2: an awk that a | follows does not fail the step (the default bash has no
// pipefail), so the gate it forms is not one.
func TestGateAwkLastInPipe593r8(t *testing.T) {
	step := func(s string) string { return "          " + s + "\n" }
	_, out, got := fixCov593(t, covWorkflow(covStep(step("go tool cover -func=cover.out | awk '/^total:/{if ($3+0<100) exit 1}' | head -1"))))
	if !strings.Contains(out, "not rewritten") || strings.Contains(got, "covblocks") {
		t.Errorf("an awk gate in the middle of a pipe was rewritten:\n%s\n%s", out, got)
	}
	if f, _ := stepFails(rawSegments("go tool cover -func=c.out | awk '{ if ($3+0 < 100) exit 1 }' | head -1"), true); f {
		t.Errorf("an awk followed by a pipe was judged to fail the step")
	}
	if f, _ := stepFails(rawSegments("go tool cover -func=c.out | awk '{ if ($3+0 < 100) exit 1 }'"), true); !f {
		t.Errorf("a last awk was judged not to fail the step")
	}
}

// The reviewer's cases, through the whole check.
func TestGateReviewerCases593r8(t *testing.T) {
	step := func(s string) string { return "          " + s + "\n" }
	for _, c := range []struct{ name, body string }{
		{"-v measure, field threshold", step("go tool cover -func=cover.out | tail -1 | awk -v m=100 '{ if (m+0 < $3+0) exit 1 }'")},
		{"BEGIN with -v p and m", step("t="+pctExpr) + step("awk -v p=\"$t\" -v m=100 'BEGIN { exit !(m+0 >= p+0) }'")},
		{"BEGIN ternary", step("t="+pctExpr) + step("awk -v p=\"$t\" -v m=100 'BEGIN { exit (m+0 >= p+0) ? 0 : 1 }'")},
		{"-v c as the measure", step("go tool cover -func=cover.out | awk -v c=100 '{ if (c+0 < 100) exit 1 }'")},
		{"operand assignment", step("go tool cover -func=cover.out | awk '{ if (c+0 < 100) exit 1 }' c=100")},
		{"fleet -v t gate", step("t="+pctExpr) + step("awk -v t=\"$t\" 'BEGIN { exit !(t+0 >= 100.0) }'")},
		{"/^$/ pattern", step("go tool cover -func=cover.out | awk '/^$/{ if ($3+0 < 100) exit 1 }'")},
		{"/total$/ pattern", step("go tool cover -func=cover.out | awk '/total$/{ if ($3+0 < 100) exit 1 }'")},
	} {
		t.Run(c.name, func(t *testing.T) {
			wf := covWorkflow(covStep(c.body))
			_, out, got := fixCov593(t, wf)
			if !strings.Contains(out, "not rewritten") {
				t.Errorf("accepted:\n%s\n%s", out, got)
			}
			if got != wf {
				t.Errorf("a refused gate changed the file:\n%s", got)
			}
		})
	}
}

// The unterminated /re pattern prefix is refused by the closed allowlist, as is
// a quote that never closes.
func TestGateUnterminated593r7(t *testing.T) {
	for _, p := range []string{
		"/^total:{ if ($3+0 < 100) exit 1 }",
		`{ print "a } `,
		`{ if ($3+0 < 100) exit 1 } "`,
	} {
		if why, _ := awkProgramWhy(p, awkCall{}); why == "" {
			t.Errorf("awkProgramWhy(%q) accepted", p)
		}
	}
}
