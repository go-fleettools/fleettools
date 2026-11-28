package main

import (
	"testing"
	"time"
)

// ⛔ THE GAP: --pretool ALLOWED every call whose own tool_use had not reached the
// transcript within toolWait, whatever the transcript already held. The text of
// the turn can be on disk, unstamped and shown to the user, while its tool_use
// is still in flight (measured lag: max 4.7 s against a 3 s cap), and the first
// tool call then went through without a refusal. The same hole opened for a
// payload that names no tool_use_id.
//
// A turn the disk already shows to hold text, none of it stamped, is judged
// even when the transcript cannot be known complete: the refusal is bounded per
// turn, so the cost of being wrong is one extra stamped line. A turn with no
// text on disk still allows, because it may simply not have landed.
func TestPretoolDeniesUnstampedTextWhenTheToolUseNeverLands(t *testing.T) {
	saved := toolWait
	toolWait = 200 * time.Millisecond
	t.Cleanup(func() { toolWait = saved })
	p := transcript(t, turnUUID("t1", "go"), assistantText("a1", "I'm looking at it now."))
	stdout, _ := pretoolWithID(t, p, "lag-unstamped", "toolu_in_flight")
	ok, d := denied(t, stdout)
	if !ok {
		t.Fatalf("unstamped text on disk, tool_use in flight: allowed, want deny; got %q", stdout)
	}
	if r := d.HookSpecificOutput.PermissionDecisionReason; r == "" {
		t.Errorf("the deny carries no reason")
	}
}

func TestPretoolDeniesUnstampedTextWhenThePayloadHasNoToolUseID(t *testing.T) {
	p := transcript(t, turnUUID("t1", "go"), assistantText("a1", "no stamp here"))
	stdout, _ := pretoolWithID(t, p, "noid-unstamped", "")
	if ok, _ := denied(t, stdout); !ok {
		t.Fatalf("unstamped text on disk, no tool_use_id: allowed, want deny; got %q", stdout)
	}
}

// The other half of the invariant: when the text on disk IS stamped, being
// unable to see the tool_use must still allow.
func TestPretoolAllowsStampedTextWhenTheToolUseNeverLands(t *testing.T) {
	saved := toolWait
	toolWait = 200 * time.Millisecond
	t.Cleanup(func() { toolWait = saved })
	p := transcript(t, turnUUID("t1", "go"), assistantText("a1", stamp(clock)+"\n\nlooking"))
	stdout, _ := pretoolWithID(t, p, "lag-stamped", "toolu_in_flight")
	if ok, _ := denied(t, stdout); ok {
		t.Fatalf("stamped text, tool_use in flight: want allow, got %q", stdout)
	}
}
