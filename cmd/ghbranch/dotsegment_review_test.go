package main

import "testing"

// TestReviewBranchRefusesDotSegment: a "." path segment survives branchOK
// (only ".." and a trailing "." are refused) and url.PathEscape, so
// "./main" is sent as .../branches/./main and DELETE .../git/refs/heads/./main.
// GitHub resolves both to "main" (measured read-only on 2026-12-07:
// GET repos/go-fleettools/fleettools/branches/./main -> name "main",
// GET .../git/refs/heads/./main -> ref "refs/heads/main"), while the local
// guards compare the STRING: b == def (main.go:217) and p.Head.Ref != b
// (main.go:244) both miss, so the default-branch and open-pull-request
// refusals do not fire for the branch the DELETE reaches.
func TestReviewBranchRefusesDotSegment(t *testing.T) {
	for _, b := range []string{"./main", "feature/./x", "./feature", "a/./././b"} {
		if err := branchOK(b); err == nil {
			t.Errorf("branchOK(%q) = nil; want a refusal: %q is sent as %q", b, b, refURL("/repos/o/r", b))
		}
	}
}
