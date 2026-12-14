package reviewledger

import (
	"strings"
	"testing"
)

// The dynamic -c rows of the corpus are refused by the SHELL judgement behind a
// wrapper (shellTextIndex), not by the eval clause that follows it: with the
// shell clause disabled the eval clause still refuses any non-static word, so
// the verdict alone cannot tell the two apart. The refusal text can.
func TestWrappedShellRefusalComesFromTheShellJudgement(t *testing.T) {
	for _, c := range []struct{ cmd, want string }{
		{`env sh -c "$X"`, "a shell behind env: the text given to sh -c"},
		{`nice sh -c "$A$B"`, "a shell behind nice: the text given to sh -c"},
		{`timeout 9 bash -c "${X}"`, "a shell behind timeout: the text given to bash -c"},
		{`env sh -c "ghm${X}erge o/r 7"`, "a shell behind env: the text given to sh -c"},
		{`env sh`, "a shell behind env: sh runs without -c text"},
		{`ls | xargs sh -c 'echo hi'`, "a shell behind a runner runs a program"},
		{`env eval "$X"`, "eval behind env of"},
	} {
		_, _, err := ReviewURLs(c.cmd)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want a refusal containing %q", c.cmd, err, c.want)
		}
	}
}
