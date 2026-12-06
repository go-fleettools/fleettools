package main

import (
	"strings"
	"testing"
)

// gate.go: `ps.skip` on a push that follows a commit in the same command. Both
// sides are asserted by their text: the waiver is a notice, never a refusal, and
// without it the refusal says what to do.
func TestAPushAfterACommitIsWaivedOnlyByTheWaiver(t *testing.T) {
	dir := newClone(t, true)

	refusal, notice := judgePush(push{dir: dir, moved: "git commit", skip: true})
	if refusal != "" || !strings.Contains(notice, "buildscan gate WAIVED by "+skipEnv+"=1") ||
		!strings.Contains(notice, "a push after `git commit` in the same command, not judged") {
		t.Fatalf("waived: refusal %q notice %q", refusal, notice)
	}

	refusal, notice = judgePush(push{dir: dir, moved: "git commit"})
	if notice != "" || !strings.Contains(refusal, "this command runs `git commit` before it pushes") ||
		!strings.Contains(refusal, "Run the push as a command of its own, after the commit.") {
		t.Fatalf("not waived: refusal %q notice %q", refusal, notice)
	}
}

// main.go: `one != ""` picks the one directory named by --dir. Without the branch
// the whole fleet root would be scanned, and the report would not be about one
// repository.
func TestDirNamesTheOnlyRepositoryScanned(t *testing.T) {
	dir := newClone(t, true)
	// An empty fleet root: a scan that ignored --dir would find no checkout and
	// stop at once, instead of walking whatever this machine keeps there.
	t.Setenv("HOME", t.TempDir())
	var out, errOut strings.Builder
	code := run([]string{"--dir", dir}, &out, &errOut)
	if code != 0 || !strings.Contains(out.String(), "1 repositories") || strings.Contains(errOut.String(), "no checkouts") {
		t.Fatalf("--dir must scan exactly one repository: exit %d\nstdout:\n%s\nstderr:\n%s", code, out.String(), errOut.String())
	}
}
