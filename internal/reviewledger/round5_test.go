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
		{[]string{"parallel", ":::", "a", "b"}, -1, false},
		{[]string{"parallel", ":::", "x", "::::", "f"}, 0, true},
		{[]string{"parallel", "-a", "f", ":::", "x"}, 0, true},
		{[]string{"parallel", "--arg-sep", ",,", "x"}, 0, true},
		{[]string{"parallel", "--arg-sep=@", "x"}, 0, true},
		{[]string{"parallel", "--arg-file-sep", ",,,,", "f"}, 0, true},
		{[]string{"parallel", "--arg-file-sep=@@", "x"}, 0, true},
		{[]string{"parallel", "--citation"}, -1, false},
		{[]string{"parallel", "-n", "1", "echo"}, 3, false},
		{[]string{"parallel", "--lb", "gzip"}, 2, false},
		// --eof, --replace and --max-lines take an OPTIONAL value: the next
		// word is the value when it fits, so it is not the program
		{[]string{"parallel", "--eof", "gzip"}, 0, true},
		{[]string{"parallel", "--eof=x", "gzip"}, 2, false},
		{[]string{"parallel", "--eof", "--", "gzip"}, 3, false},
		{[]string{"parallel", "--eof", "-j1", "gzip"}, 3, false},
		{[]string{"parallel", "--replace", "echo"}, 0, true},
		{[]string{"parallel", "--replace=XX", "echo", "XX"}, 2, false},
		{[]string{"parallel", "-i", "echo"}, 0, true},
		{[]string{"parallel", "-iXX", "echo"}, 2, false},
		{[]string{"parallel", "-ki", "echo"}, 0, true},
		{[]string{"parallel", "-j1", "-i", "XX"}, 0, true},
		{[]string{"parallel", "-e", "echo"}, 0, true},
		{[]string{"parallel", "-eX", "echo"}, 2, false},
		{[]string{"parallel", "--max-lines", "1"}, 0, true},
		{[]string{"parallel", "--max-lines", "gzip"}, 2, false},
		{[]string{"parallel", "--max-lines", "1.5", "gzip"}, 3, false},
		{[]string{"parallel", "--max-lines", "1e", "gzip"}, 0, true},
		{[]string{"parallel", "-l", "1", "gzip"}, 3, false},
		{[]string{"parallel", "-l", "gzip"}, 2, false},
		{[]string{"parallel", "-l2", "gzip"}, 2, false},
		{[]string{"parallel", "-lx", "gzip"}, 0, true},
		{[]string{"parallel", "-l", "+1", "gzip"}, 3, false},
		{[]string{"parallel", "--eof", "-", "gzip"}, 0, true},
		{[]string{"parallel", "--eof", "+x", "gzip"}, 0, true},
		{[]string{"parallel", "-I", "@@", "echo", "@@"}, 3, false},
		{[]string{"parallel", "-I@@", "echo", "@@"}, 2, false},
		{[]string{"parallel", "-S", "host", "--rpl", "%% s/a/a/", "echo"}, 5, false},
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

func TestXargsCommand(t *testing.T) {
	for _, c := range []struct {
		ws   []string
		want int
	}{
		{[]string{"xargs", "gofmt"}, 1},
		{[]string{"xargs", "-n", "1", "gofmt"}, 3},
		{[]string{"xargs", "-n1", "gofmt"}, 2},
		{[]string{"xargs", "-I{}", "{}"}, 2},
		{[]string{"xargs", "--max-args", "2", "env"}, 3},
		{[]string{"xargs", "--max-args=2", "env"}, 2},
		{[]string{"xargs", "-0", "--", "env"}, 3},
		{[]string{"xargs"}, -1},
		{[]string{"xargs", "-0"}, -1},
		{[]string{"xargs", "--"}, -1},
	} {
		if got := xargsCommand(staticWords(c.ws...)); got != c.want {
			t.Errorf("%v: got %d, want %d", c.ws, got, c.want)
		}
	}
}

