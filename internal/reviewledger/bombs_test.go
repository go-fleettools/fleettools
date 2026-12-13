package reviewledger

import (
	"runtime"
	"strings"
	"testing"
	"time"
)

const bombURL = "https://github.com/o/r/pull/7#issuecomment-99"

// nestedShell wraps cmd in `sh -c '...'` depth times, escaping the quotes of
// each level, so the gated name sits at the bottom of depth quoting levels.
func nestedShell(cmd string, depth int) string {
	for i := 0; i < depth; i++ {
		cmd = "sh -c '" + strings.ReplaceAll(cmd, "'", `'\''`) + "'"
	}
	return cmd
}

// TestBombs: oversize and deeply nested commands that name a gated tool must be
// REFUSED (or resolved to the review URL): never passed silently, never an
// unbounded allocation.
//
// Memory bound: run it under a limit from outside.
//   - GOMEMLIMIT=1GiB go test -run TestBombs ./internal/reviewledger/ (any OS);
//   - on Linux, bombs_linux_test.go also applies RLIMIT_AS (the `ulimit -v`
//     equivalent) when R6_AS_MB is set, e.g. R6_AS_MB=4096. The address-space
//     limit is Linux-only: macOS refuses setrlimit(RLIMIT_AS), so there the
//     bombs run under GOMEMLIMIT alone.
//   - Control that the limit applies: R6_AS_MB=100 must die with "fatal error:
//     runtime: out of memory" (measured on a Linux host), while 4096 passes.
func TestBombs(t *testing.T) {
	call := "ghmerge o/r 7 --review " + bombURL
	for _, c := range []struct{ name, cmd string }{
		{"wide 127K words with gate", strings.Repeat("a ", 60<<10) + call},
		{"nested sh -c, 8 quoting levels", nestedShell(call, 8)},
		{"nested sh -c, 4 levels, 50K padding", nestedShell(strings.Repeat("true;", 10<<10)+call, 4)},
		{"many tiny calls", strings.Repeat("true;", 25<<10) + call},
		{"deep parens 60K", strings.Repeat("(", 60<<10) + call + strings.Repeat(")", 60<<10)},
		{"deep $( 40K", strings.Repeat("$(", 40<<10) + "ghmerge" + strings.Repeat(")", 40<<10)},
		{"eval fanout", strings.Repeat("eval 'eval \"eval true\"';", 4<<10) + call},
		{"over judged bytes, no gate", strings.Repeat("a", 200<<10)},
		{"over judged bytes, gate", strings.Repeat("a", 200<<10) + " ghmerge"},
	} {
		var before, ms runtime.MemStats
		runtime.ReadMemStats(&before)
		st := time.Now()
		var urls []string
		var err error
		func() {
			// a crash on a hostile input is a failed assertion naming it
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("%s: ReviewURLs panicked: %v", c.name, r)
				}
			}()
			urls, _, err = ReviewURLs(c.cmd)
		}()
		el := time.Since(st)
		runtime.ReadMemStats(&ms)
		alloc := (ms.TotalAlloc - before.TotalAlloc) >> 20
		t.Logf("%-38s len=%d urls=%d refused=%v %v allocMiB=%d sysMiB=%d", c.name, len(c.cmd), len(urls), err != nil, el, alloc, ms.Sys>>20)
		if el > bombMaxTime {
			t.Errorf("%s: took %v, bound %v", c.name, el, bombMaxTime)
		}
		if alloc > bombMaxAllocMiB {
			t.Errorf("%s: allocated %d MiB, bound %d MiB", c.name, alloc, bombMaxAllocMiB)
		}
		if strings.Contains(c.cmd, "ghmerge") && err == nil && len(urls) == 0 {
			t.Errorf("%s: gate named, neither refused nor resolved", c.name)
		}
		// a resolved row resolves to the injected URL, not another one
		if err == nil {
			for _, u := range urls {
				if u != bombURL {
					t.Errorf("%s: resolved %q, injected %q", c.name, u, bombURL)
				}
			}
		}
		// a command that names no gated tool is not judged: neither refused nor resolved
		if !strings.Contains(c.cmd, "ghmerge") && (err != nil || len(urls) != 0) {
			t.Errorf("%s: names no gated tool, got urls=%v err=%v", c.name, urls, err)
		}
	}
}

// Generous bounds: the measured worst row took 0.2 s and 157 MiB of Sys on a
// 2-core host; a regression that parses a bomb in full overshoots both by far
// (parsing 4 MiB of nested sh -c allocated 2484 MiB).
const (
	bombMaxTime     = 5 * time.Second
	bombMaxAllocMiB = 1024
)
