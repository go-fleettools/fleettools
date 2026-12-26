package reviewledger

import (
	"slices"
	"strings"
	"testing"
)

// optional values of Getopt::Long (`replace|i:s`, `eof|e:s`, `max-lines|l:f`)
func TestOptionalTakes(t *testing.T) {
	for _, c := range []struct {
		ws      []string
		numeric bool
		want    bool
		wantErr bool
	}{
		{[]string{"-l"}, true, false, false},
		{[]string{"-l", "5"}, true, true, false},
		{[]string{"-l", "-5"}, true, true, false},
		{[]string{"-l", "+5"}, true, true, false},
		{[]string{"-l", "1.5"}, true, true, false},
		{[]string{"-l", "1e3"}, true, true, false},
		{[]string{"-l", "1e"}, true, false, true},
		{[]string{"-l", "-"}, true, false, false},
		{[]string{"-l", "gzip"}, true, false, false},
		{[]string{"-l", "--"}, true, false, false},
		{[]string{"-e"}, false, false, false},
		{[]string{"-e", "echo"}, false, true, false},
		{[]string{"-e", "--"}, false, false, false},
		{[]string{"-e", "-j1"}, false, false, false},
		{[]string{"-e", "-"}, false, false, true},
		{[]string{"-e", "+x"}, false, false, true},
		{[]string{"-e", "+"}, false, true, false},
	} {
		got, err := optionalTakes(staticWords(c.ws...), 1, c.numeric)
		if got != c.want || (err != nil) != c.wantErr {
			t.Errorf("%v numeric=%v: got %v, %v; want %v, error %v", c.ws, c.numeric, got, err, c.want, c.wantErr)
		}
	}
	if _, err := optionalTakes([]word{{text: "-e", static: true}, {text: "$X"}}, 1, false); err == nil {
		t.Error("a computed next word may or may not be taken: refuse")
	}
}

func TestParallelScanReplacementStrings(t *testing.T) {
	for _, c := range []struct {
		ws    []string
		repls []string
	}{
		{[]string{"parallel", "-I@@", "echo"}, []string{"@@"}},
		{[]string{"parallel", "-I", "@@", "echo"}, []string{"@@"}},
		{[]string{"parallel", "-iXX", "echo"}, []string{"XX"}},
		{[]string{"parallel", "--replace=YY", "echo"}, []string{"YY"}},
		{[]string{"parallel", "--replace", "YY", "echo"}, []string{"YY"}},
		{[]string{"parallel", "--rpl", "%% s/a/a/", "echo"}, []string{"%%"}},
		{[]string{"parallel", "--rpl=%% s/a/a/", "echo"}, []string{"%%"}},
		{[]string{"parallel", "--bnr", "BB", "echo"}, []string{"BB"}},
		{[]string{"parallel", "-j1", "echo"}, nil},
	} {
		at, repls, err := parallelScan(staticWords(c.ws...))
		if err != nil || at <= 0 || !slices.Equal(repls, c.repls) {
			t.Errorf("%v: at %d, repls %q, err %v; want repls %q", c.ws, at, repls, err, c.repls)
		}
	}
}

func TestParallelScanAmbiguousOptionalValue(t *testing.T) {
	// `-e -` : whether `-` is the value or the next option cannot be told
	if _, _, err := parallelScan(staticWords("parallel", "-e", "-", "echo")); err == nil {
		t.Error("an ambiguous optional value must be refused")
	}
}

func TestRunnerCommandErrNamesTheUnmodelledOption(t *testing.T) {
	err := runnerCommandErr("xargs", staticWords("env", "--bogus", "gofmt"), nil)
	if err == nil || !strings.Contains(err.Error(), "not modelled") {
		t.Errorf("the wrapper's own refusal must be returned: %v", err)
	}
}

func TestEntryBehindWrapperXargsRunsData(t *testing.T) {
	if start, _ := entry(staticWords("env", "xargs", "grep", "-n", "ghmerge")); start != -1 {
		t.Errorf("xargs behind env runs grep, not ghmerge: start %d", start)
	}
	if start, _ := entry(staticWords("env", "xargs", "ghmerge")); start != 2 {
		t.Errorf("xargs behind env runs ghmerge: start %d", start)
	}
}

