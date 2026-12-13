package main

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// Round 9 Opus review of #563 (head b47a69d). Not pushed.

// bash gives RANDOM and SECONDS the integer attribute, so an assignment to them
// evaluates its value as an arithmetic expression, which can assign a name
// composed of fragments. The scan treats `RANDOM=...` as a standalone
// assignment to a non-lowercase name: impure only, allowed in the pin's step.
func r9Script(v string) string {
	return "k=GO\n" + v + "=${k}VER=9\ngo install example.com/x/cmd/tool@$GOVER\n"
}

var r9IntVars = []string{"RANDOM", "SECONDS"}

func TestR9OpusIntegerVarWriteIsDanger(t *testing.T) {
	for _, v := range r9IntVars {
		s := r9Script(v)
		names, danger := scanScript(s)
		t.Logf("%s: safe=%v danger=%v mentionsGOVER=%v", v, safeScript(s), danger, names["GOVER"])
		if !danger && !names["GOVER"] {
			t.Errorf("an assignment to %s (integer attribute: arithmetic-evaluated) is not danger", v)
		}
	}
}

func TestR9OpusIntegerVarPinRefused(t *testing.T) {
	for _, v := range r9IntVars {
		run := strings.ReplaceAll(strings.TrimSuffix(r9Script(v), "\n"), "\n", "\n          ")
		wf := "on: push\nenv:\n  GOVER: v1.0.0\njobs:\n  a:\n    runs-on: ubuntu-latest\n    steps:\n      - uses: actions/checkout@v7\n      - run: |\n          " + run + "\n"
		for _, p := range r4Pins(t, wf) {
			if p.refuse == "" {
				t.Errorf("%s: pinned %s@%s although the same step assigns GOVER through %s's arithmetic", v, p.pkg, p.ver, v)
			}
		}
	}
}

// The premise: bash really assigns GOVER. Runs the installed bash.
func TestR9OpusIntegerVarBashAssigns(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	out, _ := exec.Command(bash, "--version").Output()
	t.Logf("bash: %s", strings.SplitN(string(out), "\n", 2)[0])
	for _, v := range r9IntVars {
		s := strings.Replace(r9Script(v), "go install example.com/x/cmd/tool@$GOVER", "printf '%s' \"$GOVER\"", 1)
		cmd := exec.Command(bash, "-c", s)
		cmd.Env = append(os.Environ(), "GOVER=v1.0.0")
		got, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s: %v", v, err)
		}
		t.Logf("%s: bash leaves GOVER=%q", v, got)
		if string(got) != "v1.0.0" {
			t.Logf("%s: CONFIRMED, bash changed GOVER", v)
		}
	}
}

// The count test bounds only scanSteps, which findPins's own loops do not
// touch: N literal pins count no work at all.
func TestR9OpusLiteralPinsCountNoWork(t *testing.T) {
	var lines []string
	for i := 0; i < 200; i++ {
		lines = append(lines, fmt.Sprintf("go install %s@v1.0.%d", secPkg, i))
	}
	f := r7File(t, r7Head("")+r7Block(lines...))
	before := scanSteps.Load()
	pins, _, err := findPins([]string{f})
	d := scanSteps.Load() - before
	t.Logf("%d pins, err=%v, scanSteps delta=%d", len(pins), err, d)
	if d == 0 {
		t.Errorf("findPins on %d pins counted 0 units of work: the count bound cannot see this path", len(pins))
	}
}

// The lexer must end, with work linear in the input, on any input.
func FuzzR9Lexer(f *testing.F) {
	for _, s := range []string{
		"", "$", "${", "$(", "$((", "`", "'", "\"", "\\", "\\\n", "a\\", "\"$(", "\"`", "$(\"",
		"${a", "${a}", "$'x'", "$[1]", "((", "<(", "[[ a ]]", "for x in a; do :; done",
		"echo \"$(echo \"$(echo a)\")\"", "a=1 b", "case x in", "cat <<EOF\nx\nEOF\n",
		r9Script("RANDOM"), "PS4='$(( a=1 ))'", "\"${a:-\"", "`\\``", "$(`)`",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if len(s) > 4096 {
			return
		}
		before := scanSteps.Load()
		scanScript(s)
		runsProgram(s)
		d := scanSteps.Load() - before
		if lim := int64(64*len(s) + 64); d > lim {
			t.Errorf("work %d for %d bytes (limit %d): %q", d, len(s), lim, s)
		}
	})
}
