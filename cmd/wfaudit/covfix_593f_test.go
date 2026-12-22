package main

import (
	"runtime"
	"runtime/debug"
	"strings"
	"testing"
	"time"
)

// The follow-up of the round-9 review of #593 (findings 1 to 5).

// Finding 1: every $( ) level kept its own copy of the text it holds, so a nest
// of depth d over n bytes cost d*n, quadratic when the depth grows with the
// size (10 KB of "$(" allocated 27 MB, 400 KB took 60 s). The parse now stops
// at maxNest levels and the gate is refused.
func TestNestBomb593f(t *testing.T) {
	old := debug.SetMemoryLimit(256 << 20)
	defer debug.SetMemoryLimit(old)
	// precondition, in milliseconds: one level past the bound is reported deep. A
	// parser without its bound would recurse on the 200000-level input below until
	// the stack or the clock gave out, so the check has to come first.
	for _, unit := range []string{"$(", "("} {
		if _, deep := rawSegmentsBounded(strings.Repeat(unit, maxNest+1)); !deep {
			t.Fatalf("a nest of %d x %q levels is not reported deep: the depth bound is gone", maxNest+1, unit)
		}
	}
	for _, c := range []struct{ name, unit string }{
		{"dollar paren", "$("},
		{"quoted dollar paren", "\"$("},
		{"paren", "("},
		{"backtick in dollar paren", "$(`"},
	} {
		t.Run(c.name, func(t *testing.T) {
			body := "          " + strings.Repeat(c.unit, 200_000) + "\n"
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			start := time.Now()
			_, why := planGate("go test -coverprofile=cover.out ./...\n"+body, []int{1}, "")
			d := time.Since(start)
			runtime.ReadMemStats(&after)
			if !strings.Contains(why, "levels deep") {
				t.Fatalf("a nest of 200000 levels was not refused: %q", why)
			}
			if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 64<<20 {
				t.Errorf("the refusal allocated %d MB", alloc>>20)
			}
			if d > 5*time.Second {
				t.Errorf("the refusal took %v", d)
			}
		})
	}
}

func TestNestBound593f(t *testing.T) {
	nest := func(n int) string { return strings.Repeat("$(", n) + "echo a" + strings.Repeat(")", n) }
	if _, deep := rawSegmentsBounded(nest(maxNest - 1)); deep {
		t.Errorf("a nest of %d levels is within the bound", maxNest-1)
	}
	if _, deep := rawSegmentsBounded(nest(maxNest)); !deep {
		t.Errorf("a nest of %d levels is past the bound", maxNest)
	}
	// a backtick body is parsed by a second parser, which starts at the depth of the first
	inner := strings.Repeat("$(", maxNest-1) + "echo a" + strings.Repeat(")", maxNest-1)
	if _, deep := rawSegmentsBounded("`" + inner + "`"); !deep {
		t.Error("a backtick over a nest at the bound escaped the depth count")
	}
	if segs, deep := rawSegmentsBounded("echo $(echo a) $(echo b)"); deep || len(segs) != 3 {
		t.Errorf("siblings are not a nest: deep=%v segs=%d", deep, len(segs))
	}
	if got := rawSegments(nest(maxNest)); got == nil {
		t.Error("rawSegments dropped the partial result")
	}
	guardCase(t, "depth counter returns to zero", func() any {
		p := &segParser{s: "$(a) $(b) $(c)"}
		p.parse(0, "", false)
		return p.depth
	}, 0)
}

func FuzzNestBound593f(f *testing.F) {
	for _, s := range []string{
		"", "$(", strings.Repeat("$(", 70), strings.Repeat("(", 70), strings.Repeat("`$(", 40),
		strings.Repeat("\"$(", 70), "$(" + strings.Repeat("$(echo a)", 50) + ")",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if len(s) > 8192 {
			return
		}
		segs, deep := rawSegmentsBounded(s)
		if !deep && strings.Count(s, "$(") < maxNest && len(segs) > len(s)+1 {
			t.Fatalf("%d segments out of %d bytes", len(segs), len(s))
		}
		if _, why := planGate("go test -coverprofile=cover.out ./...\n"+s, []int{0}, ""); deep && why == "" {
			t.Fatal("a nest past the bound was planned")
		}
	})
}

