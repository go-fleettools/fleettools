package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// R1: one `go install` with a literal pin and an unresolvable variable pin.
// The variable pin is refused alone, the literal one is rewritten, and the
// command becomes `go -C side install a b@${NOPE}`: a module-mode install in
// the side module that still carries a pkg@version argument.
func TestReviewWFMixedRefusalInOneInstall(t *testing.T) {
	wf := "name: ci\non: push\njobs:\n  a:\n    runs-on: x\n    steps:\n      - uses: actions/checkout@v7\n      - run: go install github.com/o/p/cmd/a@v1.0.0 github.com/o/p/cmd/b@${NOPE}\n"
	dir := fixtureRepo(t, wf)
	var calls []call
	var out bytes.Buffer
	if _, _, err := fixRepo(&out, dir, "github.com/o/r", fakeGo(&calls)); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, ".github", "workflows", "ci.yml"))
	if string(b) != wf {
		t.Errorf("the command was rewritten in part:\n%s\noutput:\n%s", b, out.String())
	}
	if g := getCalls(calls); len(g) != 0 {
		t.Errorf("a side module was made for a half-rewritten command: %v", g)
	}
}

// R2: shell forms that set the variable and scriptSets does not see.
func TestReviewWFScriptSetsMisses(t *testing.T) {
	for _, s := range []string{
		"while read -r V; do go install x@$V; done < tools.txt",
		"read -t 5 V",
		"read -p \"version? \" V",
		"printf -v V '%s' v9",
		". ./versions.env",
		"source versions.env",
		"set -a; . ci/versions; set +a",
		"eval \"$(cat versions)\"",
		"{ echo 'V<<EOF'; echo v9; echo EOF; } >> \"$GITHUB_ENV\"",
	} {
		if !scriptSets(s, "V") {
			t.Errorf("scriptSets missed %q", s)
		}
	}
}

// R2 end to end: a `while read` loop over a versions file is pinned to the
// env: default instead of being left alone.
func TestReviewWFWhileReadLoopIsPinned(t *testing.T) {
	wf := "name: ci\non: push\nenv:\n  V: v1.0.0\njobs:\n  a:\n    runs-on: x\n    steps:\n      - uses: actions/checkout@v7\n      - run: |\n          while read -r V; do go install github.com/o/p/cmd/a@$V; done < tools.txt\n"
	dir := fixtureRepo(t, wf)
	var calls []call
	var out bytes.Buffer
	if _, _, err := fixRepo(&out, dir, "github.com/o/r", fakeGo(&calls)); err != nil {
		t.Fatal(err)
	}
	if g := getCalls(calls); len(g) != 0 {
		t.Errorf("pinned a loop variable to its env default: %v\n%s", g, out.String())
	}
}

// R3: a YAML null passes literalVerRE as the text "null"; GitHub gives the
// step an empty string, and `go get -tool pkg@null` aborts the whole fix.
func TestReviewWFNullEnvValue(t *testing.T) {
	for _, v := range []string{"null", "Null", "NULL"} {
		wf := "name: ci\non: push\nenv:\n  V: " + v + "\njobs:\n  a:\n    runs-on: x\n    steps:\n      - uses: actions/checkout@v7\n      - run: go run github.com/o/p/cmd/a@${V} x\n"
		dir := fixtureRepo(t, wf)
		var calls []call
		var out bytes.Buffer
		if _, _, err := fixRepo(&out, dir, "github.com/o/r", fakeGo(&calls)); err != nil {
			t.Fatal(err)
		}
		for _, g := range getCalls(calls) {
			if strings.HasSuffix(g, "@"+v) {
				t.Errorf("%s: a YAML null reached go get: %q", v, g)
			}
		}
	}
}
