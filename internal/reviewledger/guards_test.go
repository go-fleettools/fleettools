package reviewledger

import (
	"strings"
	"testing"

	"mvdan.cc/sh/v3/syntax"
)

// A word of the program position that is not static is acceptable only as a
// flag or an assignment spelled whole: a fixed dash or a part that is not a
// literal does not make it one.
func TestDynamicProgramOKByValue(t *testing.T) {
	for _, c := range []struct {
		word string
		want bool
	}{
		{`FOO=$HOME`, true},
		{`-n"$X"`, false},
		{`${X}-n`, false},
		{`$X`, false},
		{`"$X"`, false},
		{`-"$X"`, false},
	} {
		f, err := syntax.NewParser().Parse(strings.NewReader("env "+c.word), "")
		if err != nil {
			t.Fatal(err)
		}
		ce := f.Stmts[0].Cmd.(*syntax.CallExpr)
		if got := dynamicProgramOK(ce.Args[1]); got != c.want {
			t.Errorf("dynamicProgramOK(%s) = %v, want %v", c.word, got, c.want)
		}
	}
}

// A word that is not static ends the option letters before a script: the text
// it leaves behind is not a flag that can be skipped.
func TestShellRunsLiteralFileDynamicWord(t *testing.T) {
	ws := []word{{text: "-x", static: false, why: "a parameter"}, {text: "./a.sh", static: true}}
	if shellRunsLiteralFile(ws) {
		t.Error("a dynamic word before the script was skipped as an option")
	}
}

// emitsText: a brief call is judged by its command, and a call with no word
// writes nothing it can be told from.
func TestEmitsTextByValue(t *testing.T) {
	if !emitsText(nil) {
		t.Error("emitsText(no words) = false, want true")
	}
	for _, c := range []struct {
		cmd  string
		want bool
	}{
		{`echo a`, true},
		{`printf a`, true},
		{`cat f`, true},
		{`git grep a`, false},
		{`brief -n 4 -- echo a`, true},
		{`brief -n 4 -- git grep a`, false},
		{`brief -n 4`, true},
		{`man a`, false},
	} {
		if got := emitsText(firstCallWords(t, c.cmd)); got != c.want {
			t.Errorf("emitsText(%q) = %v, want %v", c.cmd, got, c.want)
		}
	}
}

// harmlessMention on a single word that is not a data argument: a file whose
// name only contains a gated tool's name is no invocation, the bare name is.
func TestHarmlessMentionByName(t *testing.T) {
	for _, c := range []struct {
		src  string
		want bool
	}{
		{`ghmerge.md`, true},
		{`notes/ghmerge-log`, true},
		{`ghmerge`, false},
		{`/home/u/.local/bin/ghmerge`, false},
	} {
		if got := harmlessMention(c.src, false, false); got != c.want {
			t.Errorf("harmlessMention(%q) = %v, want %v", c.src, got, c.want)
		}
	}
}
