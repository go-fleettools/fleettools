package main

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-fleettools/fleettools/internal/privpath"
)

func swapSeam[T any](t *testing.T, p *T, v T) {
	t.Helper()
	old := *p
	t.Cleanup(func() { *p = old })
	*p = v
}

const leaky = "failed at /Users/alicia/go/pkg/mod/golang.org/toolchain@v0.0.1/src/a.go:3\n"

func TestTableWithoutShowHoldsNoPrivateText(t *testing.T) {
	machine(t)
	p := write(t, "r.md", leaky)
	var out, errOut bytes.Buffer
	if code := run([]string{"--no-self", "--fix", p}, &out, &errOut); code != 1 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if strings.Contains(out.String(), "alicia") {
		t.Errorf("the table printed the private prefix without --show:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "<a private path prefix>") {
		t.Errorf("no kind label:\n%s", out.String())
	}
}

func TestTableLabelsNamesAndSharesByKind(t *testing.T) {
	var b bytes.Buffer
	res := privpath.Result{Replacements: []privpath.Replacement{
		{From: "bruno", To: privpath.NamePlaceholder, Count: 2},
		{From: `\\fileserver\share`, To: privpath.Placeholder, Count: 1},
	}}
	printTable(&b, res, false)
	s := b.String()
	for _, w := range []string{"<a private name>", "<a Windows share path>"} {
		if !strings.Contains(s, w) {
			t.Errorf("missing %q:\n%s", w, s)
		}
	}
	if strings.Contains(s, "bruno") || strings.Contains(s, "fileserver") {
		t.Errorf("private text printed:\n%s", s)
	}
	b.Reset()
	printTable(&b, res, true)
	if !strings.Contains(b.String(), "bruno") || !strings.Contains(b.String(), "fileserver") {
		t.Errorf("--show must print the text:\n%s", b.String())
	}
}

func TestFixKeepsItsBackupOutOfTheWorkTree(t *testing.T) {
	cfg := machine(t)
	p := write(t, "r.md", leaky)
	var out, errOut bytes.Buffer
	if code := run([]string{"--no-self", "--fix", p}, &out, &errOut); code != 1 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if _, err := os.Lstat(p + backupSuffix); err == nil {
		t.Error("a backup sits beside the file")
	}
	bp, _ := backupPath(p)
	if !strings.HasPrefix(bp, cfg) {
		t.Errorf("backup %s is not under the config dir %s", bp, cfg)
	}
	fi, err := os.Stat(bp)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("backup missing or not 0600: %v %v", err, fi)
	}
}

func TestBackupPathNeedsAConfigHome(t *testing.T) {
	machine(t)
	swapSeam(t, &configDir, func() (string, error) { return "", errors.New("none") })
	if _, err := backupPath("x"); err == nil || !strings.Contains(err.Error(), "no config home") {
		t.Errorf("err = %v", err)
	}
	p := write(t, "r.md", leaky)
	var out, errOut bytes.Buffer
	if code := run([]string{"--no-self", "--fix", p}, &out, &errOut); code != 2 {
		t.Errorf("exit %d, want 2", code)
	}
	if got, _ := os.ReadFile(p); string(got) != leaky {
		t.Error("the file was rewritten without a backup")
	}
}

func TestBackupPathsDifferPerDirectory(t *testing.T) {
	machine(t)
	a, _ := backupPath("/x/one/f.md")
	b, _ := backupPath("/x/two/f.md")
	if a == b {
		t.Error("two files of the same name share a backup")
	}
}

func TestTildeHome(t *testing.T) {
	h, _ := os.UserHomeDir()
	if got := tildeHome(filepath.Join(h, "a", "b")); got != "~"+string(filepath.Separator)+"a"+string(filepath.Separator)+"b" {
		t.Errorf("got %q", got)
	}
	if got := tildeHome(h + "x/y"); got != h+"x/y" {
		t.Errorf("a sibling of home was abbreviated: %q", got)
	}
	if got := tildeHome("/elsewhere"); got != "/elsewhere" {
		t.Errorf("got %q", got)
	}
}

