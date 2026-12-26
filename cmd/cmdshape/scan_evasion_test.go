// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"go/ast"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// scanSources writes the files into a fresh directory, scans it and returns
// the refusals of an empty allowlist.
func scanSources(t *testing.T, files map[string]string) Result {
	t.Helper()
	dir := t.TempDir()
	for name, src := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cmds, unread := Scan(dir)
	if len(unread) != 0 {
		t.Fatalf("unread: %v", unread)
	}
	return Check(cmds, nil)
}

// Every shape below used to pass the gate with exit 0: a hyphenated command
// name that the scanner did not read as a Use literal. Each one must now be
// refused, and the clean twin of each must stay clean.
func TestHyphenatedNameShapesThatEvadedTheGate(t *testing.T) {
	const head = "package main\nimport \"github.com/spf13/cobra\"\nvar _ cobra.Command\n"
	cases := map[string]map[string]string{
		"helper-passed name (resourceGroup shape), helper in another file": {
			"a.go": head + "func group(use string) *cobra.Command { return &cobra.Command{Use: use} }\n",
			"b.go": "package main\nimport \"github.com/spf13/cobra\"\nfunc RootCmd() *cobra.Command { r := &cobra.Command{Use: \"tool\"}; r.AddCommand(group(\"image-tools\")); return r }\n",
		},
		"constant Use": {
			"a.go": head + "const name = \"do-it\"\nfunc f() *cobra.Command { return &cobra.Command{Use: name} }\n",
		},
		"renamed cobra import": {
			"a.go": "package main\nimport c \"github.com/spf13/cobra\"\nfunc f() *c.Command { return &c.Command{Use: \"do-it\"} }\n",
		},
		"Use set after construction": {
			"a.go": head + "func f() *cobra.Command { x := &cobra.Command{Use: \"ok\"}; x.Use = \"do-it\"; return x }\n",
		},
		"elided-type literal in a slice": {
			"a.go": head + "var cmds = []*cobra.Command{{Use: \"server-create\"}}\n",
		},
		"elided-type literal in a map": {
			"a.go": head + "var cmds = map[string]cobra.Command{\"k\": {Use: \"server-create\"}}\n",
		},
		"elided-type literal in a nested slice": {
			"a.go": head + "var cmds = [][]*cobra.Command{{{Use: \"server-create\"}}}\n",
		},
		"elided-type literal in a map of slices": {
			"a.go": head + "var cmds = map[string][]*cobra.Command{\"k\": {{Use: \"server-create\"}}}\n",
		},
		"elided-type literal in a named slice type": {
			"a.go": head + "type cmdList []*cobra.Command\nvar cmds = cmdList{{Use: \"server-create\"}}\n",
		},
		"named slice type as an element": {
			"a.go": head + "type cmdList []*cobra.Command\nvar cmds = []cmdList{{{Use: \"server-create\"}}}\n",
		},
		"named slice type as a map value": {
			"a.go": head + "type cmdList []*cobra.Command\nvar cmds = map[string]cmdList{\"k\": {{Use: \"image-upload\"}}}\n",
		},
		"two-step type name": {
			"a.go": head + "type list []*cobra.Command\ntype chain list\nvar cmds = chain{{Use: \"do-it\"}}\n",
		},
		"pointer to a named container": {
			"a.go": head + "type inner []*cobra.Command\nvar cmds = []*inner{{{Use: \"do-it\"}}}\n",
		},
		"pointer to an unnamed container": {
			"a.go": head + "var cmds = []*[]cobra.Command{{{Use: \"do-it\"}}}\n",
		},
		"type declared inside a function": {
			"a.go": head + "func f() { type l []*cobra.Command; _ = l{{Use: \"do-it\"}} }\n",
		},
		"type alias of a container": {
			"a.go": head + "type l = []*cobra.Command\nvar cmds = l{{Use: \"do-it\"}}\n",
		},
		"defined type over cobra.Command": {
			"a.go": head + "type cmd cobra.Command\nvar cmds = []cmd{{Use: \"do-it\"}}\n",
		},
		"pointer to a container written inline in a map": {
			"a.go": head + "var cmds = map[string]*[]*cobra.Command{\"k\": {{Use: \"do-it\"}}}\n",
		},
		"elided map key": {
			"a.go": head + "var cmds = map[*cobra.Command]bool{{Use: \"do-it\"}: true}\n",
		},
		"generic container instantiated with cobra.Command": {
			"a.go": head + "type L[T any] []T\nvar cmds = L[*cobra.Command]{{Use: \"do-it\"}}\n",
		},
		"slice of a generic container": {
			"a.go": head + "type L[T any] []T\nvar cmds = []L[*cobra.Command]{{{Use: \"do-it\"}}}\n",
		},
		"generic map with two parameters": {
			"a.go": head + "type M[K comparable, V any] map[K]V\nvar cmds = M[string, *cobra.Command]{\"k\": {Use: \"do-it\"}}\n",
		},
		"container type declared in a sibling file": {
			"a.go": head + "var cmds = list{{Use: \"do-it\"}}\n",
			"b.go": "package main\nimport \"github.com/spf13/cobra\"\ntype list []*cobra.Command\n",
		},
		"alias of cobra.Command used as a literal type": {
			"a.go": head + "type c = cobra.Command\nvar cmd = c{Use: \"do-it\"}\n",
		},
		"parenthesised element type": {
			"a.go": head + "var cmds = []((*cobra.Command)){{Use: \"do-it\"}}\n",
		},
		"hyphenated alias": {
			"a.go": head + "func f() *cobra.Command { return &cobra.Command{Use: \"ok\", Aliases: []string{\"do-it\"}} }\n",
		},
		"a closure inside RootCmd is not the root": {
			"a.go": head + "func RootCmd() *cobra.Command { r := &cobra.Command{Use: \"tool\"}; g := func() *cobra.Command { return &cobra.Command{Use: \"do-it\"} }; r.AddCommand(g()); return r }\n",
		},
	}
	for name, files := range cases {
		t.Run(name, func(t *testing.T) {
			r := scanSources(t, files)
			if len(r.Refused) != 1 || !strings.Contains(r.Refused[0], "hyphenated") {
				t.Errorf("want exactly one refusal, got %v", r.Refused)
			}
		})
	}
}

