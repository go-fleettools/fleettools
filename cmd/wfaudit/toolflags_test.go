package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestDroppableFlags(t *testing.T) {
	cases := []struct {
		name   string
		words  []string
		want   string
		refuse bool
	}{
		{"none", nil, "", false},
		{"verbose is output only", []string{"-v"}, "-v", false},
		{"tags changes the build", []string{"-tags=foo"}, "", true},
		{"tags word", []string{"-tags", "foo"}, "", true},
		{"race", []string{"-race"}, "", true},
		{"trimpath", []string{"-trimpath"}, "", true},
		{"mod", []string{"-mod=readonly"}, "", true},
		{"bare buildvcs is boolean", []string{"-buildvcs"}, "", true},
		{"buildvcs=false", []string{"-buildvcs=false"}, "", true},
		{"ldflags", []string{"-ldflags", "-s -w"}, "", true},
		{"gcflags", []string{"-gcflags=all=-N"}, "", true},
		{"-n", []string{"-n"}, "", true},
		{"-x", []string{"-x"}, "", true},
		{"-C", []string{"-C", "dir"}, "", true},
		{"-exec", []string{"-exec", "sudo"}, "", true},
		{"one build flag among -v", []string{"-v", "-race"}, "", true},
	}
	for _, c := range cases {
		got, why := droppableFlags(c.words)
		if (why != "") != c.refuse || strings.Join(got, " ") != c.want {
			t.Errorf("%s: droppableFlags(%q) = %q, %q; want %q refuse=%v", c.name, c.words, got, why, c.want, c.refuse)
		}
	}
}

func TestGoRunFlagWords(t *testing.T) {
	for in, want := range map[string]string{
		"go run -v -tags x pkg@v1 --a": "-v -tags x",
		"go run pkg@v1 -v":             "",
		"X=1 go run -trimpath pkg@v1":  "-trimpath",
		"go install -v pkg@v1":         "",
	} {
		if got := strings.Join(goRunFlagWords(in), " "); got != want {
			t.Errorf("%q: got %q want %q", in, got, want)
		}
	}
}

// fixOne runs --fix on a one-step workflow and returns the rewritten workflow
// and the report.
func fixOne(t *testing.T, step string) (wf, report string) {
	t.Helper()
	dir := fixtureRepo(t, "name: ci\non: push\njobs:\n  j:\n    runs-on: ubuntu-latest\n    steps:\n      - uses: actions/checkout@v7\n      - run: "+step+"\n")
	var calls []call
	var out bytes.Buffer
	if _, _, err := fixRepo(&out, dir, "github.com/o/r", fakeGo(&calls)); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, ".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b), out.String()
}

const toolPin = "github.com/go-fleettools/fuzzrun@v0.1.0"

func TestFixDropsAnOutputOnlyFlagAndSaysSo(t *testing.T) {
	wf, report := fixOne(t, "go run -v "+toolPin+" run --x")
	want := `"$(go -C "${{ github.workspace }}/tools/fuzzrun" tool -n github.com/go-fleettools/fuzzrun)" run --x`
	if !strings.Contains(wf, want) {
		t.Fatalf("missing %s in\n%s", want, wf)
	}
	if !strings.Contains(report, "dropping -v: ci.yml:8 ") {
		t.Errorf("report does not say -v was dropped: %q", report)
	}
}

func TestFixLeavesABuildFlagAlone(t *testing.T) {
	for _, fl := range []string{"-tags=foo", "-tags foo", "-race", "-trimpath", "-mod=mod", "-buildvcs", "-ldflags=-s", "-exec sudo", "-n", "-C dir", "-v -race"} {
		step := "go run " + fl + " " + toolPin + " run"
		wf, report := fixOne(t, step)
		if !strings.Contains(wf, step) || strings.Contains(wf, "tool -n") {
			t.Errorf("%s: step was rewritten:\n%s", fl, wf)
		}
		if !strings.Contains(report, "left alone: ci.yml:8 ") || !strings.Contains(report, "changes the build") {
			t.Errorf("%s: report lacks the file:line refusal: %q", fl, report)
		}
	}
}

// runIn runs a command in dir and returns its stdout.
func runIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOTOOLCHAIN=local", "GOFLAGS=")
	var so, se bytes.Buffer
	cmd.Stdout, cmd.Stderr = &so, &se
	if err := cmd.Run(); err != nil {
		t.Fatalf("%v: %v\n%s", args, err, se.String())
	}
	return strings.TrimSpace(so.String())
}

// TestRewriteShapeIsEquivalentToGoRun proves, with a tool whose output shows
// the build tags it was built with (testdata/tagtool), that what --fix emits
// is the binary `go run` would have run: a -v-only step builds the same tool,
// and the steps it leaves alone are exactly those where go tool would build a
// different one (go tool takes no -tags, and GOFLAGS does not reach it).
func TestRewriteShapeIsEquivalentToGoRun(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go command")
	}
	dir, err := filepath.Abs(filepath.Join("testdata", "tagtool"))
	if err != nil {
		t.Fatal(err)
	}
	toolOut := func(env ...string) string {
		cmd := exec.Command("go", "tool", "-n", "example.com/tagtool")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), append(env, "GOTOOLCHAIN=local")...)
		var so, se bytes.Buffer
		cmd.Stdout, cmd.Stderr = &so, &se
		if err := cmd.Run(); err != nil {
			t.Fatalf("go tool -n: %v\n%s", err, se.String())
		}
		return runIn(t, dir, strings.TrimSpace(so.String()))
	}
	// The old shape is rejected by go tool's own usage parser.
	if err := exec.Command("go", "tool", "-n", "-v", "vet").Run(); err == nil {
		t.Fatal("go tool -n -v vet unexpectedly succeeded: the premise changed")
	}
	// -v only: the rewritten step runs the binary go run -v runs.
	if got, want := toolOut(), runIn(t, dir, "go", "run", "-v", "."); got != want {
		t.Errorf("-v-only rewrite builds %q, go run -v builds %q", got, want)
	}
	// A build flag: go tool (with the flag moved to GOFLAGS) builds another
	// binary, so the step must be left alone.
	if runIn(t, dir, "go", "run", "-tags=foo", ".") == toolOut("GOFLAGS=-tags=foo") {
		t.Fatal("GOFLAGS reached go tool: the premise of leaving -tags steps alone changed")
	}
	for _, fl := range []string{"-tags=foo"} {
		step := "go run " + fl + " " + toolPin + " run"
		if wf, _ := fixOne(t, step); !strings.Contains(wf, step) {
			t.Errorf("%s: the step was not left alone", fl)
		}
	}
}
