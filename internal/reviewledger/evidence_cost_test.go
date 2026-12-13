package reviewledger

import (
	"strings"
	"testing"
)

// The command is parsed ONCE (parseCommand); evidenceErr is handed those calls
// and never parses. A command that cannot be parsed is therefore refused by
// parseCommand with calls' own error before evidenceErr is reached, and
// evidenceErr has no parse error to place.
func TestAParseErrorIsRefusedByTheOneParse(t *testing.T) {
	const bad = `ghmerge o/r 7 --review ` + dynURL + ` "unclosed`
	cs, invs, perr := parseCommand(bad)
	if perr == nil || cs != nil || invs != nil {
		t.Fatalf("parseCommand of an unparsable command = %v, %v, %v, want no calls and the parse error", cs, invs, perr)
	}
	_, _, err := ReviewURLs(bad)
	if err == nil || err.Error() != perr.Error() {
		t.Errorf("ReviewURLs of an unparsable command with evidence = %v, want the parse error %q", err, perr)
	}
	// With no calls at all (a command too long to be judged returns none) the
	// data evidence counts nothing, so evidence is outside and refused.
	if err := evidenceErr(bad, nil, nil); err == nil || !strings.Contains(err.Error(), "outside the arguments") {
		t.Errorf("evidence with no calls = %v, want a refusal", err)
	}
}

// A command without review evidence is judged by counting it alone: the count
// of the data calls is skipped (evidence.go, `total == 0`). The result is the
// same either way, so the skip is observable only as allocations, which are
// exact under load: evidenceErr must allocate no more than the count it starts
// with, while the same command with evidence in a data position allocates more.
func TestEvidenceErrSkipsTheCountWithoutEvidence(t *testing.T) {
	const none = `echo "$(true) $(false)" | cat; for f in a b c; do ls "$f"; done`
	csNone, _, err := parseCommand(none)
	if err != nil {
		t.Fatal(err)
	}
	if err := evidenceErr(none, csNone, nil); err != nil {
		t.Fatalf("no evidence must pass: %v", err)
	}
	count := testing.AllocsPerRun(50, func() { evidenceCount(none) })
	got := testing.AllocsPerRun(50, func() { _ = evidenceErr(none, csNone, nil) })
	if got != count {
		t.Errorf("evidenceErr allocates %v, the bare count %v: the count of the calls was not skipped", got, count)
	}

	const with = `echo "$(true) $(false)" | cat; grep --review https://github.com/o/r/pull/7#issuecomment-9 notes.md`
	csWith, _, err := parseCommand(with)
	if err != nil {
		t.Fatal(err)
	}
	withCount := testing.AllocsPerRun(50, func() { evidenceCount(with) })
	withErr := testing.AllocsPerRun(50, func() { _ = evidenceErr(with, csWith, nil) })
	if withErr <= withCount {
		t.Errorf("control: with evidence evidenceErr allocates %v, not more than the count %v", withErr, withCount)
	}
}