func TestCleanTwinsOfTheEvasionShapesStayClean(t *testing.T) {
	files := map[string]string{
		"a.go": "package main\nimport c \"github.com/spf13/cobra\"\nconst name = \"doit\"\n" +
			"func group(use string) *c.Command { return &c.Command{Use: use, Aliases: []string{\"d\"}} }\n" +
			"func RootCmd() *c.Command { r := &c.Command{Use: \"tool-x\"}; r.AddCommand(group(\"images\"), group(name)); x := group(\"v\"); x.Use = \"w\"; return r }\n",
	}
	if r := scanSources(t, files); len(r.Refused) != 0 {
		t.Errorf("refused: %v", r.Refused)
	}
}

// A type-less literal is a command only when the enclosing slice or map says
// it is a cobra.Command: other element types, and pointer or plain command
// elements, are told apart.
func TestElidedLiteralsAreCommandsOnlyInACommandContainer(t *testing.T) {
	const head = "package main\nimport \"github.com/spf13/cobra\"\nvar _ cobra.Command\n"
	other := map[string]string{
		"a.go": head + "var a = []struct{ Use string }{{Use: \"do-it\"}}\nvar b = map[string]struct{ Use string }{\"k\": {Use: \"do-it\"}}\n",
	}
	if r := scanSources(t, other); len(r.Refused) != 0 {
		t.Errorf("a container of another type was read as commands: %v", r.Refused)
	}
	// A typed literal or a non-literal element of a container of commands is
	// not an elided command, whatever the outer type says.
	typed := map[string]string{
		"a.go": head + "type cmdList []*cobra.Command\nvar one cmdList\n" +
			"var a = []cmdList{[]struct{ Use string }{{Use: \"do-it\"}}}\nvar b = []cmdList{one}\n",
	}
	if r := scanSources(t, typed); len(r.Refused) != 0 {
		t.Errorf("a typed or non-literal element was read as an elided command: %v", r.Refused)
	}
	plain := map[string]string{
		"a.go": head + "var a = []cobra.Command{{Use: \"do-it\"}}\n",
	}
	if r := scanSources(t, plain); len(r.Refused) != 1 {
		t.Errorf("want one refusal for a plain element, got %v", r.Refused)
	}
}

// Type names that refer to each other must not loop the walk.
func TestCyclicTypeNamesDoNotLoop(t *testing.T) {
	const head = "package main\nimport \"github.com/spf13/cobra\"\nvar _ cobra.Command\n"
	files := map[string]string{
		"a.go": head + "type A B\ntype B A\nvar x = A{{{Use: \"do-it\"}}}\nvar y = []A{{{Use: \"do-it\"}}}\n",
	}
	// The code does not compile, so the literal has no type: it is UNREAD, never
	// read as a command and never passed as clean.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte(files["a.go"]), 0o600); err != nil {
		t.Fatal(err)
	}
	cmds, unread := Scan(dir)
	if len(cmds) != 0 || len(unread) != 1 || !strings.Contains(unread[0], "type is unknown") {
		t.Errorf("a cycle of names: commands %v unread %v, want no command and one unknown-type entry", cmds, unread)
	}
}

