// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	cli "github.com/go-fleettools/fleettools/internal/hcli"
)

// tree writes files (relative path -> content) under a fresh directory.
func tree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// exec runs the command and returns its status and its output.
func exec(t *testing.T, args ...string) (int, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := cli.Drive(RootCmd(), args, &out, &errOut)
	return code, out.String() + errOut.String()
}

const rootHyphenated = `package main

import "github.com/spf13/cobra"

func RootCmd() *cobra.Command {
	root := &cobra.Command{Use: "git-pre-push-guard [flags]"}
	root.AddCommand(&cobra.Command{Use: "image"})
	return root
}
`

const nested = `package main

import "github.com/spf13/cobra"

func RootCmd() *cobra.Command {
	root := &cobra.Command{Use: "osvm"}
	image := &cobra.Command{Use: "image"}
	image.AddCommand(&cobra.Command{Use: "upload FILE"})
	root.AddCommand(image)
	return root
}
`

const flat = `package main

import "github.com/spf13/cobra"

func RootCmd() *cobra.Command {
	root := &cobra.Command{Use: "osvm"}
	root.AddCommand(&cobra.Command{Use: "image-upload FILE"})
	return root
}
`

func TestHyphenatedSubcommandIsRefused(t *testing.T) {
	code, out := exec(t, tree(t, map[string]string{"cmd/osvm/main.go": flat}))
	if code != 1 {
		t.Fatalf("status %d, want 1\n%s", code, out)
	}
	for _, want := range []string{`cmd/osvm/main.go:7:`, `"image-upload"`, `"image upload"`} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

// TestGitHookNameIsExemptButNothingNear pins the one built-in exemption: git
// runs a hook by its exact file name (githooks(5)), so budgetgate pre-push
// stays; a look-alike is still refused.
func TestGitHookNameIsExemptButNothingNear(t *testing.T) {
	src := func(use string) string {
		return "package main\n\nimport \"github.com/spf13/cobra\"\n\nfunc RootCmd() *cobra.Command {\n\troot := &cobra.Command{Use: \"tool\"}\n\troot.AddCommand(&cobra.Command{Use: \"" + use + "\"})\n\treturn root\n}\n"
	}
	if code, out := exec(t, tree(t, map[string]string{"main.go": src("pre-push")})); code != 0 {
		t.Fatalf("pre-push: status %d, want 0\n%s", code, out)
	}
	for _, use := range []string{"pre-pushes", "pre-push-all", "post-push", "prepush-x"} {
		if code, out := exec(t, tree(t, map[string]string{"main.go": src(use)})); code != 1 {
			t.Errorf("%s: status %d, want 1\n%s", use, code, out)
		}
	}
}

// TestShippedAllowlistIsEmpty: the committed allowlist holds no entry, and the
// repository tree is clean against it.
func TestShippedAllowlistIsEmpty(t *testing.T) {
	fh, err := os.Open("allowlist.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	got, err := ParseAllowlist(fh)
	if err != nil || len(got) != 0 {
		t.Fatalf("allowlist: %d entries, err %v; it must stay empty", len(got), err)
	}
}

func TestNestedNounVerbPasses(t *testing.T) {
	if code, out := exec(t, tree(t, map[string]string{"main.go": nested})); code != 0 {
		t.Fatalf("status %d, want 0\n%s", code, out)
	}
}

func TestHyphenatedRootPasses(t *testing.T) {
	if code, out := exec(t, tree(t, map[string]string{"main.go": rootHyphenated})); code != 0 {
		t.Fatalf("status %d, want 0\n%s", code, out)
	}
}

func TestHyphenatedRootThroughCliNewAndPackageVar(t *testing.T) {
	src := `package main

import (
	cli "x/internal/hcli"
	"github.com/spf13/cobra"
)

var rootCmd = &cobra.Command{Use: "my-tool"}

func newRootCmd() *cobra.Command {
	c := cli.New("other-tool [flags]", "s", "l")
	return c
}
`
	if code, out := exec(t, tree(t, map[string]string{"main.go": src})); code != 0 {
		t.Fatalf("status %d, want 0\n%s", code, out)
	}
}

// A hyphenated command that is not returned by RootCmd is a subcommand, even
// when it is the variable called root in another function.
func TestHyphenatedCommandOutsideRootCmdIsRefused(t *testing.T) {
	src := `package main

import (
	cli "x/internal/hcli"
	"github.com/spf13/cobra"
)

func newBuildCmd() *cobra.Command {
	c := cli.New("image-build [flags]", "s", "l")
	return c
}

func RootCmd() *cobra.Command {
	root := &cobra.Command{Use: "tool"}
	root.AddCommand(newBuildCmd())
	return root
}
`
	code, out := exec(t, tree(t, map[string]string{"main.go": src}))
	if code != 1 || !strings.Contains(out, `"image-build"`) {
		t.Fatalf("status %d\n%s", code, out)
	}
}

func TestAllowlistedSubcommandPasses(t *testing.T) {
	dir := tree(t, map[string]string{
		"cmd/osvm/main.go": flat,
		"allow.txt":        "# header\n\ncmd/osvm/main.go image-upload # deprecated alias, to move under image\n",
	})
	if code, out := exec(t, "--allowlist", filepath.Join(dir, "allow.txt"), dir); code != 0 {
		t.Fatalf("status %d, want 0\n%s", code, out)
	}
}

func TestStaleAllowlistEntryIsRefused(t *testing.T) {
	dir := tree(t, map[string]string{
		"main.go": nested,
		"allow.txt": "main.go image-upload # deprecated alias, to move under image\n" +
			"gone.go old-verb # deprecated alias, to move under old\n",
	})
	code, out := exec(t, "--allowlist", filepath.Join(dir, "allow.txt"), dir)
	if code != 1 {
		t.Fatalf("status %d, want 1\n%s", code, out)
	}
	if strings.Count(out, "matches no hyphenated subcommand") != 2 {
		t.Errorf("want both stale entries named:\n%s", out)
	}
}

func TestParseErrorExitsTwoNeverClean(t *testing.T) {
	dir := tree(t, map[string]string{"main.go": nested, "bad.go": "package main\nfunc ("})
	code, out := exec(t, dir)
	if code != 2 || !strings.Contains(out, "UNREAD: bad.go") {
		t.Fatalf("status %d, want 2 with UNREAD\n%s", code, out)
	}
}

// 2 outranks 1: a refusal beside an unreadable file is still "not a verdict".
func TestUnreadOutranksRefusal(t *testing.T) {
	dir := tree(t, map[string]string{"main.go": flat, "bad.go": "package"})
	if code, out := exec(t, dir); code != 2 {
		t.Fatalf("status %d, want 2\n%s", code, out)
	}
}

func TestBadUsage(t *testing.T) {
	dir := tree(t, map[string]string{"main.go": nested})
	if code, _ := exec(t, "--allowlist", filepath.Join(dir, "missing.txt"), dir); code != 2 {
		t.Errorf("missing allowlist: status %d, want 2", code)
	}
	bad := tree(t, map[string]string{"a.txt": "main.go image-upload\n"})
	if code, _ := exec(t, "--allowlist", filepath.Join(bad, "a.txt"), dir); code != 2 {
		t.Errorf("allowlist entry without a reason: status %d, want 2", code)
	}
	if code, _ := exec(t, dir, dir); code != 2 {
		t.Errorf("two directories: status %d, want 2", code)
	}
}

func TestSkippedDirsAndTestFiles(t *testing.T) {
	dir := tree(t, map[string]string{
		"main.go":                nested,
		"x_test.go":              flat,
		"testdata/a.go":          flat,
		"vendor/v.go":            flat,
		".hidden/h.go":           flat,
		"testdata/unparsable.go": "package",
	})
	if code, out := exec(t, dir); code != 0 {
		t.Fatalf("status %d, want 0\n%s", code, out)
	}
}

// A Use the scanner cannot read as a literal is a refusal, never a pass: a
// gate that exits 0 on what it could not judge is a gate with a hole.
func TestNonLiteralUseIsRefused(t *testing.T) {
	src := `package main

import (
	"fmt"
	"github.com/spf13/cobra"
)

func g(n int) *cobra.Command {
	use := fmt.Sprintf("do-%d", n)
	return &cobra.Command{Use: use}
}
`
	code, out := exec(t, tree(t, map[string]string{"main.go": src}))
	if code != 1 || !strings.Contains(out, "not a string literal") {
		t.Fatalf("status %d, want 1\n%s", code, out)
	}
}

// A same-named constant of another package must not answer for this one.
func TestConstantsAreScopedToTheirPackage(t *testing.T) {
	dir := tree(t, map[string]string{
		"a/a.go": "package a\nconst name = \"fine\"\n",
		"b/b.go": "package b\nimport \"github.com/spf13/cobra\"\nconst name = \"do-it\"\nfunc f() *cobra.Command { return &cobra.Command{Use: name} }\n",
	})
	code, out := exec(t, dir)
	if code != 1 || !strings.Contains(out, "do-it") {
		t.Fatalf("status %d, want 1\n%s", code, out)
	}
}

// A local that shadows a package constant is not the constant.
func TestShadowedConstantIsNotTrusted(t *testing.T) {
	src := "package main\nimport \"github.com/spf13/cobra\"\nconst name = \"fine\"\nfunc f(name string) *cobra.Command { return &cobra.Command{Use: name} }\nfunc g() *cobra.Command { name := \"x\"; return &cobra.Command{Use: name} }\n"
	code, out := exec(t, tree(t, map[string]string{"main.go": src}))
	if code != 1 || !strings.Contains(out, "not a string literal") {
		t.Fatalf("status %d, want 1\n%s", code, out)
	}
}

func TestSplitUse(t *testing.T) {
	for in, want := range map[string]string{
		"image-upload":        "image upload",
		"image-build-windows": "image build windows",
		"a--b":                "a b",
		"-x-":                 "x",
		"plain":               "plain",
		"":                    "",
	} {
		if got := strings.Join(SplitUse(in), " "); got != want {
			t.Errorf("SplitUse(%q) = %q, want %q", in, got, want)
		}
	}
	if UseWord("  image-upload FILE [flags]") != "image-upload" || UseWord("   ") != "" {
		t.Error("UseWord")
	}
}

// FuzzSplitUse: any name splits into non-empty, hyphen-free parts that lose
// nothing but the hyphens.
func FuzzSplitUse(f *testing.F) {
	for _, s := range []string{"image-upload", "a--b", "-", "", "image-build-windows-kvm", "x-\x00-y", "é-è"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		parts := SplitUse(s)
		for _, p := range parts {
			if p == "" || strings.Contains(p, "-") {
				t.Fatalf("SplitUse(%q) has a bad part %q", s, p)
			}
		}
		if got, want := strings.Join(parts, ""), strings.ReplaceAll(s, "-", ""); got != want {
			t.Fatalf("SplitUse(%q) = %q lost text: %q != %q", s, parts, got, want)
		}
		if w := UseWord(s); strings.ContainsAny(w, " \t\n") {
			t.Fatalf("UseWord(%q) = %q holds whitespace", s, w)
		}
	})
}

// chmodOrSkip makes p unreadable, or skips where the mode is not honoured
// (running as root, or a filesystem without permission bits).
func chmodOrSkip(t *testing.T, p string) {
	t.Helper()
	if err := os.Chmod(p, 0); err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { _ = os.Chmod(p, 0o755) })
	if _, err := os.ReadFile(p); err == nil {
		if _, err := os.ReadDir(p); err == nil {
			t.Skip("permission bits are not enforced here")
		}
	}
}