// Finding 4: the two-line awk gate (the total in a variable, then piped to awk)
// is refused, and a refusal leaves the file as it was.
func TestTwoLineAwkGateRefused593f(t *testing.T) {
	table := table593(t)
	body := "pct=$(go tool cover -func=cover.out | grep '^total:')\necho \"$pct\" | awk '{ if ($3+0 < 100) exit 1 }'"
	if bashE(t, table, body) == 0 {
		t.Fatal("the two-line gate exits 0 at 85%: not a gate")
	}
	wf := covWorkflow(covStep("          go test -coverprofile=cover.out ./...\n" + indent593(body)))
	_, out, got := fixCov593(t, wf)
	if !strings.Contains(out, "not rewritten") || !strings.Contains(out, "awk") {
		t.Errorf("no refusal naming the awk:\n%s", out)
	}
	if got != wf {
		t.Errorf("a refused gate changed the file:\n%s", got)
	}
}

// Finding 3: a working-directory can put the profile out of the gate's reach.
// Where it is missing the old gate exits 0 (go tool cover fails, awk reads
// nothing; measured under bash -e) and covblocks --max 0 would fail the step.
func TestWorkingDirectoryRefused593f(t *testing.T) {
	gate := "          go tool cover -func=cover.out | grep '^total:' | awk '{ if ($3+0 < 100) exit 1 }'\n"
	if got := bashE(t, "/nonexistent/table.txt", strings.TrimSpace(gate)); got != 0 {
		t.Fatalf("the old gate fails on a missing profile (exit %d): the finding does not hold", got)
	}
	steps := "      - run: go test -coverprofile=cover.out ./...\n        working-directory: sub\n" + covStep(gate)
	const jobDefaults = "on: push\njobs:\n  test:\n    runs-on: ubuntu-latest\n    defaults:\n      run:\n        working-directory: sub\n    steps:\n      - uses: actions/checkout@v4\n"
	const wfDefaults = "on: push\ndefaults:\n  run:\n    working-directory: sub\njobs:\n  test:\n    runs-on: ubuntu-latest\n    steps:\n      - uses: actions/checkout@v4\n"
	for name, wf := range map[string]string{
		"on a step":           covWorkflow(steps),
		"on the gate step":    covWorkflow(strings.Replace(covStep(gate), "        run: |", "        working-directory: sub\n        run: |", 1)),
		"in the job defaults": jobDefaults + covStep(gate),
		"in the workflow":     wfDefaults + covStep(gate),
	} {
		t.Run(name, func(t *testing.T) {
			_, out, got := fixCov593(t, wf)
			if !strings.Contains(out, "working-directory") || got != wf {
				t.Errorf("not refused, or changed:\n%s\n%s", out, got)
			}
		})
	}
	// the control: the same job without it is rewritten
	wf := covWorkflow(covStep(gate))
	if _, out, got := fixCov593(t, wf); strings.Contains(out, "not rewritten") || got == wf {
		t.Errorf("the control was refused:\n%s", out)
	}
	guardCase(t, "no working-directory", func() any {
		return hasWorkingDirectory(nil, nil)
	}, false)
}

// Finding 2: gates that fail the step under bash -e and are still refused. The
// refusal is a safe false positive, kept and documented in the README: each
// case fails the step at 85% (so it is a real gate), and --fix leaves it.
func TestKnownFalseRefusals593f(t *testing.T) {
	table := table593(t)
	awk := `awk '{ if ($3+0 < 100) exit 1 }'`
	for _, c := range []struct{ name, body string }{
		{"two filters", feed593 + " | grep total | " + awk},
		{"quoted grep pattern", feed593 + " | grep 'total:' | " + awk},
		{"unanchored caret", feed593 + " | grep ^total | " + awk},
		{"tail -n1", feed593 + " | tail -n1 | " + awk},
		{"a command after the gate", feed593 + " | tail -1 | " + awk + "\necho coverage ok"},
		{"a continuation before the awk", feed593 + " | tail -1 | \\\n  " + awk},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := bashE(t, table, c.body); got == 0 {
				t.Fatal("the gate exits 0 at 85%: not a false refusal")
			}
			wf := covWorkflow(covStep("          go test -coverprofile=cover.out ./...\n" + indent593(c.body)))
			_, out, got := fixCov593(t, wf)
			if !strings.Contains(out, "not rewritten") || got != wf {
				t.Errorf("accepted or changed:\n%s\n%s", out, got)
			}
		})
	}
}
