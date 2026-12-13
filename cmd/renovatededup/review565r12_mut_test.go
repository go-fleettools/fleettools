package main

// Round 12: tests that kill the four mutants a first sweep left alive.

import (
	"strings"
	"testing"
)

// An oversize body whose first non-blank line is a Reviewer-agent line is a
// verdict attempt that is not read: it blocks, whatever the line says.
func TestR12OversizeVerdictBehindBlankBlocks(t *testing.T) {
	for _, lead := range []string{"\n", " ", "\xef\xbb\xbf", "\r\n"} {
		body := lead + "Reviewer-agent: OK\n" + strings.Repeat("x", maxReviewBody)
		if got := verdictOf(body, headSHA); got != blocks {
			t.Errorf("verdictOf(oversize, lead %q) = %v, want blocks", lead, got)
		}
	}
}

// An oversize body is never folded and parsed line by line: agentLineBlocks
// answers false without reading it (gateVeto refuses it when it names the head).
func TestR12AgentLineBlocksSkipsOversize(t *testing.T) {
	body := "intro\nReviewer-agent: opus — DEFECT on " + headSHA + "\n" + strings.Repeat("x", maxReviewBody)
	if agentLineBlocks(body, headSHA) {
		t.Errorf("agentLineBlocks read an oversize body")
	}
	small := "intro\nReviewer-agent: opus — DEFECT on " + headSHA + "\n"
	if !agentLineBlocks(small, headSHA) {
		t.Errorf("agentLineBlocks missed a DEFECT line of a small body")
	}
}

// A page that is not JSON is refused as such, not as a null list.
func TestR12MalformedPageIsNamed(t *testing.T) {
	w := &secSrv{rawComments: `{"x"`}
	code, out := w.drive(t)
	w.judge(t, code, out)
	if !strings.Contains(out, "answer is not what was asked for") {
		t.Errorf("malformed page not named (exit %d):\n%s", code, out)
	}
}

// An approving comment of the account without an html_url cannot be cited.
func TestR12ApprovalWithoutURLVetoes(t *testing.T) {
	c := srvComment(0, summary(headSHA, "opus", "MERGE-OK"), "t0", "t0")
	c["html_url"] = ""
	w := &secSrv{comments: []map[string]any{c}}
	code, out := w.drive(t)
	w.judge(t, code, out)
	if !strings.Contains(out, "comment without a url") {
		t.Errorf("no url not named (exit %d):\n%s", code, out)
	}
}
