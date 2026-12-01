package main

import (
	"os"
	"strings"
	"testing"
	"time"
)

// False-positive probe: judge each of the last 20 first-parent commits of
// RV18_REPO against its parent, as a push of that commit from a branch whose
// origin/main is the parent.
func TestRV18_FalsePositives(t *testing.T) {
	src := os.Getenv("RV18_REPO")
	if src == "" {
		t.Skip("RV18_REPO unset")
	}
	ref := os.Getenv("RV18_REF")
	if ref == "" {
		ref = "origin/main"
	}
	clone := t.TempDir()
	if _, err := gitIn(src, "clone", "-q", "--shared", "--no-checkout", src, clone); err != nil {
		t.Fatal(err)
	}
	tip, err := gitIn(src, "rev-parse", ref)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gitIn(clone, "fetch", "-q", src, strings.TrimSpace(tip)); err != nil {
		t.Fatal(err)
	}
	list, err := gitIn(clone, "rev-list", "--first-parent", "-n", "20", strings.TrimSpace(tip))
	if err != nil {
		t.Fatal(err)
	}
	refs, _ := gitIn(clone, "for-each-ref", "--format=%(refname)", "refs/remotes")
	for _, r := range strings.Fields(refs) {
		gitIn(clone, "update-ref", "-d", r)
	}
	gitIn(clone, "symbolic-ref", "-d", "refs/remotes/origin/HEAD")
	n, refused, unjudged := 0, 0, 0
	for _, c := range strings.Fields(list) {
		n++
		if _, err := gitIn(clone, "update-ref", "refs/remotes/origin/main", c+"^"); err != nil {
			t.Logf("%s: no parent: %v", c[:9], err)
			continue
		}
		judgeUntil = time.Now().Add(hookBudget)
		r, note := judgeRef(clone, c, false)
		judgeUntil = time.Time{}
		subj, _ := gitIn(clone, "log", "-1", "--format=%s", c)
		switch {
		case r == "":
			t.Logf("ok      %s %s", c[:9], strings.TrimSpace(subj))
		case strings.Contains(r, "NOT JUDGED"):
			unjudged++
			refused++
			t.Logf("REFUSED(unjudged) %s %s\n%s", c[:9], strings.TrimSpace(subj), r)
		default:
			refused++
			t.Logf("REFUSED %s %s\n%s", c[:9], strings.TrimSpace(subj), r)
		}
		_ = note
	}
	t.Logf("TOTAL %d commits, %d refused (%d of them NOT JUDGED)", n, refused, unjudged)
}
