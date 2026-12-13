package main

import (
	"strings"
	"testing"
)

// Security review, round 3, of #566 at 26e2bb0. UNTRACKED witnesses, same shape
// as round 2: q imports the package the base breaks, so q is never compiled.

const (
	sec3MacCI   = "jobs:\n  test:\n    runs-on: macos-latest\n    steps:\n      - run: go vet ./...\n"
	sec3BuildCI = "jobs:\n  test:\n    runs-on: ubuntu-latest\n    steps:\n      - run: go build ./...\n"
	sec3CgoOld  = "package q\n\n/*\ntypedef int T;\n*/\nimport `C`\n\nvar X C.T = 1\n"
	sec3CgoNew  = "package q\n\n/*\ntypedef struct { int a; } T;\n*/\nimport `C`\n\nvar X C.T = 1\n"
	sec3Forged  = ":100644 100644 a b c"
)

var sec3Cases = []sec2Case{
	{
		name: "cgo preamble changed under a raw-string import of C",
		base: map[string]string{".github/workflows/ci.yml": sec3MacCI, "q/c.go": sec3CgoOld},
		rel:  "q/c.go", body: sec3CgoNew,
	},
	{
		name: "cgo preamble changed under an escaped import of C",
		base: map[string]string{".github/workflows/ci.yml": sec3MacCI, "q/c.go": strings.ReplaceAll(sec3CgoOld, "`C`", `"\x43"`)},
		rel:  "q/c.go", body: strings.ReplaceAll(sec3CgoNew, "`C`", `"\x43"`),
	},
	{
		name: "a C header with a documentation extension",
		base: map[string]string{".github/workflows/ci.yml": sec3MacCI,
			"q/c.go":     "package q\n\n// #include \"defs.txt\"\nimport \"C\"\n\nvar X C.T = 1\n",
			"q/defs.txt": "typedef int T;\n"},
		rel: "q/defs.txt", body: "typedef struct { int a; } T;\n",
	},
	{
		name: "a +build comment added below the package clause",
		base: map[string]string{"q/x.go": "package q\n\nfunc F() {}\n"},
		rel:  "q/x.go", body: "package q\n\n//+build never\n\nfunc F() {}\n",
	},
	{
		name: "a directive added after a block comment on its line (build lane)",
		base: map[string]string{".github/workflows/ci.yml": sec3BuildCI, "q/x.go": "package q\n\nfunc F() {}\n"},
		rel:  "q/x.go", body: "package q\n\n/**/ //go:linkname F runtime.x\nfunc F() {}\n",
	},
	{
		name: "a trailing directive added (build lane)",
		base: map[string]string{".github/workflows/ci.yml": sec3BuildCI, "q/x.go": "package q\n\nvar A = 1\n\nfunc F() {}\n"},
		rel:  "q/x.go", body: "package q\n\nvar A = 1 //go:linkname F runtime.x\n\nfunc F() {}\n",
	},
	{
		name: "a directive defused inside a block comment (build lane)",
		base: map[string]string{".github/workflows/ci.yml": sec3BuildCI,
			"q/x.go": "package q\n\nimport _ \"unsafe\"\n\n//go:linkname f runtime.nanotime\nfunc f() int64\n"},
		rel: "q/x.go", body: "package q\n\nimport _ \"unsafe\"\n\n/*\n//go:linkname f runtime.nanotime\n*/\nfunc f() int64\n",
	},
	{
		name: "a path that reads as a raw diff record",
		base: map[string]string{
			"go.mod":               "module example.test\n\ngo 1.27\n\nrequire example.test/dep v0.0.0\n\nreplace example.test/dep => \"./" + sec3Forged + "\"\n",
			sec3Forged + "/go.mod": "module example.test/dep\n\ngo 1.27\n",
			sec3Forged + "/d.go":   "package dep\n\nfunc G() int { return 1 }\n",
			"q/use.go":             "package q\n\nimport \"example.test/dep\"\n\nvar X int = dep.G()\n",
		},
		rel: sec3Forged + "/d.go", body: "package dep\n\nfunc G() string { return \"s\" }\n",
	},
}

func TestSec566R3Inherited(t *testing.T) {
	for _, c := range sec3Cases {
		t.Run(c.name, func(t *testing.T) {
			msg := vetRun(t, sec2Repo(t, c, true))
			t.Logf("stderr: %q", msg)
			if strings.Contains(msg, "inherited from base") || strings.Contains(msg, "recorded a vet pass") {
				t.Fatalf("the diff changes what is compiled in q (see the control), and it was filed as inherited")
			}
		})
	}
}

// Control A: on a base with no finding the same diff is a vet failure.
func TestSec566R3ControlDiff(t *testing.T) {
	for _, c := range sec3Cases {
		t.Run(c.name, func(t *testing.T) {
			msg := vetRun(t, sec2Repo(t, c, false))
			t.Logf("stderr: %q", msg)
			if strings.Contains(msg, "recorded a vet pass") {
				t.Fatalf("control: the diff adds no finding, so the witness shows nothing")
			}
		})
	}
}

// Control B: on a base with no finding and NO diff body change, the fixture passes
// (so control A's failure is the diff's, not the fixture's).
func TestSec566R3ControlFixture(t *testing.T) {
	for _, c := range sec3Cases {
		t.Run(c.name, func(t *testing.T) {
			c2 := c
			c2.rel, c2.body = "NOTES.md", "x\n"
			msg := vetRun(t, sec2Repo(t, c2, false))
			t.Logf("stderr: %q", msg)
			if !strings.Contains(msg, "recorded a vet pass") {
				t.Fatalf("control: the fixture itself does not pass on a clean base")
			}
		})
	}
}
