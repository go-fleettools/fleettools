package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestGoflagsFor(t *testing.T) {
	cases := []struct {
		name   string
		words  []string
		want   string // GOFLAGS value; "" with refuse set when none exists
		refuse bool
	}{
		{"none", nil, "", false},
		{"verbose", []string{"-v"}, "-v", false},
		{"trimpath", []string{"-trimpath"}, "-trimpath", false},
		{"race", []string{"-race"}, "-race", false},
		{"tags equals", []string{"-tags=a,b"}, "-tags=a,b", false},
		{"tags word", []string{"-tags", "a"}, "-tags=a", false},
		{"mod readonly", []string{"-mod=readonly"}, "-mod=readonly", false},
		{"mod mod word", []string{"-mod", "mod"}, "-mod=mod", false},
		{"several", []string{"-v", "-trimpath", "-tags=x"}, "-v -trimpath -tags=x", false},
		{"mod vendor is the side module's", []string{"-mod=vendor"}, "", true},
		{"tags with a space", []string{`-tags="a b"`}, "", true},
		{"tags with a dollar", []string{"-tags=$X"}, "", true},
		{"ldflags has spaces", []string{"-ldflags", "-s -w"}, "", true},
		{"-n is not a build flag here", []string{"-n"}, "", true},
		{"-x", []string{"-x"}, "", true},
		{"-C", []string{"-C", "dir"}, "", true},
		{"-exec", []string{"-exec", "sudo"}, "", true},
		{"-modfile", []string{"-modfile=x.mod"}, "", true},
		{"-v=false", []string{"-v=false"}, "", true},
		{"missing value", []string{"-tags"}, "", true},
		{"one bad among good", []string{"-v", "-exec", "x"}, "", true},
	}
	for _, c := range cases {
		got, why := goflagsFor(c.words)
		if (why != "") != c.refuse || got != c.want {
			t.Errorf("%s: goflagsFor(%q) = %q, %q; want %q refuse=%v", c.name, c.words, got, why, c.want, c.refuse)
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

// fixOne runs --fix on a one-step workflow and returns the step text, the
// report and the rewritten workflow.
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

func TestFixMovesBuildFlagsToGOFLAGS(t *testing.T) {
	wf, _ := fixOne(t, "go run -v -tags x "+toolPin+" run --x")
	want := `"$(GOFLAGS="${GOFLAGS:+$GOFLAGS }-v -tags=x" go -C "${{ github.workspace }}/tools/fuzzrun" tool -n github.com/go-fleettools/fuzzrun)" run --x`
	if !strings.Contains(wf, want) {
		t.Fatalf("missing %s in\n%s", want, wf)
	}
}

func TestFixLeavesAnUnmovableFlagAlone(t *testing.T) {
	for _, fl := range []string{"-exec sudo", "-ldflags=-s", "-n", "-mod=vendor", "-C dir"} {
		step := "go run " + fl + " " + toolPin + " run"
		wf, report := fixOne(t, step)
		if !strings.Contains(wf, step) || strings.Contains(wf, "tool -n") {
			t.Errorf("%s: step was rewritten:\n%s", fl, wf)
		}
		if !strings.Contains(report, "left alone: ci.yml:8 ") || !strings.Contains(report, "cannot move to go tool") {
			t.Errorf("%s: report lacks file:line refusal: %q", fl, report)
		}
	}
}

// TestEmittedGoToolLineIsAcceptedByGo runs what --fix emits against the real
// go tool usage parser: only -n may follow `tool`, and the GOFLAGS value must
// be accepted by the go command. A rejected flag can never be emitted again.
func TestEmittedGoToolLineIsAcceptedByGo(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go command")
	}
	// The usage parser rejects the old shape.
	if err := exec.Command("go", "tool", "-n", "-v", "vet").Run(); err == nil {
		t.Fatal("go tool -n -v vet unexpectedly succeeded: the premise changed")
	}
	for _, flags := range []string{"-v", "-trimpath", "-race", "-tags x", "-mod=readonly", "-v -trimpath -tags=a,b"} {
		wf, _ := fixOne(t, "go run "+flags+" "+toolPin+" run")
		i := strings.Index(wf, " tool ")
		if i < 0 {
			t.Fatalf("%s: no go tool emitted:\n%s", flags, wf)
		}
		rest := strings.Fields(wf[i+len(" tool "):])
		if rest[0] != "-n" || !strings.HasPrefix(rest[1], "github.com/") {
			t.Fatalf("%s: go tool is followed by %q, want -n pkg only", flags, rest[:2])
		}
		val, why := goflagsFor(goRunFlagWords("go run " + flags + " " + toolPin))
		if why != "" {
			t.Fatal(why)
		}
		cmd := exec.Command("go", "tool", "-n", "vet")
		cmd.Dir = t.TempDir()
		cmd.Env = append(os.Environ(), "GOFLAGS="+val, "GOTOOLCHAIN=local")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("GOFLAGS=%q go tool -n vet: %v\n%s", val, err, out)
		}
	}
}
