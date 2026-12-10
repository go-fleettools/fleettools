package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestPlainShell(t *testing.T) {
	// An empty command line has no w[0]: the recover turns an index panic into
	// an assertion.
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("plainShell panicked on an empty or blank command line: %v", r)
		}
	}()
	if plainShell("   ") {
		t.Error(`plainShell("   ") = true, want false`)
	}
	for s, want := range map[string]bool{
		"bash":        true,
		"sh":          true,
		"bash -e {0}": true,
		"bash --noprofile --norc -eo pipefail {0}": true,
		"bash -eux {0}":        false,
		"bash -c 'X=1; . {0}'": false,
		"bash -l {0}":          false,
		"bash --rcfile /x {0}": false,
		"pwsh":                 false,
		"":                     false,
		"zsh {0}":              false,
	} {
		if got := plainShell(s); got != want {
			t.Errorf("plainShell(%q) = %v, want %v", s, got, want)
		}
	}
}

func TestStartupVar(t *testing.T) {
	for _, n := range []string{"BASH_ENV", "ENV", "PROMPT_COMMAND", "SHELLOPTS", "BASHOPTS", "PS4", "IFS", "PATH",
		"LD_PRELOAD", "LD_LIBRARY_PATH", "DYLD_INSERT_LIBRARIES", "DYLD_LIBRARY_PATH", "BASH_FUNC_x%%"} {
		if !startupVar(n) {
			t.Errorf("%s is a start-up variable", n)
		}
	}
	for _, n := range []string{"V", "VERSION", "GOFLAGS"} {
		if startupVar(n) {
			t.Errorf("%s is not one", n)
		}
	}
}

func envNode(t *testing.T, doc string) *yaml.Node {
	t.Helper()
	var n yaml.Node
	if err := yaml.Unmarshal([]byte(doc), &n); err != nil {
		t.Fatal(err)
	}
	return n.Content[0]
}

func TestEnvStartup(t *testing.T) {
	// A node with no env: has nothing to read: the recover turns a nil
	// dereference into an assertion.
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("envStartup panicked on a node without env: %v", r)
		}
	}()
	for doc, want := range map[string]bool{
		"env: {V: v1.0.0}":                false,
		"x: 1":                            false,
		"env: {V: v1, BASH_ENV: /x}":      true,
		"env: ${{ fromJSON(inputs.e) }}":  true,
		"env: {V: v1, LD_PRELOAD: /x.so}": true,
	} {
		got := envStartup(envNode(t, doc))
		if got != want {
			t.Errorf("envStartup(%q) = %v, want %v", doc, got, want)
		}
	}
	if envStartup(nil) {
		t.Error("nil node")
	}
}

func TestDerefFollowsAliasesAndStops(t *testing.T) {
	root := envNode(t, "a: &x {run: v}\nb: *x\n")
	_, b := get(root, "b")
	if b.Kind != yaml.AliasNode {
		t.Fatal("fixture: b is not an alias")
	}
	if got := deref(b); got.Kind != yaml.MappingNode {
		t.Errorf("deref(alias) kind %v", got.Kind)
	}
	loop := &yaml.Node{Kind: yaml.AliasNode}
	loop.Alias = loop
	if got := deref(loop); got == nil {
		t.Error("a cyclic alias must end, not vanish")
	}
	if deref(nil) != nil {
		t.Error("nil")
	}
}

