package main

import (
	"strings"
	"testing"
)

// A root-level file whose NAME looks like a `git diff --raw -z` header token is
// taken for a header by touchedBy (inherit.go:164-172) and its content is never judged.
const colonName = ":100644 100644 0000000 0000000 z.go"

func TestRev566R2ColonNamedPathIsSkippedByTouchedBy(t *testing.T) {
	if !touchCase(t, func(d string) { write(t, d, colonName, "package a\n") }) {
		t.Fatalf("a new root file named like a raw-diff header is not judged at all")
	}
}

// A directive MOVED between declarations: directives() keeps the same ordered
// list, the printer drops comments, so sameSemantics says "same code".
// r imports q, so `go vet ./r` COMPILES q (export data) and the compiler's
// directive errors surface; go/types alone does not see them.
const rImportsQ = "package r\n\nimport _ \"example.test/q\"\n"

var rev566Moves = []sec2Case{
	{
		name: "//go:noinline moved into a function body (misplaced compiler directive)",
		base: map[string]string{"q/m.go": "package q\n\n//go:noinline\nfunc F() int { return 1 }\n\nfunc G() int {\n\treturn 2\n}\n", "r/r.go": rImportsQ},
		rel:  "q/m.go", body: "package q\n\nfunc F() int { return 1 }\n\nfunc G() int {\n\t//go:noinline\n\treturn 2\n}\n",
	},
	{
		name: "//go:embed moved onto a variable of type int",
		base: map[string]string{"q/m.go": "package q\n\nimport _ \"embed\"\n\n//go:embed x.txt\nvar A string\n\nvar N int\n", "q/x.txt": "hi\n", "r/r.go": rImportsQ},
		rel:  "q/m.go", body: "package q\n\nimport _ \"embed\"\n\nvar A string\n\n//go:embed x.txt\nvar N int\n",
	},
}

func TestRev566R2AMovedDirectiveIsNotInherited(t *testing.T) {
	for _, c := range rev566Moves {
		t.Run(c.name, func(t *testing.T) {
			if sameSemantics([]byte(c.base[c.rel]), []byte(c.body)) {
				t.Errorf("sameSemantics: a directive moved to another declaration is the same code")
			}
			msg := vetRun(t, sec2Repo(t, c, true))
			if strings.Contains(msg, "inherited from base") || strings.Contains(msg, "recorded a vet pass") {
				t.Fatalf("filed as inherited: %q", msg)
			}
		})
	}
}

func TestRev566R2AMovedDirectiveControl(t *testing.T) {
	for _, c := range rev566Moves {
		t.Run(c.name, func(t *testing.T) {
			msg := vetRun(t, sec2Repo(t, c, false))
			t.Logf("control: %q", msg)
			if strings.Contains(msg, "recorded a vet pass") {
				t.Fatalf("control: the diff adds no finding: %q", msg)
			}
		})
	}
}
