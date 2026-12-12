package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// One assertion per guard of the fixer that the mutation sweep found nothing
// holding: each test fails when its guard is deleted, and names the guard.

const guardWorkflow = "name: ci\non: push\njobs:\n  a:\n    runs-on: x\n    steps:\n      - uses: actions/checkout@v7\n      - run: go run github.com/o/p/cmd/a@v1.0.0 x\n"

// hookGo is fakeGo that also runs fn before each go command.
func hookGo(calls *[]call, fn func(dir string, args []string)) goRunner {
	inner := fakeGo(calls)
	return func(dir string, args ...string) error {
		fn(dir, args)
		return inner(dir, args...)
	}
}

// noPanic runs fn and reports a panic as a failed assertion, so a guard that is
// removed shows up as a test saying what it was for, not as a crashed binary.
func noPanic(t *testing.T, what string, fn func() error) (err error) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("%s panicked: %v", what, r)
		}
	}()
	return fn()
}

func mustWrite(t *testing.T, p, s string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func mustRead(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A checkout the rewrite cannot rely on (here a ref that is not the triggering
// commit) leaves the pin alone: the refusal comes back from treeScan.refusal.
func TestFixLeavesAPinAloneAfterARefusedCheckout(t *testing.T) {
	wf := strings.Replace(guardWorkflow, "actions/checkout@v7\n", "actions/checkout@v7\n        with:\n          ref: other\n", 1)
	dir := fixtureRepo(t, wf)
	var calls []call
	var out bytes.Buffer
	if _, _, err := fixRepo(&out, dir, "github.com/o/r", fakeGo(&calls)); err != nil {
		t.Fatal(err)
	}
	if len(getCalls(calls)) != 0 || !strings.Contains(out.String(), "left alone") || !strings.Contains(out.String(), "not the triggering commit") {
		t.Errorf("a pin after a checkout of another ref was rewritten: calls %v, out %q", calls, out.String())
	}
}

// A step that is itself a checkout and also carries a run: is read for its own
// checkout refusal first (the branch of treeScan.refusal for a uses step).
func TestFixRefusesAPinInAStepThatIsItselfAnUnsafeCheckout(t *testing.T) {
	wf := "name: ci\non: push\njobs:\n  a:\n    runs-on: x\n    steps:\n      - uses: actions/checkout@v7\n        with:\n          ref: other\n        run: go run github.com/o/p/cmd/a@v1.0.0 x\n"
	dir := fixtureRepo(t, wf)
	var calls []call
	var out bytes.Buffer
	if _, _, err := fixRepo(&out, dir, "github.com/o/r", fakeGo(&calls)); err != nil {
		t.Fatal(err)
	}
	if len(getCalls(calls)) != 0 || !strings.Contains(out.String(), "not the triggering commit") {
		t.Errorf("the pin was rewritten: calls %v, out %q", calls, out.String())
	}
}

// A workflow that is a link out of the repository stops the run before any go
// command: the first sweep over the workflows, not the write, refuses it.
func TestFixRefusesASymlinkedWorkflowBeforeRunningGo(t *testing.T) {
	dir := fixtureRepo(t, guardWorkflow)
	victim := filepath.Join(t.TempDir(), "victim.yml")
	mustWrite(t, victim, guardWorkflow)
	link := filepath.Join(dir, ".github", "workflows", "ci.yml")
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, link); err != nil {
		t.Fatal(err)
	}
	var calls []call
	var out bytes.Buffer
	_, _, err := fixRepo(&out, dir, "github.com/o/r", fakeGo(&calls))
	if err == nil || !strings.Contains(err.Error(), "outside the repository") {
		t.Errorf("err = %v, want a refusal naming the repository", err)
	}
	if len(calls) != 0 {
		t.Errorf("go ran before the symlinked workflow was refused: %v", calls)
	}
}

// A go.sum that becomes a link during the first `go get` stops the run before
// the second one, which would write through it.
func TestFixStopsAtASideModuleLinkBetweenTwoGets(t *testing.T) {
	wf := "name: ci\non: push\njobs:\n  a:\n    runs-on: x\n    steps:\n      - uses: actions/checkout@v7\n      - run: go install github.com/a/b/cmd/one@v1.0.0 github.com/a/b/cmd/two@v1.0.0\n"
	dir := fixtureRepo(t, wf)
	victim := filepath.Join(t.TempDir(), "victim")
	var calls []call
	var out bytes.Buffer
	_, _, err := fixRepo(&out, dir, "github.com/o/r", hookGo(&calls, func(d string, args []string) {
		if len(args) > 0 && args[0] == "get" {
			if len(getCalls(calls)) == 0 { // the hook runs before the call is recorded: this is the first get
				if err := os.Symlink(victim, filepath.Join(d, "go.sum")); err != nil {
					t.Fatal(err)
				}
			}
		}
	}))
	if err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Errorf("err = %v, want a symlink refusal", err)
	}
	if n := len(getCalls(calls)); n != 1 {
		t.Errorf("get calls = %v, want only the first: the second would write through the link", getCalls(calls))
	}
	if _, serr := os.Stat(victim); serr == nil {
		t.Error("a go command wrote through the go.sum link")
	}
}

// A second workflow swapped for a link to a file inside the repository while
// `go get` ran: nothing is written, not even the first workflow, because every
// file is checked before any is written.
func TestFixWritesNothingWhenALaterWorkflowBecomesALink(t *testing.T) {
	dir := fixtureRepo(t, guardWorkflow)
	wfd := filepath.Join(dir, ".github", "workflows")
	second := filepath.Join(wfd, "zz.yml")
	mustWrite(t, second, guardWorkflow)
	var calls []call
	var out bytes.Buffer
	_, _, err := fixRepo(&out, dir, "github.com/o/r", hookGo(&calls, func(d string, args []string) {
		if len(args) > 0 && args[0] == "get" {
			real := filepath.Join(dir, ".github", "real.yml")
			mustWrite(t, real, guardWorkflow)
			if err := os.Remove(second); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(real, second); err != nil {
				t.Fatal(err)
			}
		}
	}))
	if err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Errorf("err = %v, want a symlink refusal", err)
	}
	if got := mustRead(t, filepath.Join(wfd, "ci.yml")); got != guardWorkflow {
		t.Errorf("the first workflow was rewritten before the link was found:\n%s", got)
	}
}