func TestWriteAtomic(t *testing.T) {
	d := t.TempDir()
	f := filepath.Join(d, "w.yml")
	if err := os.WriteFile(f, []byte("old"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := writeAtomic(f, []byte("new")); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(f)
	if string(b) != "new" {
		t.Errorf("content %q", b)
	}
	if fi, _ := os.Stat(f); fi.Mode().Perm() != 0o640 {
		t.Errorf("mode %v, want 0640", fi.Mode().Perm())
	}
	if es, _ := os.ReadDir(d); len(es) != 1 {
		t.Errorf("a temporary file was left: %v", es)
	}
	// a symlink is refused and its target untouched
	victim := filepath.Join(d, "victim")
	if err := os.WriteFile(victim, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	ln := filepath.Join(d, "ln.yml")
	if err := os.Symlink(victim, ln); err != nil {
		t.Fatal(err)
	}
	if err := writeAtomic(ln, []byte("x")); err == nil {
		t.Error("symlink: no error")
	}
	if b, _ := os.ReadFile(victim); string(b) != "keep" {
		t.Errorf("victim rewritten: %q", b)
	}
	// a read-only file is refused
	ro := filepath.Join(d, "ro.yml")
	if err := os.WriteFile(ro, []byte("r"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := writeAtomic(ro, []byte("x")); err == nil {
		t.Error("read-only: no error")
	}
	// a file that does not exist is an error
	if err := writeAtomic(filepath.Join(d, "none.yml"), []byte("x")); err == nil {
		t.Error("missing: no error")
	}
	// a directory that cannot take a temporary file is an error and leaves nothing
	if err := writeAtomic(filepath.Join(d, "nodir", "x.yml"), []byte("x")); err == nil {
		t.Error("missing directory: no error")
	}
}

func TestReadBounded(t *testing.T) {
	d := t.TempDir()
	ok := filepath.Join(d, "ok")
	if err := os.WriteFile(ok, []byte(strings.Repeat("a", maxWorkflowBytes)), 0o644); err != nil {
		t.Fatal(err)
	}
	if b, err := readBounded(ok); err != nil || len(b) != maxWorkflowBytes {
		t.Errorf("exact bound: %d bytes, %v", len(b), err)
	}
	big := filepath.Join(d, "big")
	if err := os.WriteFile(big, []byte(strings.Repeat("a", maxWorkflowBytes+1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readBounded(big); err == nil {
		t.Error("one byte over the bound: no error")
	}
	if _, err := readBounded(filepath.Join(d, "none")); err == nil {
		t.Error("missing: no error")
	}
	if _, err := readBounded(d); err == nil {
		t.Error("a directory: no error")
	}
}

func TestPlanModulesNumbersAThirdCollision(t *testing.T) {
	pins := []pin{
		{file: "f", pkg: "x/a", ver: "v1.0.1+x", start: 1, end: 1},
		{file: "f", pkg: "x/a", ver: "v1.0.1-x", start: 2, end: 2},
		{file: "f", pkg: "x/a", ver: "v1.0.1_x", start: 3, end: 3},
	}
	mods, use, _ := planModules(pins)
	seen := map[string]bool{}
	for _, m := range mods {
		if seen[m.name] {
			t.Errorf("name %s used twice", m.name)
		}
		seen[m.name] = true
	}
	if len(mods) != 3 || len(use) != 3 {
		t.Errorf("%d modules, %d uses", len(mods), len(use))
	}
}

func TestTreeScanMatchesPrefixSemantics(t *testing.T) {
	steps := envNode(t, `
- uses: actions/checkout@v7
- run: |
    echo a
    git checkout x
    echo b
- run: echo c
`)
	ts := newTreeScan(steps.Content)
	// before the git line: fine; at and after it: refused
	if got := ts.refusal(1, "echo a\ngit checkout x\necho b\n", 1); got != "" {
		t.Errorf("pin above the git line: %q", got)
	}
	if got := ts.refusal(1, "echo a\ngit checkout x\necho b\n", 2); got == "" {
		t.Error("pin below the git line: no refusal")
	}
	if got := ts.refusal(2, "echo c", 0); got == "" {
		t.Error("a later step after a tree move: no refusal")
	}
	none := newTreeScan(envNode(t, "- run: echo a\n").Content)
	if got := none.refusal(0, "echo a", 0); !strings.Contains(got, "no actions/checkout") {
		t.Errorf("no checkout: %q", got)
	}
}
