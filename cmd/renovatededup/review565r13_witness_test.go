package main

// Round 13 witnesses (adversarial review of #565 at 146cb15). Each test drives
// the real command through the real ghclient against the round-12 httptest
// server. The two first fail at 146cb15 (the pull request is merged); the others
// pin the association rule that fixes them.
//
// Residual, tracked by #574 and not fixed here: the approval is accepted from the
// account that opened the pull request, so one comment of that account written by
// hand in the exact line-1 shape is an approval. No test pins it.

import (
	"strings"
	"testing"
)

func other(m map[string]any, login, assoc string) map[string]any {
	m["user"] = map[string]string{"login": login}
	if assoc != "-" {
		m["author_association"] = assoc
	}
	return m
}

func changeRequest(commit, login, assoc string) map[string]any {
	r := map[string]any{
		"body": "", "html_url": "https://x/r/1", "node_id": "R1", "state": "CHANGES_REQUESTED",
		"commit_id": commit, "user": map[string]string{"login": login},
	}
	if assoc != "-" {
		r["author_association"] = assoc
	}
	return r
}

func approvalOnly() []map[string]any {
	return []map[string]any{srvComment(0, summary(headSHA, "opus", "MERGE-OK"), "t0", "t0")}
}

// R13-1. The only independent review on the head is a CHANGES_REQUESTED by a
// collaborator; the approval is the pull request author's own account.
func TestR13ACollaboratorsChangeRequestOnTheHeadVetoes(t *testing.T) {
	w := &secSrv{comments: approvalOnly(), reviews: []map[string]any{changeRequest(headSHA, "alice", "COLLABORATOR")}}
	code, out := w.drive(t)
	requireVeto(t, w, code, out, "review of another account")
}

// requireVeto asserts the refusal itself: a non-zero exit, no merge, and the
// reason the command names.
func requireVeto(t *testing.T, w *secSrv, code int, out, reason string) {
	t.Helper()
	if len(w.ghmerge) > 0 {
		t.Errorf("merged (exit %d), ghmerge %v\n%s", code, w.ghmerge, out)
	}
	if code == 0 {
		t.Errorf("exit 0, want a refusal\n%s", out)
	}
	if !strings.Contains(out, reason) {
		t.Errorf("output does not name %q\n%s", reason, out)
	}
}

// R13-2. The repository owner writes a DEFECT verdict on the head.
func TestR13AnOwnersDefectVerdictOnTheHeadVetoes(t *testing.T) {
	owner := other(srvComment(1, headSHA+"\nVerdict: DEFECT at "+headSHA+"\n", "t1", "t1"), "the-owner", "OWNER")
	w := &secSrv{comments: append(approvalOnly(), owner)}
	code, out := w.drive(t)
	requireVeto(t, w, code, out, "comment of another account")
}

func TestR13EveryPushingAssociationVetoes(t *testing.T) {
	for _, assoc := range []string{"OWNER", "MEMBER", "COLLABORATOR", "-", "SOMETHING-NEW"} {
		w := &secSrv{comments: approvalOnly(), reviews: []map[string]any{changeRequest(headSHA, "alice", assoc)}}
		code, out := w.drive(t)
		if len(w.ghmerge) > 0 {
			t.Errorf("association %q: merged (exit %d)\n%s", assoc, code, out)
		}
	}
}

func TestR13ReviewBodyDefectOfACollaboratorVetoes(t *testing.T) {
	r := changeRequest(headSHA, "alice", "MEMBER")
	r["state"] = "COMMENTED"
	r["body"] = headSHA + "\nVerdict: DEFECT at " + headSHA + "\n"
	w := &secSrv{comments: approvalOnly(), reviews: []map[string]any{r}}
	code, out := w.drive(t)
	w.judge(t, code, out)
}

func TestR13InlineDefectOfACollaboratorVetoes(t *testing.T) {
	c := other(srvComment(2, headSHA+"\nVerdict: DEFECT at "+headSHA+"\n", "t1", "t1"), "alice", "COLLABORATOR")
	w := &secSrv{comments: approvalOnly(), inline: []map[string]any{c}}
	code, out := w.drive(t)
	w.judge(t, code, out)
}

// Anyone else on a public repository cannot stall a merge.
func TestR13StrangersAreIgnored(t *testing.T) {
	for _, assoc := range []string{"CONTRIBUTOR", "FIRST_TIMER", "FIRST_TIME_CONTRIBUTOR", "NONE", "MANNEQUIN"} {
		defect := headSHA + "\nVerdict: DEFECT at " + headSHA + "\n"
		inl := other(srvComment(3, defect, "t1", "t1"), "eve", assoc)
		cmt := other(srvComment(1, defect, "t1", "t1"), "eve", assoc)
		rev := changeRequest(headSHA, "eve", assoc)
		bod := changeRequest(headSHA, "eve", assoc)
		bod["state"], bod["body"] = "COMMENTED", defect
		w := &secSrv{comments: append(approvalOnly(), cmt), inline: []map[string]any{inl},
			reviews: []map[string]any{rev, bod}}
		code, out := w.drive(t)
		if len(w.ghmerge) == 0 {
			t.Errorf("association %s: a stranger stalled the merge (exit %d)\n%s", assoc, code, out)
		}
	}
}

// Round 14 inverted this test: a change request on an older commit stays in
// force until dismissed or superseded by the same reviewer, so it vetoes.
func TestR13ChangeRequestOnAnOlderCommitIsNotAVeto(t *testing.T) {
	w := &secSrv{comments: approvalOnly(), reviews: []map[string]any{changeRequest("1111111111111111111111111111111111111111", "alice", "OWNER")}}
	code, out := w.drive(t)
	requireVeto(t, w, code, out, "review of another account")
}