// The directory holding the workflows swapped for a link out of the repository
// while `go get` ran: the files read as regular, but they resolve outside.
func TestFixWritesNothingWhenTheWorkflowDirBecomesALink(t *testing.T) {
	dir := fixtureRepo(t, guardWorkflow)
	wfd := filepath.Join(dir, ".github", "workflows")
	outside := t.TempDir()
	var calls []call
	var out bytes.Buffer
	_, _, err := fixRepo(&out, dir, "github.com/o/r", hookGo(&calls, func(d string, args []string) {
		if len(args) > 0 && args[0] == "get" {
			mustWrite(t, filepath.Join(outside, "ci.yml"), guardWorkflow)
			if err := os.Rename(wfd, filepath.Join(dir, ".github", "orig")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, wfd); err != nil {
				t.Fatal(err)
			}
		}
	}))
	if err == nil || !strings.Contains(err.Error(), "outside the repository") {
		t.Errorf("err = %v, want an outside-the-repository refusal", err)
	}
	if got := mustRead(t, filepath.Join(outside, "ci.yml")); got != guardWorkflow {
		t.Errorf("a workflow outside the repository was rewritten:\n%s", got)
	}
}

func TestResolvedVersionRefusesAGoModItCannotParse(t *testing.T) {
	err := noPanic(t, "resolvedVersion", func() error {
		_, err := resolvedVersion([]byte("require (\n"), "github.com/a/b")
		return err
	})
	if err == nil || strings.Contains(err.Error(), "requires no module") {
		t.Errorf("resolvedVersion on a broken go.mod = %v, want the parse error", err)
	}
	if v, err := resolvedVersion([]byte("module m\n\nrequire github.com/a/b v1.2.3\n"), "github.com/a/b/c"); err != nil || v != "v1.2.3" {
		t.Errorf("resolvedVersion on a good go.mod = %q, %v", v, err)
	}
}

func TestReadBoundedRefusesAMissingFile(t *testing.T) {
	if _, err := readBounded(filepath.Join(t.TempDir(), "absent.yml")); !os.IsNotExist(err) {
		t.Errorf("readBounded on a missing file = %v, want the open error", err)
	}
}

func TestWriteAtomicRefusals(t *testing.T) {
	dir := t.TempDir()
	if err := noPanic(t, "writeAtomic", func() error {
		return writeAtomic(filepath.Join(dir, "absent.yml"), []byte("x"))
	}); err == nil {
		t.Error("writeAtomic on a missing file returned no error")
	}
	if os.Geteuid() == 0 {
		t.Skip("root writes into a read-only directory")
	}
	ro := filepath.Join(dir, "ro")
	if err := os.Mkdir(ro, 0o755); err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(ro, "ci.yml")
	mustWrite(t, f, "old")
	if err := os.Chmod(ro, 0o555); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(ro, 0o755)
	if err := noPanic(t, "writeAtomic", func() error {
		return writeAtomic(f, []byte("new"))
	}); err == nil {
		t.Error("writeAtomic into a directory that cannot take a temporary file returned no error")
	}
	if got := mustRead(t, f); got != "old" {
		t.Errorf("the file became %q", got)
	}
}

func TestPlainFileAndSideModuleFilesRefusals(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "f")
	mustWrite(t, file, "x")
	if err := noPanic(t, "plainFile", func() error {
		return plainFile(filepath.Join(file, "under"))
	}); err == nil {
		t.Error("plainFile under a regular file (ENOTDIR) returned no error")
	}
	if err := noPanic(t, "sideModuleFiles", func() error {
		return sideModuleFiles(filepath.Join(dir, "absent"))
	}); err == nil {
		t.Error("sideModuleFiles on a missing directory returned no error")
	}
	if err := sideModuleFiles(file); err == nil || !strings.Contains(err.Error(), "refusing") {
		t.Errorf("sideModuleFiles on a file = %v, want the refusing message", err)
	}
}