func TestXargsCommandStopsAtAComputedWord(t *testing.T) {
	// the text of a computed word may look like a flag: it still stands where
	// the command is
	ws := []word{{text: "xargs", static: true}, {text: "-n", static: false}, {text: "gofmt", static: true}}
	if got := xargsCommand(ws); got != 1 {
		t.Errorf("got %d, want 1", got)
	}
}

func TestRunnerCommandErr(t *testing.T) {
	for _, c := range []struct {
		cmd     []string
		wantErr bool
	}{
		{[]string{"gofmt"}, false},
		{[]string{"env", "gofmt"}, false},
		{[]string{"env"}, true},
		{[]string{"env", "-i", "A=b"}, true},
		{[]string{"timeout", "60"}, true},
		{[]string{"timeout", "60", "gofmt"}, false},
		{[]string{"arch", "-arm64"}, true},
		{[]string{"nice", "env"}, true},
		{[]string{"xargs"}, false},
		{[]string{"python3"}, true},
		{[]string{"python3", "-u"}, true},
		{[]string{"python3", "tool.py"}, false},
		{[]string{"make", "-f", "-"}, true},
		{[]string{"make", "-f-"}, true},
		{[]string{"make", "-f", "/dev/stdin"}, true},
		// refused since the N0 fix of the review of bcd2b25: make runs its
		// targets' recipes, it is not in runnerPrograms (a false refusal by design)
		{[]string{"make", "-f", "Makefile"}, true},
		{[]string{"{}"}, true},
		{[]string{"echo", ":::", "x"}, false},
		{[]string{"env", ":::", "x"}, true},
	} {
		err := runnerCommandErr("xargs", staticWords(c.cmd...), nil)
		if (err != nil) != c.wantErr {
			t.Errorf("%v: err %v, want error %v", c.cmd, err, c.wantErr)
		}
	}
	if runnerCommandErr("xargs", nil, nil) != nil || runnerCommandErr("xargs", staticWords(":::", "x"), nil) != nil {
		t.Error("no command word: nothing to judge")
	}
	if sedPrintCall([]word{{text: "sed", static: true}, {text: "1p", static: true}, {text: "$F"}}) {
		t.Error("a computed file word of sed")
	}
	if runnerCommandErr("xargs", []word{{text: "env", static: true}, {text: "$X"}}, nil) == nil {
		t.Error("a computed program word behind a wrapper")
	}
}

func TestBenignAssignAndSedPrint(t *testing.T) {
	for _, c := range []struct {
		ws   []string
		want bool
	}{
		{[]string{"sed", "-n", "1,5p", "a.go", "b.go"}, true},
		{[]string{"sed", "1,5p", "x"}, true},
		{[]string{"sed", "-n", "$p", "x"}, true},
		{[]string{"sed", "-n", "1p", "-i", "x"}, false},
		{[]string{"sed", "-i", "1p", "x"}, false},
		{[]string{"sed", "-n", "1e", "x"}, false},
		{[]string{"sed", "s/a/b/e", "x"}, false},
		{[]string{"sed", "-n"}, false},
	} {
		if got := sedPrintCall(staticWords(c.ws...)); got != c.want {
			t.Errorf("%v: got %v, want %v", c.ws, got, c.want)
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
		if got, _ := shortClusterPager(t1, gitValueLetters); got != want {
			t.Errorf("shortClusterPager(%q) = %v, want %v", t1, got, want)
		}
	}
	// -G is a flag of git grep (a value letter of git log): the cluster
	// `-GnO…` ends in the pager there.
	if got, _ := shortClusterPager("-GnO./x", gitGrepValueLetters); !got {
		t.Error("-GnO is a cluster of flags ending in the pager for git grep")
	}
	if got, _ := shortClusterPager("-GnO./x", gitValueLetters); got {
		t.Error("-G takes the rest of the cluster as its value for git log")
	}
	for t1, want := range map[string]bool{"-e": true, "-ie": true, "-ne": true, "-eO": false, "-i": false, "-A": true, "-A1": false} {
		if _, got := shortClusterPager(t1, gitGrepValueLetters); got != want {
			t.Errorf("wantsValue(%q) = %v, want %v", t1, got, want)
		}
	}
}