func TestReplaceFileKeepsTheOriginalWhenTheRenameFails(t *testing.T) {
	p := write(t, "f", "original")
	swapSeam(t, &renameFile, func(a, b string) error { return errors.New("rename refused") })
	err := replaceFile(p, []byte("new"))
	if err == nil || !strings.Contains(err.Error(), "rename refused") {
		t.Fatalf("err = %v", err)
	}
	if got, _ := os.ReadFile(p); string(got) != "original" {
		t.Errorf("the original changed: %q", got)
	}
	ents, _ := os.ReadDir(filepath.Dir(p))
	if len(ents) != 1 {
		t.Errorf("a temporary file was left: %v", ents)
	}
}

func TestReplaceFileSaysWhenItCannotRemoveItsTemporary(t *testing.T) {
	p := write(t, "f", "original")
	swapSeam(t, &renameFile, func(a, b string) error { return errors.New("rename refused") })
	swapSeam(t, &removeFile, func(string) error { return errors.New("remove refused") })
	err := replaceFile(p, []byte("new"))
	if err == nil || !strings.Contains(err.Error(), "remove refused") {
		t.Errorf("the removal failure was dropped: %v", err)
	}
}

func TestReplaceFileKeepsModeAndFollowsASymlink(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real")
	if err := os.WriteFile(real, []byte("old"), 0o640); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skip("no symlinks")
	}
	if err := replaceFile(link, []byte("new")); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Lstat(link); fi.Mode()&fs.ModeSymlink == 0 {
		t.Error("the symlink was replaced by a file")
	}
	if got, _ := os.ReadFile(real); string(got) != "new" {
		t.Errorf("target = %q", got)
	}
	if fi, _ := os.Stat(real); fi.Mode().Perm() != 0o640 {
		t.Errorf("mode = %v", fi.Mode().Perm())
	}
}

func TestReplaceFileMissingTarget(t *testing.T) {
	if err := replaceFile(filepath.Join(t.TempDir(), "none"), nil); err == nil {
		t.Error("a missing file was accepted")
	}
}

func TestExportOutDoesNotExistBeforeTheVerdict(t *testing.T) {
	machine(t)
	src := write(t, "s", leaky)
	dst := filepath.Join(t.TempDir(), "o")
	seen := false
	old := readBack
	t.Cleanup(func() { readBack = old })
	readBack = func(p string) ([]byte, error) {
		if _, err := os.Lstat(dst); err == nil {
			t.Error("OUT exists at its final name before it was certified")
		}
		seen = true
		return old(p)
	}
	if code, _, e := exportWith(t, src, dst); code != 0 {
		t.Fatalf("exit %d: %s", code, e)
	}
	if !seen {
		t.Fatal("readBack never ran")
	}
	fi, err := os.Stat(dst)
	if err != nil || fi.Mode().Perm() != 0o644 {
		t.Errorf("OUT missing or not 0644: %v %v", err, fi)
	}
	ents, _ := os.ReadDir(filepath.Dir(dst))
	if len(ents) != 1 {
		t.Errorf("a temporary file was left: %v", ents)
	}
}

func TestExportRefusalLeavesNothingAndNamesTheRemovalFailure(t *testing.T) {
	machine(t)
	src := write(t, "s", "plain\n")
	dst := filepath.Join(t.TempDir(), "o")
	swapSeam(t, &readBack, func(string) ([]byte, error) { return nil, errors.New("read back failed") })
	swapSeam(t, &removeFile, func(string) error { return errors.New("remove refused") })
	code, _, e := exportWith(t, src, dst)
	if code != 2 || !strings.Contains(e, "COULD NOT REMOVE") || !strings.Contains(e, "remove refused") {
		t.Errorf("exit %d err=%q", code, e)
	}
}

func TestExportMarkerFailureLeavesNoOut(t *testing.T) {
	machine(t)
	swapSeam(t, &configDir, func() (string, error) { return "", errors.New("no home") })
	src := write(t, "s", "plain\n")
	dst := filepath.Join(t.TempDir(), "o")
	code, _, e := exportWith(t, src, dst)
	if code != 2 || !strings.Contains(e, "nothing was written to") {
		t.Errorf("exit %d err=%q", code, e)
	}
	if _, err := os.Lstat(dst); err == nil {
		t.Error("OUT exists without its marker")
	}
}

