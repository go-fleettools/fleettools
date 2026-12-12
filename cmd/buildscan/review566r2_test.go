package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Review of #566, round 2, at 4c62890d3d75089e177014275f18d7d93944c4d6.
// The witness fails at that head and passes once the hole is closed.

const r2Printf = "\nimport \"fmt\"\n\nfunc F() { fmt.Printf(\"%d\\n\", \"not a number\") }\n"

// symlinkedBase commits, as the base, a tracked symlink z.go -> notes/z.md (and
// bad.go when withBad), then edits only notes/z.md.
func symlinkedBase(t *testing.T, withBad bool) string {
	dir := newClone(t, true)
	if withBad {
		write(t, dir, "bad.go", badGo)
	}
	write(t, dir, "notes/z.md", "package a\n")
	if err := os.Symlink(filepath.Join("notes", "z.md"), filepath.Join(dir, "z.go")); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "base")
	git(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
	commit(t, dir, "notes/z.md", "package a\n"+r2Printf)
	return dir
}

// R2-1: the diff edits only notes/z.md, which docExts ignores (inherit.go:168),
// while package a's compiled code changes through the tracked symlink z.go.
func TestReview566R2ACodeChangeThroughASymlinkedDocIsAChange(t *testing.T) {
	dir := symlinkedBase(t, true)
	if msg := vetRun(t, dir); strings.Contains(msg, "inherited from base") || strings.Contains(msg, "recorded a vet pass") {
		t.Fatalf("a printf finding added to package a through a symlinked .md file was filed as inherited: %q", msg)
	}
}

// R2-1 control: without the inherited error the same diff is refused, so the
// symlinked file is compiled and its finding is real.
func TestReview566R2ControlTheSymlinkedDocIsCompiled(t *testing.T) {
	dir := symlinkedBase(t, false)
	if msg := vetRun(t, dir); strings.Contains(msg, "recorded a vet pass") {
		t.Fatalf("control: the symlinked file was not vetted: %q", msg)
	}
}

// R2-M: measurement, not a witness: what go vet prints for an analyser finding and
// for a type error.
func TestReview566R2MeasureVetOutput(t *testing.T) {
	for name, src := range map[string]string{
		"analyser":  "package a\n" + r2Printf,
		"typeerror": badGo,
	} {
		d := t.TempDir()
		write(t, d, "go.mod", "module example.test\n\ngo 1.27\n")
		write(t, d, "a.go", src)
		cmd := exec.Command("go", "vet", "./...")
		cmd.Dir = d
		out, err := cmd.CombinedOutput()
		t.Logf("%s: err=%v\n%s", name, err, out)
	}
}
