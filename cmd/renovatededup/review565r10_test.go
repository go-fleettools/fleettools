package main

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

// Finding 8: REST created_at/updated_at stop at the second, so an approval edited
// in the second of its posting looks unedited. IssueComment.lastEditedAt
// (GraphQL, https://docs.github.com/en/graphql/reference/issues) is null until
// the body is edited; the merge asks it for every approval it would use, and
// fails closed when the answer is anything but a readable null.
var r10Args = []string{"--orgs", "acme", "--max", "5", "--review-from-comments"}

func TestR10ASameSecondEditIsSeenThroughLastEditedAt(t *testing.T) {
	w := reviewWorld(summary(headSHA, "a", "MERGE-OK"))
	w.gqlEdited = map[string]string{"N0": "2026-12-12T18:00:00Z"} // REST timestamps still agree
	code, out, _ := w.drive(t, r10Args...)
	if code != 2 || w.merged() != 0 || !strings.Contains(out, "NO-REVIEW") {
		t.Fatalf("same-second edit: exit %d, merged %d\n%s", code, w.merged(), out)
	}
	if !slices.Equal(w.gqlCalls, []string{"N0"}) {
		t.Errorf("GraphQL asked about %v, want [N0]", w.gqlCalls)
	}
}

func TestR10AnUneditedApprovalIsAskedAboutOnceAndMerges(t *testing.T) {
	w := reviewWorld(summary(headSHA, "a", "MERGE-OK"))
	code, out, _ := w.drive(t, r10Args...)
	if code != 0 || w.merged() != 1 || !slices.Equal(w.gqlCalls, []string{"N0"}) {
		t.Fatalf("exit %d, merged %d, asked %v\n%s", code, w.merged(), w.gqlCalls, out)
	}
}

// Round 12: an edited comment of the account vetoes, whatever it says now; an
// older unedited approval does not take its place.
func TestR10AnEditedApprovalBesideAnOlderOneVetoes(t *testing.T) {
	w := reviewWorld(summary(headSHA, "a", "MERGE-OK"), summary(headSHA, "b", "MERGE-OK"))
	w.gqlEdited = map[string]string{"N1": "2026-12-12T18:00:00Z"}
	code, out, _ := w.drive(t, r10Args...)
	if code != 2 || w.merged() != 0 || !strings.Contains(out, "edited comment") {
		t.Fatalf("exit %d, review %q, asked %v\n%s", code, reviewArg(w), w.gqlCalls, out)
	}
}

func TestR10AnUnreadableAnswerNeverApproves(t *testing.T) {
	for name, set := range map[string]func(*mergeWorld){
		"transport error": func(w *mergeWorld) { w.gqlErr = errors.New("boom") },
		"not json":        func(w *mergeWorld) { w.gqlRaw = `<html>` },
		"errors member": func(w *mergeWorld) {
			w.gqlRaw = `{"errors":[{"message":"x"}],"data":{"node":{"__typename":"IssueComment","lastEditedAt":null}}}`
		},
		"error beside a clean body": func(w *mergeWorld) {
			w.gqlErr = errors.New("boom")
			w.gqlRaw = `{"data":{"node":{"__typename":"IssueComment","lastEditedAt":null}}}`
		},
		"errors of the wrong type": func(w *mergeWorld) {
			w.gqlRaw = `{"errors":"x","data":{"node":{"__typename":"IssueComment","lastEditedAt":null}}}`
		},
		"null node":            func(w *mergeWorld) { w.gqlRaw = `{"data":{"node":null}}` },
		"no data":              func(w *mergeWorld) { w.gqlRaw = `{}` },
		"another type":         func(w *mergeWorld) { w.gqlRaw = `{"data":{"node":{"__typename":"Issue","lastEditedAt":null}}}` },
		"field absent":         func(w *mergeWorld) { w.gqlRaw = `{"data":{"node":{"__typename":"IssueComment"}}}` },
		"no node id":           func(w *mergeWorld) { w.commentNodes = map[int]string{0: ""} },
		"edited, empty string": func(w *mergeWorld) { w.gqlRaw = `{"data":{"node":{"__typename":"IssueComment","lastEditedAt":""}}}` },
	} {
		w := reviewWorld(summary(headSHA, "a", "MERGE-OK"))
		set(w)
		code, out, _ := w.drive(t, r10Args...)
		if code == 0 || w.merged() != 0 {
			t.Errorf("%s: exit %d, merged %d\n%s", name, code, w.merged(), out)
		}
	}
}

// A veto needs no GraphQL: the budget is spent only on an approval that would be used.
func TestR10AVetoAsksNothing(t *testing.T) {
	w := reviewWorld(summary(headSHA, "a", "MERGE-OK"), summary(headSHA, "b", "DEFECT"))
	code, _, _ := w.drive(t, r10Args...)
	if code != 2 || w.merged() != 0 || len(w.gqlCalls) != 0 {
		t.Fatalf("exit %d, merged %d, asked %v", code, w.merged(), w.gqlCalls)
	}
}

// An approval edited as far as REST can see is not asked about either.
func TestR10ARestEditedApprovalCostsNoQuery(t *testing.T) {
	w := reviewWorld(summary(headSHA, "a", "MERGE-OK"))
	w.commentEdits = map[int]string{0: "t1"}
	if code, _, _ := w.drive(t, r10Args...); code != 2 || len(w.gqlCalls) != 0 {
		t.Fatalf("exit %d, asked %v", code, w.gqlCalls)
	}
}

// At most maxEditChecks comments of the account are asked about; one more is
// UNREAD (the edit of the unchecked one cannot be excluded), and asks nothing.
func TestR10TheQueriesPerPullRequestAreBounded(t *testing.T) {
	var bodies []string
	for i := 0; i <= maxEditChecks; i++ {
		bodies = append(bodies, summary(headSHA, "a", "MERGE-OK"))
	}
	w := reviewWorld(bodies...)
	code, out, _ := w.drive(t, r10Args...)
	if code == 0 || w.merged() != 0 || len(w.gqlCalls) != 0 || !strings.Contains(out, "UNREAD") {
		t.Fatalf("exit %d, merged %d, %d queries\n%s", code, w.merged(), len(w.gqlCalls), out)
	}
	w = reviewWorld(bodies[:maxEditChecks]...)
	code, out, _ = w.drive(t, r10Args...)
	if code != 0 || w.merged() != 1 || len(w.gqlCalls) != maxEditChecks {
		t.Fatalf("at the bound: exit %d, merged %d, %d queries (want %d)\n%s", code, w.merged(), len(w.gqlCalls), maxEditChecks, out)
	}
}

// commentEdited alone: only a readable null is "not edited".
func TestR10CommentEditedReadsNullAndAString(t *testing.T) {
	w := &mergeWorld{}
	s := &mergeState{a: w}
	for raw, want := range map[string]bool{
		`{"data":{"node":{"__typename":"IssueComment","lastEditedAt":null}}}`:                   false,
		`{"data":{"node":{"__typename":"IssueComment","lastEditedAt":"2026-01-02T03:04:05Z"}}}`: true,
	} {
		w.gqlRaw = raw
		got, err := s.commentEdited("N0")
		if err != nil || got != want {
			t.Errorf("%s: got %v, %v want %v", raw, got, err, want)
		}
	}
	if _, err := s.commentEdited(""); err == nil {
		t.Errorf("an empty node id was asked about")
	}
}
