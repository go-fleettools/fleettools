package main

import "testing"

// Round-11 review witnesses (not part of the PR).
const r11Head = "0123456789abcdef0123456789abcdef01234567"

func TestR11DocDrift(t *testing.T) {
	approve := "Reviewer-agent: opus — MERGE-OK on " + r11Head + "\nVerdict: MERGE-OK\n"
	cases := []struct {
		name, body string
		docSays    reviewVerdict
	}{
		// --help merge.go:93-95 and README: "In a comment whose line 1 approves the
		// head, a quoted verdict (block quote, table cell, closed fence) is no veto
		// either, unless it is bound to the head."
		{"quoted-older-round-in-approval", approve + "> Verdict: DEFECT at abcdef1\n", blocks}, // docs rewritten to the code's rule (witness had the round-7 text)
		// --help merge.go:92-93: "A verdict bound to ANOTHER commit (7 or more hex
		// digits that are not the head) is no veto".
		{"short-other-commit-defect", "Verdict: DEFECT at abcdef1\n", blocks}, // only a full 40-hex SHA is another commit
	}
	for _, c := range cases {
		got := verdictOf(c.body, r11Head)
		t.Logf("%s: code=%d doc=%d", c.name, got, c.docSays)
		if got != c.docSays {
			t.Errorf("%s: code says %d, the help/README say %d", c.name, got, c.docSays)
		}
	}
}

func TestR11MissedVetoes(t *testing.T) {
	for _, body := range []string{
		"Don’t merge this yet, I want to check the fold.", // macOS smart quote
		"Do **not** merge: the veto list is incomplete.",  // emphasis inside the phrase
		"Please hold off merging " + r11Head + ".",
		"NACK on " + r11Head,
		"> Ver*dict*: CHANGES",
	} {
		got := verdictOf(body, r11Head)
		t.Logf("%q -> %d", body, got)
		if got != blocks {
			t.Errorf("not a veto: %q -> %d", body, got)
		}
	}
}

func TestR11ApprovalStillAccepted(t *testing.T) {
	body := "Reviewer-agent: opus — MERGE-OK on " + r11Head + "\nVerdict: MERGE-OK\nReviewed-by: 1 agent, opus\n"
	if got := verdictOf(body, r11Head); got != approves {
		t.Fatalf("plain approval: %d", got)
	}
}