func TestXargsScanReplacementStrings(t *testing.T) {
	for _, c := range []struct {
		ws    []string
		at    int
		repls []string
	}{
		{[]string{"xargs", "-I%", "%"}, 2, []string{"%"}},
		{[]string{"xargs", "-I", "%", "%"}, 3, []string{"%"}},
		{[]string{"xargs", "-J", "%", "%"}, 3, []string{"%"}},
		{[]string{"xargs", "-iXX", "XX"}, 2, []string{"XX"}},
		{[]string{"xargs", "--replace=XX", "XX"}, 2, []string{"XX"}},
		{[]string{"xargs", "-i", "echo"}, 2, []string{""}},
		{[]string{"xargs", "-l", "echo"}, 2, nil},
		{[]string{"xargs", "-e", "echo"}, 2, nil},
		{[]string{"xargs", "--max-lines", "echo"}, 2, nil},
		{[]string{"xargs", "-n", "1", "echo"}, 3, nil},
	} {
		at, repls := xargsScan(staticWords(c.ws...))
		if at != c.at || !slices.Equal(repls, c.repls) {
			t.Errorf("%v: at %d, repls %q; want %d, %q", c.ws, at, repls, c.at, c.repls)
		}
	}
}

// a wrapper option's value is not the program
func TestWrapperSkip(t *testing.T) {
	for _, c := range []struct {
		who     string
		rest    []string
		want    int
		wantErr bool
	}{
		{"env", []string{"-u", "X", "gofmt"}, 2, false},
		{"env", []string{"-uX", "gofmt"}, 1, false},
		{"env", []string{"--unset=X", "gofmt"}, 1, false},
		{"env", []string{"--unset", "X", "gofmt"}, 2, false},
		{"env", []string{"-i", "A=b", "gofmt"}, 2, false},
		{"env", []string{"--", "gofmt"}, 1, false},
		{"env", []string{"--bogus", "gofmt"}, 0, true},
		{"env", []string{"-Z", "gofmt"}, 0, true},
		{"sudo", []string{"-u", "root", "gofmt"}, 2, false},
		{"sudo", []string{"-n", "gofmt"}, 1, false},
		{"doas", []string{"-u", "root", "gofmt"}, 2, false},
		{"timeout", []string{"-s", "KILL", "5", "gofmt"}, 3, false},
		{"timeout", []string{"5", "gofmt"}, 1, false},
		{"timeout", []string{"--signal=KILL", "5", "gofmt"}, 2, false},
		{"flock", []string{"/tmp/l", "gofmt"}, 1, false},
		{"chroot", []string{"/", "gofmt"}, 1, false},
		{"script", []string{"-q", "/dev/null", "gofmt"}, 2, false},
		{"stdbuf", []string{"-o", "L", "gofmt"}, 2, false},
		{"stdbuf", []string{"-oL", "gofmt"}, 1, false},
		{"nice", []string{"-n", "5", "gofmt"}, 2, false},
		{"nice", []string{"-5", "gofmt"}, 1, false},
		{"arch", []string{"-arm64", "gofmt"}, 1, false},
		{"env", []string{"-", "gofmt"}, 1, false},
		{"env", []string{"--ignore-environment", "gofmt"}, 1, false},
		{"nohup", []string{"gofmt"}, 0, false},
		{"nohup", []string{"-x", "gofmt"}, 0, true},
	} {
		got, err := wrapperSkip(c.who, c.who, wrapperSpecs[c.who], staticWords(c.rest...))
		if got != c.want || (err != nil) != c.wantErr {
			t.Errorf("%s %v: got %d, %v; want %d, error %v", c.who, c.rest, got, err, c.want, c.wantErr)
		}
	}
	if _, err := wrapperSkip("env", "env", wrapperSpecs["env"], []word{{text: "-u", static: true}, {text: "$X"}}); err != nil {
		t.Errorf("the value of -u may be computed: it is not the program: %v", err)
	}
	// N1 of the review of bcd2b25: a computed POSITIONAL word of a wrapper
	// (flock's lock, timeout's duration, chroot's root) before the program is
	// refused: whether it is one word or none, the program cannot be told
	for _, who := range []string{"flock", "chroot", "timeout", "script"} {
		if _, err := wrapperSkip(who, who, wrapperSpecs[who], []word{{text: "$Z"}, {text: "ls", static: true}}); err == nil {
			t.Errorf("%s: a computed positional word: the program cannot be told", who)
		}
	}
}

