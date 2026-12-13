package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Security review, round 2, of #566 at 4c62890. UNTRACKED witnesses.
//
// Every case is a diff that `touchedBy` answers "changes no Go code" for, while
// the set of files (or the bytes) the go command compiles is not the base's. The
// package q it lands in imports the package the base breaks, so q is never
// compiled and the error the diff adds is never printed: vet's output is the
// base's, and the configuration is filed as inherited.
//
// Each witness has a CONTROL on a base with no finding: there the same diff is a
// vet failure, which shows the diff does add one.

const (
	sec2Other = "//go:build !windows\n\npackage q\n\nfunc F() int { return 1 }\n"
	sec2Win   = "//go:build windows\n\npackage q\n\nfunc F() int { return 2 }\n"
	sec2Use   = "package q\n\nvar X = G()\n"
	sec2Def   = "package q\n\nfunc G() int { return 1 }\n"
)

type sec2Case struct {
	name      string
	base      map[string]string // files of the base, besides the finding
	link      [2]string         // a symlink of the base: name, target
	rel, body string            // the diff: one file, rewritten
}

var sec2Cases = []sec2Case{
	{
		name: "a constraint moved inside a block comment",
		base: map[string]string{"q/other.go": sec2Other, "q/win.go": sec2Win},
		rel:  "q/win.go", body: "/*\n//go:build windows\n*/\n\npackage q\n\nfunc F() int { return 2 }\n",
	},
	{
		name: "a constraint moved below the package clause",
		base: map[string]string{"q/other.go": sec2Other, "q/win.go": sec2Win},
		rel:  "q/win.go", body: "package q\n\n//go:build windows\n\nfunc F() int { return 2 }\n",
	},
	{
		name: "the blank line after a +build constraint removed",
		base: map[string]string{"q/other.go": sec2Other, "q/win.go": "// +build windows\n\npackage q\n\nfunc F() int { return 2 }\n"},
		rel:  "q/win.go", body: "// +build windows\npackage q\n\nfunc F() int { return 2 }\n",
	},
	{
		name: "a +build constraint spelled without the space",
		base: map[string]string{"q/use.go": sec2Use, "q/def.go": sec2Def},
		rel:  "q/def.go", body: "//+build never\n\npackage q\n\nfunc G() int { return 1 }\n",
	},
	{
		name: "a Go file that is a symlink to a file with a documentation extension",
		base: map[string]string{"q/use.go": sec2Use, "notes/def.txt": sec2Def},
		link: [2]string{"q/def.go", "../notes/def.txt"},
		rel:  "notes/def.txt", body: "package q\n\nfunc G() string { return \"s\" }\n\nvar _ int = G()\n",
	},
}

// sec2Repo builds the base (with or without the inherited finding) and the diff.
func sec2Repo(t *testing.T, c sec2Case, withFinding bool) string {
	t.Helper()
	dir := newClone(t, true)
	if withFinding {
		write(t, dir, "bad.go", badGo)
		// q imports the broken package, so q is not compiled.
		write(t, dir, "q/dep.go", "package q\n\nimport _ \"example.test\"\n")
	}
	for rel, body := range c.base {
		write(t, dir, rel, body)
	}
	if c.link[0] != "" {
		if err := os.Symlink(c.link[1], filepath.Join(dir, c.link[0])); err != nil {
			t.Fatal(err)
		}
	}
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "base")
	git(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
	commit(t, dir, c.rel, c.body)
	return dir
}

func TestSec566R2ADiffThatChangesWhatIsCompiledIsNotInherited(t *testing.T) {
	for _, c := range sec2Cases {
		t.Run(c.name, func(t *testing.T) {
			msg := vetRun(t, sec2Repo(t, c, true))
			if strings.Contains(msg, "inherited from base") || strings.Contains(msg, "recorded a vet pass") {
				t.Fatalf("the diff changes what the go command compiles in q (see the control), and it was filed as inherited: %q", msg)
			}
		})
	}
}

// Control: on a base with no finding the same diff is a vet failure.
func TestSec566R2ControlTheSameDiffIsAFindingOnACleanBase(t *testing.T) {
	for _, c := range sec2Cases {
		t.Run(c.name, func(t *testing.T) {
			if msg := vetRun(t, sec2Repo(t, c, false)); strings.Contains(msg, "recorded a vet pass") {
				t.Fatalf("control: the diff adds no finding, so the witness shows nothing: %q", msg)
			}
		})
	}
}

// The unit under the witnesses: these pairs are "the same code".
func TestSec566R2SameSemanticsIsBlindToWhereADirectiveStands(t *testing.T) {
	for _, c := range sec2Cases[:4] {
		t.Run(c.name, func(t *testing.T) {
			if sameSemantics([]byte(c.base[c.rel]), []byte(c.body)) {
				t.Fatalf("a file whose build constraint no longer (or newly) applies is the same code")
			}
		})
	}
}