// A name declared many times as a container of itself, with a literal nested
// deep, must end quickly: the type checker is not walked once per declaration.
func TestRepeatedRecursiveTypeNamesEndQuickly(t *testing.T) {
	const head = "package main\nimport \"github.com/spf13/cobra\"\nvar _ cobra.Command\n"
	body := "func f() { type T []T }\nfunc g() { type T []T }\nfunc h() { type T []T }\n"
	lit := "{Use: \"do-it\"}"
	for i := 0; i < 64; i++ {
		lit = "{" + lit + "}"
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte(head+body+"var x = [][]cobra.Command"+lit+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	Scan(dir)
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("a deeply nested literal took %v", d)
	}
}

// A container that names a type of another package has no type here (that
// package is empty), yet its elided elements are commands. Each case failed on
// the first type-checked scanner.
func TestContainersOfForeignTypesAreStillRead(t *testing.T) {
	const head = "package main\nimport (\n\"example.com/kit\"\n\"github.com/spf13/cobra\"\n)\nvar _ = kit.K\nvar _ cobra.Command\n"
	cases := map[string]map[string]string{
		"map keyed by a foreign type":     {"a.go": head + "var b = map[kit.Key]*cobra.Command{kit.K: {Use: \"foreign-key\"}}\n"},
		"array with a foreign length":     {"a.go": head + "var c = [kit.N]*cobra.Command{{Use: \"foreign-len\"}}\n"},
		"map of foreign key, slice value": {"a.go": head + "var d = map[kit.Key][]*cobra.Command{kit.K: {{Use: \"foreign-nested\"}}}\n"},
		"name declared twice in two files (build tags)": {
			"a.go": "package main\ntype dup []int\n",
			"b.go": "package main\nimport \"github.com/spf13/cobra\"\ntype dup []*cobra.Command\nvar h = dup{{Use: \"dup-decl\"}}\n",
		},
	}
	for name, files := range cases {
		if r := scanSources(t, files); len(r.Refused) != 1 {
			t.Errorf("%s: refused %d, want 1: %v", name, len(r.Refused), r.Refused)
		}
	}
}

// A NAMED or aliased container whose definition mentions a foreign type has no
// type here and no written element type at the literal: a Use literal of
// unknown type is refused as unread, never read as clean.
func TestUnknownTypeUseLiteralIsUnread(t *testing.T) {
	const head = "package main\nimport (\n\"example.com/kit\"\n\"github.com/spf13/cobra\"\n)\nvar _ = kit.K\nvar _ cobra.Command\n"
	cases := map[string]string{
		"named map, foreign key":   "type m map[kit.Key]*cobra.Command\nvar a = m{kit.K: {Use: \"x\"}}\n",
		"named array, foreign len": "type m [kit.N]*cobra.Command\nvar a = m{{Use: \"x\"}}\n",
		"alias map, foreign key":   "type m = map[kit.Key]*cobra.Command\nvar a = m{kit.K: {Use: \"x\"}}\n",
		"named nested":             "type m map[kit.Key][]*cobra.Command\nvar a = m{kit.K: {{Use: \"x\"}}}\n",
		"foreign struct literal":   "var a = kit.Spec{Use: \"x\"}\n",
	}
	for name, body := range cases {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte(head+body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, unread := Scan(dir); len(unread) != 1 || !strings.Contains(unread[0], "type is unknown") {
			t.Errorf("%s: unread = %v, want one unknown-type entry", name, unread)
		}
	}
	// A typed struct that merely has a Use field stays clean.
	dir := t.TempDir()
	src := "package main\ntype s struct{ Use string }\nvar a = s{Use: \"x\"}\n"
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	if cmds, unread := Scan(dir); len(unread) != 0 || len(cmds) != 0 {
		t.Errorf("typed non-command struct: commands %v unread %v, want none", cmds, unread)
	}
}

// A name declared twice in ONE file does not compile: its commands cannot be
// read by type, so the directory is refused as unread.
func TestRedeclaredNameInOneFileIsUnread(t *testing.T) {
	dir := t.TempDir()
	src := "package main\nimport \"github.com/spf13/cobra\"\ntype dup []int\ntype dup []*cobra.Command\nvar h = dup{{Use: \"dup-decl\"}}\n"
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, unread := Scan(dir); len(unread) != 1 || !strings.Contains(unread[0], "redeclared") {
		t.Errorf("unread = %v, want one redeclared entry", unread)
	}
}

// A type check that outlasts its budget is refused, never waited on.
func TestTypeCheckOverBudgetIsUnread(t *testing.T) {
	oldBudget, oldCheck := checkBudget, typeCheck
	release := make(chan struct{})
	checkBudget = time.Nanosecond
	typeCheck = func(*token.FileSet, []*ast.File) (map[ast.Node]bool, error) {
		<-release // still running when the budget ends
		return nil, nil
	}
	defer func() {
		close(release)
		checkBudget, typeCheck = oldBudget, oldCheck
	}()
	dir := t.TempDir()
	src := "package main\nimport \"github.com/spf13/cobra\"\nvar _ = []*cobra.Command{{Use: \"x\"}}\n"
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, unread := Scan(dir); len(unread) != 1 || !strings.Contains(unread[0], "exceeded") {
		t.Errorf("unread = %v, want one budget entry", unread)
	}
}

// A helper that takes the name in a later parameter is read at that index.
func TestHelperNameInALaterParameter(t *testing.T) {
	files := map[string]string{
		"a.go": "package main\nimport \"github.com/spf13/cobra\"\nfunc mk(short, use string) *cobra.Command { return &cobra.Command{Use: use, Short: short} }\nfunc f() { _ = mk(\"a-b\", \"fine\"); _ = mk(\"x\", \"do-it\") }\n",
	}
	r := scanSources(t, files)
	if len(r.Refused) != 1 || !strings.Contains(r.Refused[0], `"do-it"`) {
		t.Errorf("refused = %v", r.Refused)
	}
}
