package reviewledger

import (
	"testing"
)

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
