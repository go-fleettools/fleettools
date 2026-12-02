package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	cli "github.com/go-fleettools/fleettools/internal/hcli"
)

// TestMain points HOME at an empty directory: the default sweep finds nothing.
func TestHomeIsIsolated(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil || !strings.Contains(filepath.Base(home), "quotaclaim-home-") {
		t.Fatalf("HOME is %q (%v), not the test's own", home, err)
	}
	if cfg, err := os.UserConfigDir(); err != nil || !strings.HasPrefix(cfg, home) && !strings.Contains(cfg, "quotaclaim-home-") {
		t.Fatalf("config dir %q (%v) is outside the test's HOME", cfg, err)
	}
	if _, _, err := run(t, "", "sweep"); err == nil {
		t.Fatal("the default sweep of an empty ~/.claude/projects must be unanswerable")
	}
}

// sweep counts a transcript it cannot open as unreadable and goes on.
func TestSweepCountsAnUnopenableTranscript(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no mode bits")
	}
	d := t.TempDir()
	proj := filepath.Join(d, "p")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(proj, "bad.jsonl")
	if err := os.WriteFile(bad, []byte("{}\n"), 0o000); err != nil {
		t.Fatal(err)
	}
	if f, err := os.Open(bad); err == nil {
		f.Close()
		t.Skip("the file opens anyway (root)")
	}
	good := filepath.Join(proj, "good.jsonl")
	if err := os.WriteFile(good, []byte(user(t, "u1", "go")+"\n"+assistant(t, "a1", claim)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, _, err := run(t, "", "sweep", d)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "transcripts 2, unreadable 1") || !strings.Contains(out, "refused 1") {
		t.Fatalf("sweep: %q", out)
	}
}

func TestJudgesOnlyTheTailOfATurn(t *testing.T) {
	old := maxTurnBytes
	maxTurnBytes = 200
	t.Cleanup(func() { maxTurnBytes = old })
	tr := turn{texts: []text{
		{"a0", "Opus is capped until Monday."},
		{"a1", strings.Repeat("All fine here. ", 20)},
		{"a2", "Sonnet is capped until Tuesday."},
	}}
	fs := tr.claims(nil)
	if len(fs) != 1 || fs[0].uuid != "a2" {
		t.Fatalf("want only the newest claim, got %+v", fs)
	}
	maxTurnBytes = 1 << 20
	if fs := tr.claims(nil); len(fs) != 2 {
		t.Fatalf("with room, both claims: %+v", fs)
	}
}

// The worst case of the hook: a turn of 64 MiB of text, judged in a bounded time
// and a bounded number of allocations.
func TestLargeTurnIsBounded(t *testing.T) {
	chunk := strings.Repeat("the build is green and the tests pass and Opus « a ", 1<<10) // ~52 KB
	mk := func(n int) turn {
		var texts []text
		for i := 0; i < n; i++ {
			texts = append(texts, text{"u", chunk})
		}
		return turn{texts: append(texts, text{"last", "Opus is capped until Monday."})}
	}
	// Wall time varies 20x between a laptop and a loaded CI runner, so the
	// bound is a ratio to a turn that just fits, and the allocation count.
	best := func(tr turn) (time.Duration, int) {
		d := time.Duration(1 << 62)
		n := 0
		for i := 0; i < 2; i++ {
			t0 := time.Now()
			n = len(tr.claims(nil))
			if e := time.Since(t0); e < d {
				d = e
			}
		}
		return d, n
	}
	fit := mk(maxTurnBytes/len(chunk) + 1)
	huge := mk(1 << 10) // ~52 MB
	df, nf := best(fit)
	dh, nh := best(huge)
	t.Logf("52 MB turn %v, a turn that fits %v (%d bytes judged at most)", dh, df, maxTurnBytes)
	if nf != 1 || nh != 1 {
		t.Fatalf("want the last claim, got %d and %d", nf, nh)
	}
	if dh > 4*df+100*time.Millisecond {
		t.Fatalf("judging took %v against %v for a turn that fits: the bound does not hold", dh, df)
	}
	af := testing.AllocsPerRun(1, func() { fit.claims(nil) })
	ah := testing.AllocsPerRun(1, func() { huge.claims(nil) })
	if ah > 2*af+1000 {
		t.Fatalf("%v allocations for a 52 MB turn against %v for one that fits", ah, af)
	}
}