func TestRunnerCommandErrWrappersAndReplacements(t *testing.T) {
	for _, c := range []struct {
		cmd     []string
		repls   []string
		wantErr bool
	}{
		{[]string{"env", "-u", "X"}, nil, true},
		{[]string{"env", "-u", "X", "gofmt"}, nil, false},
		{[]string{"sudo", "-u", "root"}, nil, true},
		{[]string{"timeout", "-s", "KILL", "5"}, nil, true},
		{[]string{"flock", "/tmp/l"}, nil, true},
		{[]string{"chroot", "/"}, nil, true},
		{[]string{"su", "root", "-c"}, nil, true},
		{[]string{"su", "-"}, nil, true},
		{[]string{"strace"}, nil, true},
		{[]string{"gtimeout", "5"}, nil, true},
		{[]string{"taskset", "1"}, nil, true},
		{[]string{"ssh", "host"}, nil, true},
		{[]string{"op", "run", "--"}, nil, true},
		{[]string{"%", "x"}, []string{"%"}, true},
		{[]string{"x%"}, []string{"%"}, true},
		{[]string{"gofmt", "%"}, []string{"%"}, false},
		{[]string{"gofmt"}, []string{""}, false},
		{[]string{"xargs", "-I%", "%"}, nil, true},
		{[]string{"xargs", "echo"}, nil, false},
		{[]string{"xargs"}, nil, false},
		{[]string{"parallel", "-I@@", "@@"}, nil, true},
		{[]string{"parallel", "-i", "echo"}, nil, true},
		{[]string{"parallel", "-iX", "echo"}, nil, false},
		{[]string{"env", "-u"}, nil, true},
		{[]string{"env", "--bogus", "gofmt"}, nil, true},
		{[]string{"gofmt"}, []string{"mt"}, true},
		{[]string{"parallel", "--bogus", "echo"}, nil, true},
		{[]string{"parallel", "--version"}, nil, false},
		{[]string{"ghmerge", "o/r", "8"}, nil, false},
		// git runs `git -c core.pager=… `, aliases and `-C`: not in runnerPrograms
		{[]string{"git", "status"}, nil, true},
		{[]string{"env", "make", "-f", "-"}, nil, true},
	} {
		err := runnerCommandErr("xargs", staticWords(c.cmd...), c.repls)
		if (err != nil) != c.wantErr {
			t.Errorf("%v repls %q: err %v, want error %v", c.cmd, c.repls, err, c.wantErr)
		}
	}
}

func TestNamedOnlyByData(t *testing.T) {
	for _, c := range []struct {
		command string
		cmd     []string
		want    bool
	}{
		{"git ls-files | xargs grep -n ghmerge", []string{"grep", "-n", "ghmerge"}, true},
		{"echo ghmerge | xargs grep -n ghmerge", []string{"grep", "-n", "ghmerge"}, false},
		{"echo ghmerge | xargs ls", []string{"ls"}, false},
		{"xargs 'grep' -n ghmerge", []string{"grep", "-n", "ghmerge"}, true},
		{"xargs grep -n gh''merge", []string{"grep", "-n", "ghmerge"}, false},
		{"xargs", nil, false},
		{"xargs sh", []string{"sh"}, false},
	} {
		if got := namedOnlyByData(c.command, staticWords(c.cmd...)); got != c.want {
			t.Errorf("%q %v: got %v, want %v", c.command, c.cmd, got, c.want)
		}
	}
}

func TestRunnerData(t *testing.T) {
	for _, c := range []struct {
		ws       []string
		from, to int
	}{
		{[]string{"xargs", "grep", "-n", "ghmerge"}, 1, 4},
		{[]string{"xargs", "-I%", "grep", "%"}, 2, 4},
		{[]string{"xargs", "-I", "grep", "ghmerge", "o/r"}, -1, -1},
		{[]string{"xargs", "sh"}, -1, -1},
		{[]string{"xargs"}, -1, -1},
		{[]string{"find", ".", "-exec", "grep", "-n", "x", "{}", "+"}, 3, 7},
		{[]string{"find", ".", "-exec", "grep", "x", "{}", ";", "-exec", "ghmerge", "o/r", ";"}, 3, 6},
		{[]string{"find", ".", "-exec", "sh", "{}", ";"}, -1, -1},
		{[]string{"find", ".", "-exec", ";"}, -1, -1},
		{[]string{"find", ".", "-exec", "grep", "x"}, -1, -1},
		{[]string{"find", ".", "-name", "x"}, -1, -1},
		{[]string{"ls"}, -1, -1},
	} {
		from, to := runnerData(staticWords(c.ws...))
		if from != c.from || to != c.to {
			t.Errorf("%v: got %d, %d; want %d, %d", c.ws, from, to, c.from, c.to)
		}
	}
	if from, _ := runnerData(nil); from != -1 {
		t.Error("an empty call")
	}
	if from, _ := runnerData([]word{{text: "xargs"}}); from != -1 {
		t.Error("a computed program word")
	}
}

func TestLitWhyBraces(t *testing.T) {
	for _, c := range []struct {
		v    string
		want bool // a refusal
	}{
		{"{}", false},
		{"-I{}", false},
		{"a{}b", false},
		{"{},a}", true},
		{"{a,b}", true},
		{"{}{a,b}", true},
		{"{{}}", true},
		{"{1..3}", true},
		{"{}*", true},
	} {
		if got := litWhy(c.v, false) != ""; got != c.want {
			t.Errorf("%q: refusal %v, want %v", c.v, got, c.want)
		}
	}
}
