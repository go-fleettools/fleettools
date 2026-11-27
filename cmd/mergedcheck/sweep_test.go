package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func runSweep(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	c := RootCmd()
	c.SetOut(&out)
	c.SetErr(&out)
	c.SetArgs(args)
	err := c.Execute()
	return out.String(), err
}

func TestSweepCountsEveryTurn(t *testing.T) {
	dir := t.TempDir()
	// two turns: the earlier one claims a merge with no read (refused), the
	// last one reads it first (accepted).
	good := transcriptOf(t,
		step{command: "ghmerge go-x/y 5", output: "merged\n"},
		step{text: "PR #5 is merged."})
	if err := os.WriteFile(filepath.Join(dir, "a.jsonl"), []byte(good), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ignored.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := runSweep(t, "--sweep", dir, "--show")
	if err != nil {
		t.Fatalf("err=%v out=%s", err, out)
	}
	for _, want := range []string{"1 transcript(s)", "2 turn(s)", "2 with a merge claim", "1 refused", "0 unread", "REFUSED a.jsonl"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %s", want, out)
		}
	}
	if !strings.Contains(out, "CALL") && strings.Contains(out, "REFUSED") {
		// the refused earlier turn made no call; nothing to show
		t.Log("no CALL lines for a callless turn")
	}
	quiet, err := runSweep(t, "--sweep", dir)
	if err != nil || strings.Contains(quiet, "REFUSED") {
		t.Fatalf("without --show nothing is listed: err=%v out=%s", err, quiet)
	}
}

func TestSweepLastKeepsTheNewest(t *testing.T) {
	dir := t.TempDir()
	body := transcriptOf(t, step{text: "ok"})
	for _, n := range []string{"a", "b", "c"} {
		if err := os.WriteFile(filepath.Join(dir, n+".jsonl"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	out, err := runSweep(t, "--sweep", dir, "--last", "2")
	if err != nil || !strings.Contains(out, "2 transcript(s)") {
		t.Fatalf("err=%v out=%s", err, out)
	}
}

func TestSweepRefusesWhatItCannotRead(t *testing.T) {
	if _, err := runSweep(t, "--sweep", t.TempDir()); err == nil {
		t.Fatal("an empty directory is unanswerable, not zero refusals")
	}
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "d.jsonl"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := runSweep(t, "--sweep", dir); err == nil {
		t.Fatal("a directory named *.jsonl is not a transcript")
	}
}

func TestTurnsOfCallsBackForEachEarlierTurn(t *testing.T) {
	var seen []string
	last, saw, err := turnsOf(strings.NewReader(transcriptOf(t, step{text: "done"})), func(t turn) { seen = append(seen, t.text) })
	if err != nil || !saw || len(seen) != 1 || !strings.Contains(seen[0], "#1") {
		t.Fatalf("err=%v saw=%v seen=%q", err, saw, seen)
	}
	if !strings.Contains(last.text, "done") {
		t.Fatalf("last turn text %q", last.text)
	}
}

func TestSweepBadPatternAndUnreadableFile(t *testing.T) {
	if _, err := runSweep(t, "--sweep", filepath.Join(t.TempDir(), "[")); err == nil {
		t.Fatal("a directory that is a bad glob pattern is unanswerable")
	}
	dir := t.TempDir()
	p := filepath.Join(dir, "x.jsonl")
	if err := os.WriteFile(p, []byte(transcriptOf(t, step{text: "ok"})), 0o000); err != nil {
		t.Fatal(err)
	}
	if f, err := os.Open(p); err == nil {
		f.Close()
		t.Skip("the file is readable despite mode 000 (root)")
	}
	out, err := runSweep(t, "--sweep", dir)
	if err == nil || !strings.Contains(out, "1 unread") {
		t.Fatalf("an unread transcript must make the verdict unanswerable: err=%v out=%s", err, out)
	}
}
