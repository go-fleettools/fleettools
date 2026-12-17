package main

import (
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
)

// The review of go-fleettools/fleettools#609 at c16cf19, findings 1 to 6.
// Shell reference: POSIX XCU 2.9.4 (a ( ) or { } group is one compound command,
// an if runs to its fi).

const (
	f609Head = "go test -coverprofile=cover.out ./...\n"
	f609Set  = "t=$(go tool cover -func=cover.out | tail -1 | awk '{print $3}')"
	f609Chk  = "if [ \"$t\" != \"100.0%\" ]; then exit 1; fi"
	f609Bg   = "[ \"$t\" != \"100.0%\" ] && exit 1 &"
)

func nestedIfs609(k int) string {
	return f609Head + "t=$(go tool cover -func=cover.out | grep total | awk '{print $3}')\n" +
		strings.Repeat("if [ \"$t\" -lt 100 ]; then\n", k) + "exit 1\n" + strings.Repeat("fi\n", k)
}

func allocOf(f func()) uint64 {
	var b, a runtime.MemStats
	runtime.ReadMemStats(&b)
	f()
	runtime.ReadMemStats(&a)
	return a.TotalAlloc - b.TotalAlloc
}

// Finding 1: every gate unit that opened an if re-walked the units to its fi,
// and each unit it passed did so again, so k nested ifs cost k*k. The allocation
// count is exact under load: doubling k must not quadruple it.
func TestNestedIfsAreLinear609(t *testing.T) {
	run := func(k int) uint64 {
		s := nestedIfs609(k)
		fl := coverTotalLines(s)
		return allocOf(func() { planGate(s, fl, "") })
	}
	run(100) // warm the regexps' caches
	a1, a2 := run(1000), run(2000)
	if a2 > 3*a1 {
		t.Errorf("k=1000 allocated %d KB, k=2000 %d KB: not linear", a1>>10, a2>>10)
	}
	// The growth with k is the property of the algorithm; the absolute figure moves
	// with the build (-race, -cover, the toolchain), so the ceiling is loose: it
	// only catches a blow-up the ratio cannot see (every k alike).
	if a2 > 1<<30 {
		t.Errorf("k=2000 allocated %d MB, past the 1 GB ceiling", a2>>20)
	}
	// the region of an if is still the gate's, and an unclosed one still refuses
	s := f609Head + f609Set + "\nif [ \"$t\" != \"100.0%\" ]; then\nif true; then\nexit 1\nfi\nfi\n"
	plan, why := planGate(s, coverTotalLines(s), "")
	if why != "" || len(plan.lines) != 6 {
		t.Errorf("a nested if body is not all in the gate: %d lines, %q", len(plan.lines), why)
	}
	s = f609Head + f609Set + "\nif [ \"$t\" != \"100.0%\" ]; then\nif true; then\nexit 1\nfi\n"
	if _, why := planGate(s, coverTotalLines(s), ""); !strings.Contains(why, "no fi") {
		t.Errorf("an if without its fi: %q", why)
	}
}

func step609(parts ...string) string {
	var b strings.Builder
	for _, p := range parts {
		b.WriteString(p + "\n")
	}
	return b.String()
}

// Finding 2: the depth bound covered the whole step, and the gate lines alone
// (the closing lines dropped) nested deeper than it: a background gate went
// unseen.
func TestGateLinesDeeperThanStep609(t *testing.T) {
	op := func(n int) string { return strings.Repeat("( ", n) }
	cl := func(n int) string { return strings.Repeat(") ", n) }
	s := f609Head + op(30) + f609Set + "\n" + cl(30) + "\n" + op(30) + f609Chk + "\n" + cl(30) + "\n" +
		op(10) + f609Bg + "\n" + cl(10) + "\n"
	if _, deep := rawSegmentsBounded(strings.Join(codeLines(s), "\n")); deep {
		t.Fatal("the precondition fails: the whole step is already deep")
	}
	_, why := planGate(s, coverTotalLines(s), "")
	if !strings.Contains(why, "gate lines nest") {
		t.Errorf("the gate lines past the bound were not refused as such: %q", why)
	}
	// the control: the same shape at one level is refused for the background `&`
	// (or the group), never planned
	s1 := f609Head + op(1) + f609Set + "\n" + cl(1) + "\n" + op(1) + f609Chk + "\n" + cl(1) + "\n" + op(1) + f609Bg + "\n" + cl(1) + "\n"
	if _, why := planGate(s1, coverTotalLines(s1), ""); why == "" {
		t.Error("the one-level shape was planned")
	}
}

