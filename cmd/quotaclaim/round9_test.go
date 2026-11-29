package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/go-fleettools/fleettools/internal/cli"
	"github.com/go-fleettools/fleettools/internal/quotapat"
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
	var texts []text
	for i := 0; i < 1<<10; i++ { // ~52 MB
		texts = append(texts, text{"u", chunk})
	}
	texts = append(texts, text{"last", "Opus is capped until Monday."})
	tr := turn{texts: texts}
	t0 := time.Now()
	fs := tr.claims(nil)
	d := time.Since(t0)
	t.Logf("%d MB turn judged in %v (%d bytes judged at most)", len(chunk)>>10, d, maxTurnBytes)
	if len(fs) != 1 {
		t.Fatalf("want the last claim, got %d", len(fs))
	}
	if d > 10*time.Second {
		t.Fatalf("judging took %v: the bound does not hold", d)
	}
	allocs := testing.AllocsPerRun(1, func() { tr.claims(nil) })
	if allocs > 2e6 {
		t.Fatalf("%v allocations for a bounded turn", allocs)
	}
	_ = quotapat.MaxText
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
	p := write(t, t.TempDir(), user(t, "u1", "go"), assistant(t, "a1", claim))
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
	for name, args := range map[string][]string{
		"no flags":     nil,
		"unknown flag": {"--bogus"},
		"bad value":    {"--max-blocks=x"},
		"unknown verb": {"nope"},
		"no file":      {"--transcript", filepath.Join(t.TempDir(), "none")},
	} {
		var out, errb strings.Builder
		code := cli.StopHookStatus(cli.Drive(RootCmd(), args, &out, &errb))
		if code != 1 {
			t.Errorf("%s: exit %d, want 1 (stderr %q)", name, code, errb.String())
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
