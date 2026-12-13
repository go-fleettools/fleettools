package main

// Round 14 (adversarial review of #565 at 4c8d0e3). A CHANGES_REQUESTED review
// stays in force across later pushes until it is dismissed or the same reviewer
// submits a newer review, so another account that can push vetoes with its LATEST
// APPROVED / CHANGES_REQUESTED / DISMISSED review, whatever its commit. COMMENTED
// reviews do not supersede.

import (
	"strings"
	"testing"
)

func reviewBy(login, state, commit string) map[string]any {
	r := changeRequest(commit, login, "COLLABORATOR")
	r["state"] = state
	return r
}

// R14-1 (ported witness). The change request is on an earlier head and carries
// prose outside the frozen word list.
func TestR14StandingChangeRequestOnAnEarlierHeadVetoes(t *testing.T) {
	cr := changeRequest(secOldSHA, "alice", "COLLABORATOR")
	cr["body"] = "Please keep the 1.x range here; consumers still pin it."
	w := &secSrv{commits: []string{secOldSHA, headSHA}, comments: approvalOnly(), reviews: []map[string]any{cr}}
	code, out := w.drive(t)
	w.judge(t, code, out)
	requireVeto(t, w, code, out, "review of another account")
}

// R14-1 (ported witness), empty body: the state is the whole veto.
func TestR14StandingEmptyChangeRequestOnAnEarlierHeadVetoes(t *testing.T) {
	w := &secSrv{commits: []string{secOldSHA, headSHA}, comments: approvalOnly(),
		reviews: []map[string]any{changeRequest(secOldSHA, "alice", "MEMBER")}}
	code, out := w.drive(t)
	w.judge(t, code, out)
	requireVeto(t, w, code, out, "review of another account")
}

func TestR14ChangeRequestOnAnOlderCommitStillVetoes(t *testing.T) {
	w := &secSrv{comments: approvalOnly(), reviews: []map[string]any{
		reviewBy("alice", "CHANGES_REQUESTED", "1111111111111111111111111111111111111111")}}
	code, out := w.drive(t)
	requireVeto(t, w, code, out, "review of another account")
}

func TestR14LaterApprovedFromTheSameReviewerLiftsTheVeto(t *testing.T) {
	w := &secSrv{comments: approvalOnly(), reviews: []map[string]any{
		reviewBy("alice", "CHANGES_REQUESTED", secOldSHA), reviewBy("Alice", "APPROVED", headSHA)}}
	code, out := w.drive(t)
	if len(w.ghmerge) == 0 {
		t.Errorf("a later APPROVED did not lift the veto (exit %d)\n%s", code, out)
	}
}

func TestR14LaterDismissedFromTheSameReviewerLiftsTheVeto(t *testing.T) {
	w := &secSrv{comments: approvalOnly(), reviews: []map[string]any{
		reviewBy("alice", "CHANGES_REQUESTED", secOldSHA), reviewBy("alice", "DISMISSED", secOldSHA)}}
	code, out := w.drive(t)
	if len(w.ghmerge) == 0 {
		t.Errorf("a later DISMISSED did not lift the veto (exit %d)\n%s", code, out)
	}
}

func TestR14LaterCommentedDoesNotLiftTheVeto(t *testing.T) {
	w := &secSrv{comments: approvalOnly(), reviews: []map[string]any{
		reviewBy("alice", "CHANGES_REQUESTED", secOldSHA), reviewBy("alice", "COMMENTED", headSHA)}}
	code, out := w.drive(t)
	requireVeto(t, w, code, out, "review of another account")
}

// Another reviewer's approval does not lift alice's change request.
func TestR14AnotherReviewersApprovalDoesNotLiftTheVeto(t *testing.T) {
	w := &secSrv{comments: approvalOnly(), reviews: []map[string]any{
		reviewBy("alice", "CHANGES_REQUESTED", secOldSHA), reviewBy("bob", "APPROVED", headSHA)}}
	code, out := w.drive(t)
	requireVeto(t, w, code, out, "review of another account")
}

// A stranger's standing change request is ignored, as on the head.
func TestR14StrangersStandingChangeRequestIsIgnored(t *testing.T) {
	r := changeRequest(secOldSHA, "eve", "NONE")
	w := &secSrv{comments: approvalOnly(), reviews: []map[string]any{r}}
	code, out := w.drive(t)
	if len(w.ghmerge) == 0 || strings.Contains(out, "NO-REVIEW") {
		t.Errorf("a stranger stalled the merge (exit %d)\n%s", code, out)
	}
}
