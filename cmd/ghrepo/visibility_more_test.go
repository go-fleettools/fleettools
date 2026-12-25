package main

import (
	"net/http"
	"strings"
	"testing"
)

// A branch list that decodes only in part is unread: nothing is sent.
func TestVisibilityBranchesPartlyDecoded(t *testing.T) {
	s := newVisServer(t, "private")
	s.branchBody = `[{"name":1}]`
	out, err := s.run(t, "public", "--confirm", "o/r")
	if err == nil || !strings.Contains(err.Error(), "branches: json:") || len(s.writes) != 0 {
		t.Fatalf("%v %q\n%s", err, s.writes, out)
	}
}

// A repository reply that decodes only in part proves nothing, even when the
// visibility in it is the one asked for.
func TestVisibilityReadBackPartlyDecoded(t *testing.T) {
	s := newVisServer(t, "private")
	s.afterBody = `{"visibility":"public","full_name":5}`
	out, err := s.run(t, "public", "--confirm", "o/r")
	if err == nil || !strings.Contains(err.Error(), "read-back body is unreadable") || strings.Contains(out, "public on o/r") {
		t.Fatalf("%v\n%s", err, out)
	}
}

// A definite refusal is final: it is not followed by a read, and it is not
// worded as a lost reply.
func TestVisibilityDefiniteRefusalReadsNothing(t *testing.T) {
	for _, st := range []int{http.StatusForbidden, http.StatusNotFound, http.StatusUnprocessableEntity} {
		s := newVisServer(t, "private")
		s.patchStatus = st
		out, err := s.run(t, "public", "--confirm", "o/r")
		if err == nil || s.gets != 1 || strings.Contains(err.Error(), "not seen as applied") || strings.Contains(err.Error(), "UNKNOWN") {
			t.Errorf("%d: gets=%d %v\n%s", st, s.gets, err, out)
		}
	}
}
