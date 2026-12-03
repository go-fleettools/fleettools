package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Round 23 (security review of PR 491): deletions are judged, every skip word is
// checked for shell syntax, and --repo yields to a positional repository.

func TestR23DeletingTheAmplificationTestIsJudged(t *testing.T) {
	repo := repoWith(t, map[string]string{
		"p/withtest.go":      readTestdata(t, "withtest/withtest.go"),
		"p/withtest_test.go": readTestdata(t, "withtest/withtest_test.go"),
	})
	g := func(args ...string) {
		t.Helper()
		if _, err := gitIn(repo, append([]string{"-c", "user.name=t", "-c", "user.email=t@t"}, args...)...); err != nil {
			t.Fatal(err)
		}
	}
	g("update-ref", "refs/remotes/origin/main", "HEAD") // the package is clean at the base
	g("rm", "-q", "p/withtest_test.go")
	g("commit", "-q", "-m", "drop the test")
	head := ppRev(t, repo, "HEAD")

	deny, msg := judgeRev(repo, head, "", "")
	if deny == "" || !strings.Contains(msg+deny, "no-ampl-test") {
		t.Fatalf("a commit that only deletes the test passed: deny=%q msg=%q", deny, msg)
	}
	code, errOut := ppRun(repo, ppLine("refs/heads/main", head, "refs/heads/main", ppZero), false, "")
	if code == 0 {
		t.Fatalf("pre-push allowed it silently: %q", errOut)
	}
}

func TestR23DeletingAWholePackageIsNotAnError(t *testing.T) {
	repo := repoWith(t, map[string]string{"p/withtest.go": readTestdata(t, "withtest/withtest.go")})
	for _, a := range [][]string{{"update-ref", "refs/remotes/origin/main", "HEAD"}, {"rm", "-q", "-r", "p"}, {"commit", "-q", "-m", "drop p"}} {
		if _, err := gitIn(repo, append([]string{"-c", "user.name=t", "-c", "user.email=t@t"}, a...)...); err != nil {
			t.Fatal(err)
		}
	}
	if deny, msg := judgeRev(repo, ppRev(t, repo, "HEAD"), "", ""); deny != "" || strings.Contains(msg, "NOT JUDGED") {
		t.Fatalf("a removed package is nothing to judge: deny=%q msg=%q", deny, msg)
	}
}

func TestR23ASecondSkipWordIsCheckedForShellSyntax(t *testing.T) {
	for _, c := range []string{
		"BUDGETGATE_SKIP= BUDGETGATE_SKIP=x;cd${IFS}/other; gitpush origin HEAD",
		"BUDGETGATE_SKIP=a BUDGETGATE_SKIP=$(cd /other) gitpush origin HEAD",
	} {
		if _, certain, _ := readPush(c, "/cwd"); certain {
			t.Errorf("%q read as one simple command", c)
		}
	}
	if _, certain, _ := readPush("BUDGETGATE_SKIP=a BUDGETGATE_SKIP=b gitpush origin HEAD", "/cwd"); !certain {
		t.Error("two plain skip words are one simple command")
	}
}

func TestR23RepoOptionYieldsToThePositionalRepository(t *testing.T) {
	refs, why, _ := parsePush([]string{"--repo", ".", "origin", "HEAD"})
	if why != "" || len(refs) != 1 || refs[0] != "HEAD" {
		t.Fatalf("--repo . origin HEAD: refs=%v why=%q", refs, why)
	}
	if refs, why, _ := parsePush([]string{"--repo", "."}); refs != nil || why != "" {
		t.Fatalf("--repo . alone is a local push: refs=%v why=%q", refs, why)
	}
}

// Round 24.

func r24Repo(t *testing.T, move string) (repo, head string) {
	t.Helper()
	repo = repoWith(t, map[string]string{
		"p/withtest.go":      readTestdata(t, "withtest/withtest.go"),
		"p/withtest_test.go": readTestdata(t, "withtest/withtest_test.go"),
	})
	g := func(args ...string) {
		t.Helper()
		if _, err := gitIn(repo, append([]string{"-c", "user.name=t", "-c", "user.email=t@t"}, args...)...); err != nil {
			t.Fatal(err)
		}
	}
	g("update-ref", "refs/remotes/origin/main", "HEAD")
	if dir := filepath.Dir(move); dir != "." {
		if err := os.MkdirAll(filepath.Join(repo, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	g("mv", "p/withtest_test.go", move)
	g("commit", "-q", "-m", "move the test")
	return repo, ppRev(t, repo, "HEAD")
}

func TestR24MovingTheAmplificationTestAwayIsJudged(t *testing.T) {
	for _, dst := range []string{"testdata/withtest_test.go", "q/withtest_test.go"} {
		repo, head := r24Repo(t, dst)
		deny, msg := judgeRev(repo, head, "", "")
		if deny == "" || !strings.Contains(msg+deny, "no-ampl-test") {
			t.Errorf("moving the test to %s passed: deny=%q msg=%q", dst, deny, msg)
		}
	}
}

func TestR24ACheckThatFailsLeavesThePackageUnjudgedAndSaid(t *testing.T) {
	repo, head := r24Repo(t, "testdata/withtest_test.go")
	real := gitIn
	gitIn = func(dir string, args ...string) (string, error) {
		if len(args) > 0 && args[0] == "ls-tree" {
			return "", errors.New("fatal: boom")
		}
		return real(dir, args...)
	}
	t.Cleanup(func() { gitIn = real })
	deny, msg := judgeRev(repo, head, "", "")
	if !strings.Contains(msg+deny, "could not tell whether it still exists") {
		t.Fatalf("a failed existence check was silent: deny=%q msg=%q", deny, msg)
	}
}

func TestR24WaiverHelpSaysThreeCharacters(t *testing.T) {
	if !strings.Contains(skipHelp, "at least 3") {
		t.Fatal(skipHelp)
	}
}

func TestR23EchoedTextIsPrintable(t *testing.T) {
	if s := short("a\x1b[2Kb‮c"); strings.ContainsAny(s, "\x1b‮") {
		t.Fatalf("short: %q", s)
	}
	if s := printable("x\x1b[1Ay"); strings.ContainsRune(s, '\x1b') {
		t.Fatalf("printable: %q", s)
	}
}