func TestPruneSessions(t *testing.T) {
	dir := t.TempDir()
	old, fresh, other := filepath.Join(dir, "old.json"), filepath.Join(dir, "fresh.json"), filepath.Join(dir, "keep.txt")
	for _, p := range []string{old, fresh, other} {
		if err := os.WriteFile(p, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "d.json"), 0o755); err != nil {
		t.Fatal(err)
	}
	past := now().Add(-sessionMaxAge - time.Hour)
	for _, p := range []string{old, other} {
		if err := os.Chtimes(p, past, past); err != nil {
			t.Fatal(err)
		}
	}
	pruneSessions(dir, sessionMaxAge)
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Error("the old state file survived")
	}
	for _, p := range []string{fresh, other, filepath.Join(dir, "d.json")} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s was removed: %v", p, err)
		}
	}
	pruneSessions(filepath.Join(dir, "missing"), sessionMaxAge) // no panic
}

// A refusal prunes the old state of other sessions.
func TestHookPrunesOldSessions(t *testing.T) {
	state := redirectState(t)
	sess := filepath.Join(state, "sessions")
	if err := os.MkdirAll(sess, 0o755); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(sess, "stale.json")
	if err := os.WriteFile(stale, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	past := now().Add(-2 * sessionMaxAge)
	if err := os.Chtimes(stale, past, past); err != nil {
		t.Fatal(err)
	}
	// a CLEAN hook call prunes too: a refusal is rare
	p := write(t, t.TempDir(), user(t, "u1", "go"), assistant(t, "a1", "All good, the tests pass."))
	if out, _, _ := run(t, payload(p, "s9"), "--hook"); strings.Contains(out, `"block"`) {
		t.Fatalf("a clean reply was refused: %q", out)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Error("the stale session file survived a clean hook call")
	}
	if err := os.WriteFile(stale, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(stale, past, past); err != nil {
		t.Fatal(err)
	}
	p = write(t, t.TempDir(), user(t, "u1", "go"), assistant(t, "a1", claim))
	if out, _, _ := run(t, payload(p, "s9"), "--hook"); !strings.Contains(out, `"block"`) {
		t.Fatalf("no refusal: %q", out)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Error("the stale session file survived a refusal")
	}
}

// A Stop hook that exits 2 BLOCKS the reply: a missing --hook or a bad flag in
// settings.json once blocked every session of the machine (2026-11-29 19:20).
func TestInvocationErrorsNeverExitTwo(t *testing.T) {
	// A flag-less call allows (0) with a usage note; a real error is 1.
	for name, c := range map[string]struct {
		args []string
		want int
	}{
		"no flags":     {nil, 0},
		"unknown flag": {[]string{"--bogus"}, 1},
		"bad value":    {[]string{"--max-blocks=x"}, 1},
		"unknown verb": {[]string{"nope"}, 0},
		"no file":      {[]string{"--transcript", filepath.Join(t.TempDir(), "none")}, 1},
	} {
		var out, errb strings.Builder
		code := cli.StopHookStatus(cli.Drive(RootCmd(), c.args, &out, &errb))
		if code != c.want {
			t.Errorf("%s: exit %d, want %d (stderr %q)", name, code, c.want, errb.String())
		}
		if errb.Len() == 0 {
			t.Errorf("%s: silent: the transcript was unread and nothing says so", name)
		}
	}
}

// Under --hook a refused claim is the JSON decision and the status stays 0.
func TestHookRefusalStillBlocks(t *testing.T) {
	redirectState(t)
	p := write(t, t.TempDir(), user(t, "u1", "go"), assistant(t, "a1", claim))
	o, _, err := run(t, payload(p, "s7"), "--hook")
	if err != nil || !strings.Contains(o, `"block"`) {
		t.Fatalf("out=%q err=%v", o, err)
	}
}