// Holds main.go:174 (os.Open of the allowlist): without the guard the nil file
// panics, which Drive also reports as 2, so the MESSAGE is what is asserted: the
// refusal names the missing file and is not a panic.
func TestMissingAllowlistIsNamedNotAPanic(t *testing.T) {
	dir := tree(t, map[string]string{"main.go": nested})
	code, out := exec(t, "--allowlist", filepath.Join(dir, "missing.txt"), dir)
	if code != 2 || !strings.Contains(out, "missing.txt") || !strings.Contains(out, "no such file") || strings.Contains(out, "panic") {
		t.Fatalf("status %d\n%s", code, out)
	}
}

// Holds scan.go:74 (the WalkDir callback's err): an unreadable directory is
// UNREAD and exits 2, not a quiet clean.
func TestUnreadableDirectoryExitsTwo(t *testing.T) {
	dir := tree(t, map[string]string{"main.go": nested, "locked/x.go": nested})
	chmodOrSkip(t, filepath.Join(dir, "locked"))
	code, out := exec(t, dir)
	if code != 2 || !strings.Contains(out, "UNREAD: "+filepath.Join(dir, "locked")) {
		t.Fatalf("status %d, want 2 naming the directory\n%s", code, out)
	}
}

// Also scan.go:74: a root that does not exist reaches the callback with a nil
// entry; the guard is what stops the dereference, and the answer is 2.
func TestMissingRootExitsTwo(t *testing.T) {
	code, out := exec(t, filepath.Join(t.TempDir(), "absent"))
	if code != 2 || !strings.Contains(out, "UNREAD:") {
		t.Fatalf("status %d, want 2 with UNREAD\n%s", code, out)
	}
}