// Finding 3: a gate opened by ( and closed by ) on a line outside it was
// rewritten leaving a lone ), a syntax error.
func TestGroupSplitByTheGateIsRefused609(t *testing.T) {
	for name, body := range map[string]string{
		"subshell closed outside": "( " + f609Set + "\n" + f609Chk + "\n)",
		"subshell opened outside": "(\n" + f609Set + "\n" + f609Chk + " )",
	} {
		t.Run(name, func(t *testing.T) {
			wf := covWorkflow(covStep("          go test -coverprofile=cover.out ./...\n" + indent593(body)))
			_, out, got := fixCov593(t, wf)
			if !strings.Contains(out, "not rewritten") || got != wf {
				t.Errorf("rewritten or accepted:\n%s\n%s", out, got)
			}
		})
	}
	// a group that the gate holds whole is rewritten, and what remains parses
	script := f609Head + "( " + f609Set + "; " + f609Chk + " )\necho done\n"
	plan, why := planGate(script, coverTotalLines(script), "")
	if why != "" {
		t.Fatalf("a balanced subshell was refused: %q", why)
	}
	code := codeLines(script)
	drop := map[int]bool{}
	for _, l := range plan.lines {
		drop[l] = true
	}
	var rest []string
	for i, c := range code {
		if !drop[i] {
			rest = append(rest, c)
		}
	}
	rest = append(rest, "covblocks --max 0")
	if out, err := exec.Command("bash", "-n", "-c", strings.Join(rest, "\n")).CombinedOutput(); err != nil {
		t.Errorf("the rewritten step does not parse: %v\n%s", err, out)
	}
	for src, want := range map[string]bool{
		"a ( b ) { c; }": false, "echo $(a) `b`": false, "}": true, "( {": true, ") (": true,
		"echo $(a": true, "`( a`": true, "a )": true, "{ a": true,
	} {
		if _, _, got := rawSegmentsChecked(src); got != want {
			t.Errorf("rawSegmentsChecked(%q) unbalanced = %v, want %v", src, got, want)
		}
	}
}

// Finding 4: a cd in the step moves the profile like a working-directory.
func TestCdInStepRefused609(t *testing.T) {
	gate := "          go tool cover -func=cover.out | grep '^total:' | awk '{ if ($3+0 < 100) exit 1 }'\n"
	for name, body := range map[string]string{
		"cd":    "          go test -coverprofile=cover.out ./...\n          cd sub\n" + gate,
		"pushd": "          go test -coverprofile=cover.out ./...\n          pushd sub\n" + gate,
	} {
		t.Run(name, func(t *testing.T) {
			wf := covWorkflow(covStep(body))
			_, out, got := fixCov593(t, wf)
			// the named message of planGate, not the allow-list's generic one
			if !strings.Contains(out, "the step changes directory ("+name+")") || got != wf {
				t.Errorf("not refused, or changed:\n%s\n%s", out, got)
			}
		})
	}
	// a word "cd" that is only an argument of a listed command is not a command
	wf := covWorkflow(covStep("          go test -coverprofile=cover.out ./...\n          echo cd sub\n" + gate))
	if _, out, got := fixCov593(t, wf); strings.Contains(out, "allow-list") || got == wf {
		t.Errorf("echo cd was refused, or left unchanged:\n%s", out)
	}
}

// Finding 5: debug.SetMemoryLimit is a GC target, not a ceiling. The bomb test
// is run again in a child under `ulimit -v`, where a regression would fail to
// allocate instead of taking the host's memory.
func TestNestBombUnderUlimit609(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("ulimit -v bounds the address space on Linux only")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// $0 is the test binary and $1 the limit in KiB: neither is parsed as shell text
	cmd := exec.Command("bash", "-c", `ulimit -v "$1" && exec "$0" -test.run '^TestNestBomb593f$' -test.v`, exe, "4194304")
	// the unarc step of ci.yml sets both: the address-space ceiling and the GC target
	cmd.Env = append(os.Environ(), "GOMEMLIMIT=256MiB")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("the bomb test failed under ulimit -v: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "--- PASS: TestNestBomb593f") {
		t.Errorf("the bomb test did not run:\n%s", out)
	}
}
