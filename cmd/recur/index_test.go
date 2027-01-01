package main

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// index builds a hub of n plain rows followed by extra lines.
func index(n int, extra ...string) string {
	var b strings.Builder
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, "- [plain %d](plain.md): nothing to report\n\n", i)
	}
	for _, e := range extra {
		b.WriteString(e + "\n")
	}
	return b.String()
}

// corpus is a hub beside the memories its rows point at.
func corpus(t *testing.T, hub string) string {
	t.Helper()
	return mem(t, map[string]string{
		"hub.md":    hub,
		"child.md":  "Troisième récidive de x, mesurée le 12.\n",
		"other.md":  "It happened again.\n",
		"plain.md":  "Nothing repeated here.\n",
		"rows.md":   "- [child](child.md): récidive, seen from another index\n",
		ledgerName:  "récidive\n",
		"MEMORY.md": "récidive\n",
		"note.txt":  "récidive\n",
	})
}

// hubHits is how many lines of hub.md count as its own recurrence.
func hubHits(t *testing.T, hub string) int {
	t.Helper()
	return len(hitLines([]byte(hub), corpus(t, hub), "hub.md"))
}

// ⛔ #303: a fold SUMMARISES its child. The child is judged under its own name,
// so the row must not make the hub a lesson.
func TestAnIndexRowThatSummarisesAJudgedLessonIsDeferred(t *testing.T) {
	hub := index(minIndexRows, "- [⛔ child](child.md): 3e fois, résumé autrement")
	_, out, _ := drive(t, "--memory", corpus(t, hub))
	if strings.Contains(out, "hub recorded a recurrence") {
		t.Errorf("the row belongs to its child; got %q", out)
	}
	if !strings.Contains(out, "child recorded a recurrence") {
		t.Errorf("the child must still be judged; got %q", out)
	}
}

// Another fold into the hub must leave its fingerprint where it was.
func TestAFoldDoesNotMoveTheHubsFingerprint(t *testing.T) {
	own := "La troisième fois, c'est le hub lui-même qui le dit."
	before := index(minIndexRows, own)
	after := index(minIndexRows, own, "- [child](child.md): récidive, repliée ici")
	dir := corpus(t, before)
	a, okA := fingerprint([]byte(before), dir, "hub.md")
	b, okB := fingerprint([]byte(after), dir, "hub.md")
	if !okA || !okB || a != b {
		t.Errorf("fingerprint %q (%v) became %q (%v) after a fold", a, okA, b, okB)
	}
}

func TestIndexRows(t *testing.T) {
	for _, tc := range []struct {
		name, row string
		want      int
	}{
		{"markdown link", "- [c](child.md): 3e fois", 0},
		{"wikilink", "- [[child]]: 3e fois", 0},
		{"anchor", "- [c](child.md#top): 3e fois", 0},
		{"brackets in the title", "- [on:[push,pull_request] nu](child.md): 3e fois", 0},
		{"two judged links", "- [c](child.md): 3e fois; [o](other.md): récidive", 0},
		{"one of two links unjudged", "- [c](child.md): 3e fois; [p](plain.md): récidive", 1},
		{"prose", "C'est la troisième fois.", 1},
		{"prose that links a judged lesson", "3e fois, voir [c](child.md): encore", 1},
		{"target records nothing", "- [p](plain.md): 3e fois", 1},
		{"target absent", "- [m](missing.md): 3e fois", 1},
		{"target only has rows", "- [r](rows.md): 3e fois", 1},
		{"itself", "- [h](hub.md): 3e fois", 1},
		{"the ledger", "- [l](" + ledgerName + "): 3e fois", 1},
		{"MEMORY.md", "- [m](MEMORY.md): 3e fois", 1},
		{"not a memory", "- [n](note.txt): 3e fois", 1},
		{"URL", "- [u](https://example.org/child.md): 3e fois", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The prose line keeps "itself" honest: the hub does record one.
			const own = "Le hub a sa propre récidive."
			if got := hubHits(t, index(minIndexRows+5, own, tc.row)) - 1; got != tc.want {
				t.Errorf("%q counted %d time(s), want %d", tc.row, got, tc.want)
			}
		})
	}
}

// A path that climbs out of the directory is refused although the file it names
// exists and records a recurrence.
func TestAnIndexRowCannotPointOutsideTheDirectory(t *testing.T) {
	hub := index(minIndexRows, "- [c](../"+"DIR/child.md): 3e fois")
	dir := corpus(t, hub)
	hub = strings.ReplaceAll(hub, "DIR", filepath.Base(dir))
	if got := len(hitLines([]byte(hub), dir, "hub.md")); got != 1 {
		t.Errorf("counted %d, want 1", got)
	}
}

// Both halves of the shape, at their exact edge.
func TestWhatMakesAFileAnIndex(t *testing.T) {
	prose := func(n int) []string {
		return strings.Split(strings.Repeat("a line of prose\n", n-1)+"a line of prose", "\n")
	}
	for _, tc := range []struct {
		name string
		body string
		want bool
	}{
		{"enough rows", index(minIndexRows), true},
		{"one row short", index(minIndexRows - 1), false},
		{"exactly two thirds", index(30, prose(15)...), true},
		{"just under two thirds", index(30, prose(16)...), false},
		{"declared, not shaped", "---\nmetadata:\n  node_type: index\n---\n- [[child]]: récidive ×3 ici\n", false},
		{"empty", "", false},
	} {
		if got := isIndex([]byte(tc.body)); got != tc.want {
			t.Errorf("%s: isIndex = %v, want %v", tc.name, got, tc.want)
		}
	}
}