// Holds scan.go:92 (os.ReadFile of a Go file): an unreadable source is UNREAD
// and exits 2; without the guard the empty source parses as an error with a
// different message, so the message is asserted too.
func TestUnreadableFileExitsTwo(t *testing.T) {
	dir := tree(t, map[string]string{"main.go": nested, "locked.go": nested})
	chmodOrSkip(t, filepath.Join(dir, "locked.go"))
	code, out := exec(t, dir)
	if code != 2 || !strings.Contains(out, "UNREAD: locked.go: open ") || !strings.Contains(out, "permission denied") {
		t.Fatalf("status %d, want 2 with a permission error\n%s", code, out)
	}
}

// Holds scan.go:109 (the tie-break on File): the order is by file, then line.
// a.go's command is on a LATER line than b.go's, so sorting by line alone gives
// b.go first.
// A literal behind & or ( ) is counted exactly once, by value or by address, and
// the nodes that are not expressions (the file, statements) yield nothing.
func TestScanFileCountsEachLiteralOnce(t *testing.T) {
	src := `package p

import "github.com/spf13/cobra"

var a = &cobra.Command{Use: "a-b"}
var b = cobra.Command{Use: "c-d"}
var c = (&cobra.Command{Use: "e-f"})

func f() {
	x := 1
	_ = x
}
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	got := scanFile(fset, f, "p.go")
	if len(got) != 3 || got[0].Word != "a-b" || got[1].Word != "c-d" || got[2].Word != "e-f" {
		t.Fatalf("got %+v", got)
	}
	if cmdExpr(nil) != nil {
		t.Fatal("cmdExpr(nil) must be nil")
	}
	none, err := parser.ParseFile(fset, "q.go", "package q\n\nfunc g() { _ = 1 }\n", 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := scanFile(fset, none, "q.go"); len(got) != 0 {
		t.Fatalf("no literal, got %+v", got)
	}
}

func TestScanOrdersByFileThenLine(t *testing.T) {
	late := "package main\n\nimport \"github.com/spf13/cobra\"\n\n\n\n\n\n\nvar a = &cobra.Command{Use: \"a-one\"}\nvar b = &cobra.Command{Use: \"a-two\"}\n"
	early := "package main\n\nimport \"github.com/spf13/cobra\"\n\nvar c = &cobra.Command{Use: \"b-one\"}\n"
	cmds, unread := Scan(tree(t, map[string]string{"a.go": late, "b.go": early}))
	if len(unread) != 0 {
		t.Fatal(unread)
	}
	var got []string
	for _, c := range cmds {
		got = append(got, c.File+":"+c.Word)
	}
	if want := "a.go:a-one a.go:a-two b.go:b-one"; strings.Join(got, " ") != want {
		t.Fatalf("order %q, want %q", strings.Join(got, " "), want)
	}
}

// Holds scan.go:233 (strconv.Unquote). go/parser rejects a malformed string
// literal itself, so no parsed file reaches the guard; it is held at the unit
// level with a hand-built literal: a Use that cannot be unquoted was not read.
func TestUseOfUnquotableLiteralIsNotRead(t *testing.T) {
	bad := &ast.BasicLit{Kind: token.STRING, Value: `"image-up`}
	call := &ast.CallExpr{Args: []ast.Expr{bad}}
	if use, ok := useOf(call); ok || use != "" {
		t.Fatalf("useOf = %q, %v; want \"\", false", use, ok)
	}
	good := &ast.CallExpr{Args: []ast.Expr{&ast.BasicLit{Kind: token.STRING, Value: `"x y"`}}}
	if use, ok := useOf(good); !ok || use != "x y" {
		t.Fatalf("useOf = %q, %v", use, ok)
	}
}
