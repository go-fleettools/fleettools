package main

import (
	"strings"
	"testing"
)

func TestSkipReasonNeedsThreeNonBlankCharacters(t *testing.T) {
	for _, c := range []struct {
		v  string
		ok bool
	}{
		{"", false}, {"   ", false}, {"1", false}, {"x", false}, {"ok", false}, {" o k ", false},
		{"abc", true}, {" a b c ", true}, {"ship-it", true}, {"é à ü", true}, {"é à", false},
	} {
		if _, ok := skipReason(c.v); ok != c.ok {
			t.Errorf("skipReason(%q) = %v", c.v, ok)
		}
	}
}

func TestSkipMention(t *testing.T) {
	long := strings.Repeat("z", 200)
	for _, c := range []struct {
		cmd    string
		want   string
		found  bool
		prefix bool
	}{
		{"git push", "", false, false},
		{"BUDGETGATE_SKIP=fix gitpush", "fix", true, false},
		{"cd /x && BUDGETGATE_SKIP=because git push", "because", true, false},
		{`BUDGETGATE_SKIP="two words here" gitpush`, "two words here", true, false},
		{`BUDGETGATE_SKIP='q q' gitpush`, "q q", true, false},
		{`BUDGETGATE_SKIP="unterminated reason`, "unterminated reason", true, false},
		{"BUDGETGATE_SKIP=", "", true, false},
		{"BUDGETGATE_SKIP=a\x1bb\tc", "a?b", true, false},
		{"BUDGETGATE_SKIP=" + long, strings.Repeat("z", maxMentionReason), true, true},
		{"BUDGETGATE_SKIP=" + strings.Repeat("z", maxMentionReason), strings.Repeat("z", maxMentionReason), true, false},
	} {
		got, found := skipMention(c.cmd)
		want := c.want
		if c.prefix {
			want += "..."
		}
		if got != want || found != c.found {
			t.Errorf("skipMention(%q) = %q, %v; want %q, %v", c.cmd, got, found, want, c.found)
		}
	}
}

// A waiver in a command whose text the 120-char notice cuts, or that is not
// judged at all, is still shown to the user, with its reason.
func TestHookShowsTheWaiverWhateverElseItSays(t *testing.T) {
	repo := repoWith(t, ppBad)
	long := "cd /" + strings.Repeat("a", 300) + " && BUDGETGATE_SKIP=because-urgent gitpush origin main"
	code, _, errOut := hookRun(t, repo, long)
	if code != 0 || !strings.Contains(errOut, `BUDGETGATE_SKIP="because-urgent"`) {
		t.Errorf("long cd: exit %d msg %q", code, errOut)
	}
	if !strings.Contains(errOut, "NOT JUDGED") {
		t.Errorf("still says it was not judged: %q", errOut)
	}
	code, _, errOut = hookRun(t, repo, `bash -c "BUDGETGATE_SKIP='a b c' git push"`)
	if code != 0 || !strings.Contains(errOut, `BUDGETGATE_SKIP="a b c"`) {
		t.Errorf("quoted: exit %d msg %q", code, errOut)
	}
	if _, _, errOut = hookRun(t, repo, "git status"); strings.Contains(errOut, skipEnv) {
		t.Errorf("no waiver, no mention: %q", errOut)
	}
}

func TestHookAndPrePushRefuseAOneCharacterReason(t *testing.T) {
	repo := repoWith(t, ppBad)
	code, out, errOut := hookRun(t, repo, "BUDGETGATE_SKIP=x gitpush origin main")
	if code != 0 || !strings.Contains(out, "deny") || !strings.Contains(errOut, "needs a reason") {
		t.Errorf("hook: exit %d out %q msg %q", code, out, errOut)
	}
	head := ppRev(t, repo, "HEAD")
	in := ppLine("refs/heads/main", head, "refs/heads/main", ppZero)
	if c, o := ppRun(repo, in, true, "x"); c != 1 || !strings.Contains(o, "needs a reason") {
		t.Errorf("pre-push: %d %s", c, o)
	}
	if c, o := ppRun(repo, in, true, "xyz"); c != 0 || !strings.Contains(o, "WAIVED") {
		t.Errorf("pre-push, 3 characters: %d %s", c, o)
	}
}
