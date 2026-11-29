package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Mutation-sweep gaps of round 8.

// noUUID is an assistant entry without a uuid.
func noUUID(t *testing.T, s string) string {
	return line(t, map[string]any{"type": "assistant", "message": map[string]any{"role": "assistant",
		"content": []map[string]any{{"type": "text", "text": s}}}})
}

func fillers(t *testing.T, n int) []string {
	var ls []string
	for i := 0; i < n; i++ {
		ls = append(ls, assistant(t, fmt.Sprintf("f%d", i), strings.Repeat("z", 200)))
	}
	return ls
}

// The tail window grows, and a grown window is cut at a line start: the turn
// is found within a cap far below the size of the file.
func TestRound8WindowCutAtALineStart(t *testing.T) {
	oldW, oldM := firstWindow, maxTailBytes
	firstWindow, maxTailBytes = 300, 2000
	defer func() { firstWindow, maxTailBytes = oldW, oldM }()
	ls := append(fillers(t, 30), user(t, "u1", "go"), assistant(t, "a1", claim))
	p := write(t, t.TempDir(), ls...)
	got, err := lastTurnOfFile(p)
	if err != nil || got.anchor != "u1" || len(got.claims(nil)) != 1 {
		t.Fatalf("%+v %v", got, err)
	}
}

// The first line of a window is a cut line even when its tail parses: it is
// never read.
func TestRound8WindowDropsTheCutLine(t *testing.T) {
	last := user(t, "u9", "x")
	ls := append(fillers(t, 3), user(t, "u1", "go"), assistant(t, "a1", claim), "JUNKJUNKJUNKJUNK"+last)
	oldW := firstWindow
	firstWindow = int64(len(last) + 1)
	defer func() { firstWindow = oldW }()
	p := write(t, t.TempDir(), ls...)
	got, err := lastTurnOfFile(p)
	if err != nil || got.anchor != "u1" {
		t.Fatalf("the cut line was read: %+v %v", got, err)
	}
}

// A state with no anchor is not the state of a partial turn.
func TestRound8StateWithoutAnchorIsNotAPartialTurn(t *testing.T) {
	dir := redirectState(t)
	sess := filepath.Join(dir, "sessions")
	if err := os.MkdirAll(sess, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sess, "sp.json"), []byte(`{"anchor":"","refusals":2}`), 0o600); err != nil {
		t.Fatal(err)
	}
	p := write(t, t.TempDir(), assistant(t, "a1", claim))
	out, _, _ := run(t, payload(p, "sp"), "--hook")
	if !strings.Contains(out, `"block"`) {
		t.Fatalf("a partial turn inherited the count of an anchorless state: %q", out)
	}
}

// An entry without a uuid is refused once: its sentence is what is remembered,
// and a different sentence is still judged.
func TestRound8UUIDLessEntriesAreRememberedBySentence(t *testing.T) {
	redirectState(t)
	d := t.TempDir()
	ls := []string{user(t, "u1", "go"), noUUID(t, claim)}
	blocked := func(ls []string) bool {
		out, _, _ := run(t, payload(write(t, d, ls...), "sn"), "--hook")
		return strings.Contains(out, `"block"`)
	}
	if !blocked(ls) {
		t.Fatal("first claim not refused")
	}
	if blocked(ls) {
		t.Fatal("the same sentence was refused again")
	}
	ls = append(ls, noUUID(t, "Opus a atteint sa limite hebdomadaire."))
	if !blocked(ls) {
		t.Fatal("a new sentence of an entry without uuid was not judged")
	}
}

func TestRound8DenyLineKeepsTheFirstUUID(t *testing.T) {
	fs := []finding{{uuid: ""}, {uuid: "b"}, {uuid: "c"}}
	if got := string(denyLine("s", "t", fs)); !strings.Contains(got, `"uuid":"b"`) {
		t.Fatalf("%s", got)
	}
}

func TestRound8SweepCountsTurnsWithText(t *testing.T) {
	d := t.TempDir()
	sub := filepath.Join(d, "proj")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, sub, user(t, "u1", "go"), assistant(t, "a1", "Done."), user(t, "u2", "again"))
	out, _, err := run(t, "", "sweep", d)
	if err != nil || !strings.Contains(out, "with text 1,") {
		t.Fatalf("%q %v", out, err)
	}
}
