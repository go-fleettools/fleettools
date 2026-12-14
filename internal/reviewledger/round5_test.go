package reviewledger

import (
	"testing"

	"mvdan.cc/sh/v3/syntax"
)

// firstCall parses one simple command and returns its node and words.
func firstCall(t *testing.T, src string) (*syntax.CallExpr, []word) {
	t.Helper()
	f, err := parseShell(src)
	if err != nil {
		t.Fatal(err)
	}
	ce := f.Stmts[0].Cmd.(*syntax.CallExpr)
	return ce, resolveAll(ce)
}

func TestUnlistedProgramErr(t *testing.T) {
	for _, c := range []struct {
		src     string
		wantErr bool
	}{
		{`flock lock *.x`, true},
		{`arch $P`, true},
		{`chroot -u $U $P`, true},
		{`arch -$X`, false},
		{`arch a $P`, false},
		{`$P *.x`, false},
		{`ls *.x`, false},
	} {
		ce, ws := firstCall(t, c.src)
		if err := unlistedProgramErr(ce, ws); (err != nil) != c.wantErr {
			t.Errorf("%s: error %v, want error %v", c.src, err, c.wantErr)
		}
	}
}

func TestFlagValuesAndHasWord(t *testing.T) {
	for _, c := range []struct {
		ws   []word
		want []string
	}{
		{staticWords("sort", "-o", "f"), []string{"f"}},
		{staticWords("git", "log", "--output=g"), []string{"g"}},
		{staticWords("sort", "-ofile"), []string{"file"}},
		{staticWords("sort", "-o", "-n"), nil},
		{[]word{{text: "sort", static: true}, {text: "-o", static: true}, {text: "$F"}}, nil},
		{staticWords("nice", "-o", "f"), nil},
		{staticWords("sh", "-o", "f"), nil},
		{staticWords("eval", "-o", "f"), nil},
		{[]word{{text: "sort"}, {text: "-o", static: true}, {text: "f", static: true}}, nil},
	} {
		got := map[string]bool{}
		flagValues(c.ws, got)
		if len(got) != len(c.want) {
			t.Errorf("%v: recorded %v, want %v", c.ws, got, c.want)
		}
		for _, w := range c.want {
			if !got[w] {
				t.Errorf("%v: %s not recorded", c.ws, w)
			}
		}
	}
	if !hasWord(staticWords("a", "b"), "b") {
		t.Error("hasWord: a static word is there")
	}
	if hasWord([]word{{text: "b"}}, "b") {
		t.Error("hasWord: a word that is not static is not a spelled one")
	}
}

func staticWords(ss ...string) []word {
	ws := make([]word, len(ss))
	for i, s := range ss {
		ws[i] = word{text: s, static: true}
	}
	return ws
}

func TestDataEvidenceJudgesTheEnvironment(t *testing.T) {
	words := staticWords("git", "grep", "ghmerge", "o/r", "8", "--review")
	if _, err := dataEvidence([]call{{words: words, assigns: []string{"GIT_PAGER"}}}); err == nil {
		t.Error("GIT_PAGER in front of a data call with evidence must be an error")
	}
	if _, err := dataEvidence([]call{{words: words, assigns: []string{"LC_ALL"}}}); err != nil {
		t.Errorf("a locale variable must be harmless: %v", err)
	}
	if _, err := dataEvidence([]call{{assigns: []string{"GIT_PAGER"}}, {words: words}}); err == nil {
		t.Error("an assignment on a line of its own reaches the later data call")
	}
}

func TestParallelCommand(t *testing.T) {
	for _, c := range []struct {
		ws      []string
		want    int
		wantErr bool
	}{
		{[]string{"parallel", "gzip"}, 1, false},
		{[]string{"parallel", "-S", "host", "gzip"}, 3, false},
		{[]string{"parallel", "-S", "host"}, 0, true},
		{[]string{"parallel", "-a", "notes.md"}, 0, true},
		{[]string{"parallel", "--version"}, -1, false},
		{[]string{"parallel", "--joblog", "j.log"}, 0, true},
		{[]string{"parallel", "-j", "50%"}, 0, true},
		{[]string{"parallel", ":::", "a", "b"}, 0, true},
		{[]string{"parallel", "--", "gzip"}, 2, false},
		{[]string{"parallel", "--bar", "gzip"}, 2, false},
		{[]string{"parallel", "-Z", "gzip"}, 0, true},
		{[]string{"parallel", "--bogus", "gzip"}, 0, true},
		{[]string{"parallel", "--sshdelay", "1"}, 0, true},
		{[]string{"parallel", "--sshdelay", "1", "gzip"}, 3, false},
		{[]string{"parallel", "--ctagstring", "x", "gzip"}, 3, false},
		{[]string{"parallel", "--sql", "db", "gzip"}, 3, false},
		{[]string{"parallel", "--retry-failed", "gzip"}, 2, false},
		{[]string{"parallel", ""}, 0, true},
	} {
		got, err := parallelCommand(staticWords(c.ws...))
		if (err != nil) != c.wantErr || (err == nil && got != c.want) {
			t.Errorf("%v: got %d, %v; want %d, error %v", c.ws, got, err, c.want, c.wantErr)
		}
	}
}

func TestParallelCommandRefusesAComputedWord(t *testing.T) {
	if _, err := parallelCommand([]word{{text: "parallel", static: true}, {text: "gzip"}}); err == nil {
		t.Error("a word that is not static stands where the command should be")
	}
}

func TestPersistentAssignRefusesAComputedExport(t *testing.T) {
	cs := []call{{words: []word{{text: "export", static: true}, {text: "$V"}}}}
	if persistentAssignErr(cs) == nil {
		t.Error("export of a computed name sets an unknown variable")
	}
	words := staticWords("git", "grep", "ghmerge", "o/r", "8", "--review")
	exp := call{words: staticWords("export", "GIT_PAGER=x", "plain")}
	if _, err := dataEvidence([]call{exp, {words: words}}); err == nil {
		t.Error("export of GIT_PAGER reaches the later data call")
	}
	exp = call{words: staticWords("export", "LANG=C")}
	if _, err := dataEvidence([]call{exp, {words: words}}); err != nil {
		t.Errorf("export of a locale variable is harmless: %v", err)
	}
	if _, err := dataEvidence([]call{{words: words, assigns: []string{"LANG"}}}); err != nil {
		t.Errorf("LANG is harmless: %v", err)
	}
}

func TestShortClusterPager(t *testing.T) {
	for t1, want := range map[string]bool{
		"": false, "-": false, "iO": false, "--O": false, "O": false,
		"-iO./x": true, "-inO./x": true, "-O": true, "-i": false,
		"-c": false, "-e": false, "-eO": false, "--open": false,
	} {
		if got := shortClusterPager(t1); got != want {
			t.Errorf("shortClusterPager(%q) = %v, want %v", t1, got, want)
		}
	}
}
