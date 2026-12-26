package reviewledger

import (
	"strings"
	"testing"
)

// TestReview574ReplWordBrace: `{` is the default replacement string of
// parallel and find, so a word holding it is refused with no replacement
// string defined at all.
func TestReview574ReplWordBrace(t *testing.T) {
	err := replWord("parallel", "a{b", nil)
	if err == nil || !strings.Contains(err.Error(), "holds a replacement string") {
		t.Fatalf("replWord a{b = %v", err)
	}
	if err := replWord("parallel", "ab", nil); err != nil {
		t.Fatalf("replWord ab = %v", err)
	}
}

// TestReview574XargsScanComputedValue: a computed value of an option that
// takes one may be nothing, so the scan stops AT it and the caller refuses it.
func TestReview574XargsScanComputedValue(t *testing.T) {
	for _, c := range []struct {
		name string
		ws   []word
	}{
		{"long option", []word{{text: "xargs", static: true}, {text: "--max-args", static: true}, {text: "$X"}, {text: "ls", static: true}}},
		{"short option", []word{{text: "xargs", static: true}, {text: "-n", static: true}, {text: "$X"}, {text: "ls", static: true}}},
	} {
		at, _ := xargsScan(c.ws)
		if at != 2 {
			t.Errorf("%s: xargsScan stopped at %d, want 2 (the computed word)", c.name, at)
		}
	}
}

// noPanic runs f and turns a crash into a test failure: a guard that exists
// to keep an index in range is asserted by its input, not by luck.
func mustNotPanic(t *testing.T, name string, f func()) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("%s: panicked: %v", name, r)
		}
	}()
	f()
}

// TestReview574ParseBashFirst: text Bash accepts is returned as Bash parsed it,
// not handed to the zsh parser, which reads some of it differently or not at all.
func TestReview574ParseBashFirst(t *testing.T) {
	for _, s := range []string{
		"coproc cat",
		"echo ${a@Q}",
		"declare -A m=([a]=1); echo ${m[a]}",
		"echo ${a:?x}; [[ $a =~ ^b ]]",
		"cat <<<\"$(echo x)\" |& cat",
		"echo {a,b}$((1+2)); exec 3<>/dev/null",
		"case x in x) echo a;;& *) echo b;; esac",
	} {
		mustNotPanic(t, s, func() {
			f, err := parseShell(s)
			if err != nil || f == nil {
				t.Errorf("parseShell(%q) = %v, %v", s, f, err)
			}
		})
	}
}

// TestReview574ScriptReplacement: an interpreter whose script is a replacement
// string runs whatever the input names.
func TestReview574ScriptReplacement(t *testing.T) {
	for _, c := range []struct {
		name  string
		cmd   []word
		repls []string
		want  string
	}{
		{"find brace", staticWords("python", "{}"), nil, "on the script {}"},
		{"parallel dot", staticWords("python", "{.}"), nil, "on the script {.}"},
		{"xargs -I", staticWords("perl", "-w", "X"), []string{"X"}, "holds the replacement string X"},
		{"xargs -I inside", staticWords("perl", "fooXbar"), []string{"X"}, "holds the replacement string X"},
	} {
		err := runnerCommandErr("runner", c.cmd, c.repls)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want it to contain %q", c.name, err, c.want)
		}
	}
	if err := runnerCommandErr("runner", staticWords("awk", "{print $1}"), []string{"X"}); err != nil {
		t.Errorf("awk program text refused: %v", err)
	}
}

// TestReview574ComputedOptionValue: a computed word where an option's value
// stands (or no word at all) is refused, never indexed past the end.
func TestReview574ComputedOptionValue(t *testing.T) {
	mustNotPanic(t, "parallel --jobs <computed>", func() {
		_, _, err := parallelScan([]word{{text: "parallel", static: true}, {text: "--jobs", static: true}, {text: "$X"}, {text: "ls", static: true}})
		if err == nil || !strings.Contains(err.Error(), "a computed word stands where its value should") {
			t.Errorf("err = %v", err)
		}
	})
	mustNotPanic(t, "parallel --jobs <end>", func() {
		if _, _, err := parallelScan(staticWords("parallel", "--jobs")); err == nil {
			t.Error("parallel --jobs with no value and no command accepted")
		}
	})
	mustNotPanic(t, "parallel -j <computed>", func() {
		_, _, err := parallelScan([]word{{text: "parallel", static: true}, {text: "-j", static: true}, {text: "$X"}, {text: "ls", static: true}})
		if err == nil || !strings.Contains(err.Error(), "a computed word stands where its value should") {
			t.Errorf("err = %v", err)
		}
	})
	mustNotPanic(t, "parallel -j <end>", func() {
		if _, _, err := parallelScan(staticWords("parallel", "-j")); err == nil {
			t.Error("parallel -j with no value and no command accepted")
		}
	})
	mustNotPanic(t, "parallel <empty word>", func() {
		_, _, err := parallelScan(staticWords("parallel", ""))
		if err == nil || !strings.Contains(err.Error(), "an empty command word") {
			t.Errorf("err = %v", err)
		}
	})
	mustNotPanic(t, "optionalTakes past the end", func() {
		if took, err := optionalTakes(staticWords("parallel", "-e"), 2, false); took || err != nil {
			t.Errorf("optionalTakes = %v, %v", took, err)
		}
	})
}

// TestReview574PanicGuards: the guards the sweep only saw as a crash are
// asserted by their values on both sides.
func TestReview574PanicGuards(t *testing.T) {
	mustNotPanic(t, "runnerData(nil)", func() {
		if from, to := runnerData(nil); from != -1 || to != -1 {
			t.Errorf("runnerData(nil) = %d, %d", from, to)
		}
	})
	if from, to := runnerData([]word{{text: "xargs"}, {text: "echo", static: true}, {text: "hi", static: true}}); from != -1 || to != -1 {
		t.Errorf("runnerData(computed) = %d, %d", from, to)
	}
	// a nested xargs or parallel with no command runs nothing: accepted
	mustNotPanic(t, "bare nested xargs", func() {
		if err := runnerCommandErr("find", staticWords("xargs"), nil); err != nil {
			t.Errorf("bare nested xargs: %v", err)
		}
	})
	mustNotPanic(t, "nested parallel --help", func() {
		if err := runnerCommandErr("find", staticWords("parallel", "--help"), nil); err != nil {
			t.Errorf("nested parallel --help: %v", err)
		}
	})
	// and a nested one with a command is judged on that command
	if err := runnerCommandErr("find", staticWords("xargs", "sh"), nil); err == nil {
		t.Error("nested xargs sh accepted")
	}
}

// TestReview574RunnerGuards asserts the message of each guard of
// runnerCommandErr, not only that some refusal happens.
func TestReview574RunnerGuards(t *testing.T) {
	for _, c := range []struct {
		name  string
		cmd   []word
		repls []string
		want  string
	}{
		{"computed program", []word{{text: "$X"}}, nil, "the program word is computed"},
		{"nested xargs option", staticWords("xargs", "-n", "X", "ls"), []string{"X"}, "holds the replacement string X"},
		{"nested parallel option", staticWords("parallel", "-j", "X", "ls"), []string{"X"}, "holds the replacement string X"},
	} {
		err := runnerCommandErr("xargs", c.cmd, c.repls)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want it to contain %q", c.name, err, c.want)
		}
	}
}
