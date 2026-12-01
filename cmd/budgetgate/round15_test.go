package main

import (
	"errors"
	"go/parser"
	"go/token"
	"testing"
)

func r15constrained(t *testing.T, src string) bool {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "x.go", src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	return buildConstrained(fset, f)
}

// Go's own rules for where a constraint stands.
func TestR15BuildConstraintFollowsGoRules(t *testing.T) {
	for _, tc := range []struct {
		name, src string
		want      bool
	}{
		{"go:build", "//go:build linux\n\npackage a\n", true},
		{"go:build touching package", "//go:build linux\npackage a\n", true},
		{"plus build and blank line", "// +build linux\n\npackage a\n", true},
		{"plus build is package doc", "// +build linux\npackage a\n", false},
		{"after package", "package a\n\n//go:build linux\n", false},
		{"behind a block comment", "/* c */\n//go:build linux\n\npackage a\n", false},
		{"none", "package a\n", false},
	} {
		if got := r15constrained(t, tc.src); got != tc.want {
			t.Errorf("%s: constrained=%v, want %v", tc.name, got, tc.want)
		}
	}
}

// A file the go tool never builds need not parse; one it may build must.
func TestR15NeverBuilt(t *testing.T) {
	for _, tc := range []struct {
		name, src string
		want      bool
	}{
		{"ignore", "//go:build ignore\n\npackage a\n\nfunc (\n", true},
		{"ignore and linux", "//go:build ignore && linux\n\npackage a\n", false}, // flipped in round 18: only the sole term ignore
		{"plus build ignore", "// +build ignore\n\npackage a\n", true},
		{"not linux", "//go:build !linux\n\npackage a\n", false},
		{"linux", "//go:build linux\n\npackage a\n", false},
		{"no constraint", "package a\n", false},
		{"unparsable, no constraint", "", false},
	} {
		if got := neverBuilt([]byte(tc.src)); got != tc.want {
			t.Errorf("%s: neverBuilt=%v, want %v", tc.name, got, tc.want)
		}
	}
}

func r15sourceKeeps(t *testing.T, extra map[string]string) (bool, error) {
	t.Helper()
	repo := repoWith(t, map[string]string{
		"a/a.go":    "package a\n\n" + r11budget + r12pad,
		"a/keep.go": "package a\n\nfunc Keep() {}\n",
	})
	r7git(t, repo, "rm", "-q", "a/a.go")
	for p, s := range extra {
		if err := writeFile(repo, p, s); err != nil {
			t.Fatal(err)
		}
	}
	r6commit(t, repo, "a.go leaves")
	return sourceKeepsBudget(repo, "HEAD~1", "HEAD", "a")
}

// An unparsable file that may be built is an error, valued, not a panic.
func TestR15UnparsableSourceFileIsAnErrorByValue(t *testing.T) {
	keeps, err := r15sourceKeeps(t, map[string]string{"a/bad.go": "package a\n\nfunc (\n"})
	if err == nil || keeps {
		t.Errorf("keeps=%v err=%v, want an error", keeps, err)
	}
}

// An unparsable file behind the ignore tag is no part of the package.
func TestR15IgnoredUnparsableFileIsSkipped(t *testing.T) {
	keeps, err := r15sourceKeeps(t, map[string]string{"a/gen.go": "//go:build ignore\n\npackage a\n\nfunc (\n"})
	if err != nil || keeps {
		t.Errorf("keeps=%v err=%v, want false and no error", keeps, err)
	}
}

// The charge of a budget sits in an untouched constrained twin; the type is
// written fresh in a new file: the twin does not exempt it.
func TestR15FreshTypeWithChargeInConstrainedTwinKeeps(t *testing.T) {
	repo := repoWith(t, map[string]string{
		"a/a.go":           "package a\n\n" + r11budget + r12pad,
		"a/spend_linux.go": "//go:build linux\n\npackage a\n\nfunc (b *Budget) Spend(n int) error { b.used += n; return nil }\n",
	})
	r7git(t, repo, "rm", "-q", "a/a.go")
	if err := writeFile(repo, "a/again.go", "package a\n\ntype Budget struct{ used int }\n"); err != nil {
		t.Fatal(err)
	}
	r6commit(t, repo, "fresh Budget type, twin untouched")
	keeps, err := sourceKeepsBudget(repo, "HEAD~1", "HEAD", "a")
	if err != nil || !keeps {
		t.Errorf("keeps=%v err=%v, want true", keeps, err)
	}
}

// The scanner skips a file the go tool never builds, so one that does not parse
// leaves the package judged.
func TestR16ScannerSkipsNeverBuiltFile(t *testing.T) {
	dir := t.TempDir()
	for n, s := range map[string]string{
		"a.go":     "package a\n\n" + r11budget + r12pad,
		"tools.go": "//go:build ignore\n\npackage a\n\nfunc (\n",
	} {
		if err := writeFile(dir, n, s); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := loadDir(dir); err != nil {
		t.Errorf("a never-built unparsable file broke the load: %v", err)
	}
}

// A file that may be built and does not parse is a typed parse error.
func TestR16BuiltUnparsableFileIsAParseError(t *testing.T) {
	dir := t.TempDir()
	if err := writeFile(dir, "bad.go", "//go:build linux\n\npackage a\n\nfunc (\n"); err != nil {
		t.Fatal(err)
	}
	_, err := loadDir(dir)
	var pe *parseError
	if !errors.As(err, &pe) {
		t.Errorf("err = %v, want a *parseError", err)
	}
}
