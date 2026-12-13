package reviewledger

import (
	"strings"
	"testing"
)

// dataEvidence on a command whose parse fails counts nothing (calls returns no
// calls with its error), and the command is refused whole by calls itself.
func TestDataEvidenceOnAParseError(t *testing.T) {
	const bad = `ghmerge o/r 7 --review ` + dynURL + ` "unclosed`
	n, derr := dataEvidence(bad)
	if n != 0 || derr == nil {
		t.Errorf("dataEvidence of an unparsable command = %d, %v, want 0 and the parse error", n, derr)
	}
	// evidenceErr names the parse failure in its refusal.
	err := evidenceErr(bad, nil)
	if err == nil || !strings.Contains(err.Error(), "cannot be parsed to place it") || !strings.Contains(err.Error(), derr.Error()) {
		t.Errorf("evidenceErr of an unparsable command with evidence = %v, want a refusal naming the parse error %q", err, derr)
	}
	if _, _, err := ReviewURLs(bad); err == nil {
		t.Error("an unparsable command naming a gate is not refused")
	}
}

// A command without review evidence is judged by counting it alone: the shell
// parse in dataEvidence is skipped (evidence.go, `total == 0`). The result is
// the same either way, so the skip is observable only as allocations, which
// are exact under load: evidenceErr must allocate no more than the count it
// starts with, while the same command with evidence in a data position
// (and so a parse) allocates more.
func TestEvidenceErrSkipsTheParseWithoutEvidence(t *testing.T) {
	const none = `echo "$(true) $(false)" | cat; for f in a b c; do ls "$f"; done`
	if err := evidenceErr(none, nil); err != nil {
		t.Fatalf("no evidence must pass: %v", err)
	}
	count := testing.AllocsPerRun(50, func() { evidenceCount(none) })
	got := testing.AllocsPerRun(50, func() { _ = evidenceErr(none, nil) })
	if got != count {
		t.Errorf("evidenceErr allocates %v, the bare count %v: the parse was not skipped", got, count)
	}

	const with = `echo "$(true) $(false)" | cat; echo --review https://github.com/o/r/pull/7#issuecomment-9`
	withCount := testing.AllocsPerRun(50, func() { evidenceCount(with) })
	withErr := testing.AllocsPerRun(50, func() { _ = evidenceErr(with, nil) })
	if withErr <= withCount {
		t.Errorf("control: with evidence evidenceErr allocates %v, not more than the count %v", withErr, withCount)
	}
}