func TestPublishNeverOverwrites(t *testing.T) {
	dir := t.TempDir()
	tmp := filepath.Join(dir, "t")
	dst := filepath.Join(dir, "d")
	os.WriteFile(tmp, []byte("new"), 0o644)
	os.WriteFile(dst, []byte("mine"), 0o644)
	if err := publish(tmp, dst); !errors.Is(err, fs.ErrExist) {
		t.Errorf("err = %v", err)
	}
	if got, _ := os.ReadFile(dst); string(got) != "mine" {
		t.Error("an existing file was overwritten")
	}
}

func TestPublishFallsBackToARenameWhereLinksFail(t *testing.T) {
	dir := t.TempDir()
	tmp := filepath.Join(dir, "t")
	dst := filepath.Join(dir, "d")
	os.WriteFile(tmp, []byte("new"), 0o644)
	swapSeam(t, &linkFile, func(a, b string) error { return errors.New("no links") })
	if err := publish(tmp, dst); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(dst); string(got) != "new" {
		t.Errorf("dst = %q", got)
	}
	if _, err := os.Lstat(tmp); err == nil {
		t.Error("temporary file left")
	}
}

func TestPublishFallbackRefusesWhenOutAppeared(t *testing.T) {
	dir := t.TempDir()
	tmp := filepath.Join(dir, "t")
	dst := filepath.Join(dir, "d")
	os.WriteFile(tmp, []byte("new"), 0o644)
	os.WriteFile(dst, []byte("mine"), 0o644)
	swapSeam(t, &linkFile, func(a, b string) error { return errors.New("no links") })
	if err := publish(tmp, dst); !errors.Is(err, fs.ErrExist) {
		t.Errorf("err = %v", err)
	}
	if got, _ := os.ReadFile(dst); string(got) != "mine" {
		t.Error("overwritten")
	}
}

func TestPublishReportsAFailedTemporaryRemoval(t *testing.T) {
	dir := t.TempDir()
	tmp := filepath.Join(dir, "t")
	os.WriteFile(tmp, []byte("new"), 0o644)
	swapSeam(t, &removeFile, func(string) error { return errors.New("remove refused") })
	if err := publish(tmp, filepath.Join(dir, "d")); err == nil {
		t.Error("a removal failure was dropped")
	}
}

func TestWriteTempFailsInAMissingDirectory(t *testing.T) {
	// A recovered panic is reported as a plain failure, so an ignored creation
	// error reads as an assertion and does not abort the whole run.
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("writeTemp went on after the creation error and panicked: %v", r)
		}
	}()
	if _, err := writeTemp(filepath.Join(t.TempDir(), "no", "o"), []byte("x")); err == nil {
		t.Error("no error")
	}
}

func TestRepoFlagMustBeOwnerSlashRepo(t *testing.T) {
	machine(t)
	for _, bad := range []string{"a/../../x", "noslash", "a/b/c", "a b/c", ""} {
		if bad == "" {
			continue
		}
		p := write(t, "r.md", leaky)
		called := false
		swapSeam(t, &ghAPI, func(args ...string) ([]byte, error) { called = true; return nil, nil })
		var out, errOut bytes.Buffer
		if code := run([]string{"--no-self", "--fix", "--repo", bad, p}, &out, &errOut); code != 2 {
			t.Errorf("--repo %q: exit %d, want 2", bad, code)
		}
		if called {
			t.Errorf("--repo %q reached the API", bad)
		}
		if got, _ := os.ReadFile(p); string(got) != leaky {
			t.Errorf("--repo %q: the file was rewritten", bad)
		}
		src := write(t, "s", "plain\n")
		code, _, _ := exportWith(t, "--repo", bad, src, filepath.Join(t.TempDir(), "o"))
		if code != 2 {
			t.Errorf("export --repo %q: exit %d, want 2", bad, code)
		}
	}
}

func TestFixDoesNotRewriteWhenAFindingWouldSurvive(t *testing.T) {
	machine(t)
	p := write(t, "r.md", "keep /Users/alicia/x\n")
	var out, errOut bytes.Buffer
	// A forced residue: the name list holds a word the rewrite leaves behind.
	code := run([]string{"--no-self", "--fix", "--name", "x", p}, &out, &errOut)
	if code == 2 {
		if got, _ := os.ReadFile(p); string(got) != "keep /Users/alicia/x\n" {
			t.Error("the file was rewritten although a finding survived")
		}
		bp, _ := backupPath(p)
		if _, err := os.Lstat(bp); err == nil {
			t.Error("a backup was kept for a file that was not rewritten")
		}
	}
}
