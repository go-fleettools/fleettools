package reviewledger

import (
	"strings"
	"testing"
)

// A command with no ghmerge/ghrelease names no pull request: the refusal says so
// (and does not index an empty list).
func TestMergeTargetNamesNothingWhenNoMergeIsInvoked(t *testing.T) {
	_, _, err := MergeTarget("ls -l")
	if err == nil || !strings.Contains(err.Error(), "no ghmerge/ghrelease") {
		t.Fatalf("MergeTarget(ls -l) error = %v, want the no-merge refusal", err)
	}
}

// `brief` without a `--` has no command to judge: it is not a data call.
func TestDataCallBriefWithoutSeparatorIsNotData(t *testing.T) {
	st := func(s ...string) []word {
		var ws []word
		for _, x := range s {
			ws = append(ws, word{text: x, static: true})
		}
		return ws
	}
	if dataCall(st("brief", "-n", "5", "git", "grep", "x")) {
		t.Fatal("brief with no -- was taken for a data call")
	}
	if !dataCall(st("brief", "-n", "5", "--", "git", "grep", "x")) {
		t.Fatal("brief -- git grep was not taken for a data call")
	}
}

// GhissueBodyFile answers only for exactly one --body-file.
func TestGhissueBodyFileNeedsExactlyOneValue(t *testing.T) {
	cases := []struct {
		cmd  string
		want string
		ok   bool
	}{
		{"ghissue o/r 1 --body-file b.md", "b.md", true},
		{"ghissue o/r 1 --body-file a.md --body-file b.md", "", false},
		{"ghissue o/r 1", "", false},
		{"ls", "", false},
	}
	for _, c := range cases {
		got, ok, err := GhissueBodyFile(c.cmd)
		if err != nil {
			t.Fatalf("%q: unexpected error %v", c.cmd, err)
		}
		if got != c.want || ok != c.ok {
			t.Errorf("%q = (%q, %v), want (%q, %v)", c.cmd, got, ok, c.want, c.ok)
		}
	}
}
