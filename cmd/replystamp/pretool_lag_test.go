package main

import (
	"strings"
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

// ⛔ A usage-limit notice is shown to the user but is not the turn's reply: it
// must not count as visible text, or the in-flight first tool call is denied
// when the session has no requests left to retry.
func TestPretoolAllowsWhenTheOnlyTextIsAUsageLimitNotice(t *testing.T) {
	saved := toolWait
	toolWait = 200 * time.Millisecond
	t.Cleanup(func() { toolWait = saved })
	p := transcript(t, turnUUID("t1", "go"),
		apiErrorText("a1", "You've hit your 5-hour limit · resets 8:50pm (Europe/Paris)"))
	stdout, _ := pretoolWithID(t, p, "lag-apierror", "toolu_in_flight")
	if ok, _ := denied(t, stdout); ok {
		t.Fatalf("usage-limit notice is not visible text, tool_use in flight: want allow, got %q", stdout)
	}
}

// The deny must name the UNSTAMPED FIRST TEXT, not the generic no-text reason.
func requireUnstampedTextReason(t *testing.T, stdout string) {
	t.Helper()
	ok, d := denied(t, stdout)
	if !ok {
		t.Fatalf("want deny, got %q", stdout)
	}
	r := d.HookSpecificOutput.PermissionDecisionReason
	if !strings.Contains(r, "This turn's first text") {
		t.Errorf("deny reason does not cite the unstamped first text: %q", r)
	}
	if strings.Contains(r, "has written no text yet") {
		t.Errorf("deny reason is the generic no-text one: %q", r)
	}
}

func TestPretoolUnstampedDenyReasonIsTheTextReason(t *testing.T) {
	saved := toolWait
	toolWait = 200 * time.Millisecond
	t.Cleanup(func() { toolWait = saved })
	p := transcript(t, turnUUID("t1", "go"), assistantText("a1", "I'm looking at it now."))
	stdout, _ := pretoolWithID(t, p, "reason-lag", "toolu_in_flight")
	requireUnstampedTextReason(t, stdout)
	p = transcript(t, turnUUID("t1", "go"), assistantText("a1", "no stamp here"))
	stdout, _ = pretoolWithID(t, p, "reason-noid", "")
	requireUnstampedTextReason(t, stdout)
}

// ⛔ The clock is the ENTRY's timestamp, not now(): a stamp that matches its own
// entry is fresh whatever the hour of the judgement, and one that does not is
// stale, in the deny window (tool_use in flight) too.
func TestPretoolDenyWindowJudgesAgainstTheEntryTimestamp(t *testing.T) {
	saved := toolWait
	toolWait = 200 * time.Millisecond
	t.Cleanup(func() { toolWait = saved })
	old := clock.Add(-48 * time.Hour)

	p := transcript(t, turnUUID("t1", "go"), stampedAt("a1", stamp(old)+"\n\nlooking", clock))
	stdout, _ := pretoolWithID(t, p, "ts-stale", "toolu_in_flight")
	ok, d := denied(t, stdout)
	if !ok {
		t.Fatalf("stamp 48 h off its entry timestamp: want deny, got %q", stdout)
	}
	if r := d.HookSpecificOutput.PermissionDecisionReason; !strings.Contains(r, "stale stamp") {
		t.Errorf("deny reason is not the stale one: %q", r)
	}

	p = transcript(t, turnUUID("t1", "go"), stampedAt("a1", stamp(old)+"\n\nlooking", old))
	stdout, _ = pretoolWithID(t, p, "ts-fresh", "toolu_in_flight")
	if ok, _ := denied(t, stdout); ok {
		t.Fatalf("stamp matching its own entry timestamp: want allow, got %q", stdout)
	}
}
