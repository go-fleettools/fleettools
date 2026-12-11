package privpath

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Tests written to kill the mutants of the #562 fixes (mutsweep): each asserts a
// VALUE on both sides of a guard, never a crash.

func noPanic(t *testing.T, what string) {
	t.Helper()
	if r := recover(); r != nil {
		t.Errorf("%s went on past a guard and panicked: %v", what, r)
	}
}

func TestRewriteKeepsAHomePathInsideAShareWhole(t *testing.T) {
	defer noPanic(t, "Rewrite")
	res := Rewrite(`see \\nas\share\Users\alicia\notes here`, nil, Env{})
	if !strings.HasPrefix(res.Text, "see "+Placeholder) || !strings.HasSuffix(res.Text, " here") {
		t.Errorf("text = %q", res.Text)
	}
	if strings.Count(res.Text, Placeholder) != 1 || strings.Contains(res.Text, "alicia") {
		t.Errorf("the share was not replaced exactly once: %q", res.Text)
	}
}

// The document path after a share stays prose (its account elided as a name):
// a home-path rewrite that ran on it as well would turn `\Users\alicia\notes`
// into a second, independent path.
func TestRewriteLeavesTheDocumentPathAfterAShareAsProse(t *testing.T) {
	res := Rewrite(`see \\nas\share\Users\alicia\notes here`, nil, Env{})
	want := `see ` + Placeholder + `\Users\` + NamePlaceholder + `\notes here`
	if res.Text != want {
		t.Errorf("text = %q, want %q", res.Text, want)
	}
	for _, r := range res.Replacements {
		if strings.Contains(r.From, `Users`) {
			t.Errorf("the path inside the share was rewritten as a home path: %+v", r)
		}
	}
}

func TestReadSmallNamesAMissingFile(t *testing.T) {
	defer noPanic(t, "readSmall")
	b, err := readSmall(filepath.Join(t.TempDir(), "gone"))
	if !errors.Is(err, fs.ErrNotExist) || b != nil {
		t.Errorf("b=%q err=%v", b, err)
	}
}

func TestReadSmallReportsAnUnopenableFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root opens any file")
	}
	p := filepath.Join(t.TempDir(), "locked")
	if err := os.WriteFile(p, []byte("x"), 0o000); err != nil {
		t.Fatal(err)
	}
	if _, err := readSmall(p); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("err = %v, want a permission error", err)
	}
}

func TestWithinRefusesAnUnresolvableRoot(t *testing.T) {
	dir := t.TempDir()
	if got := within(dir, filepath.Join(dir, "nope")); got != "" {
		t.Errorf("within = %q under a root that does not exist", got)
	}
	if got := within(filepath.Join(dir, "nope"), dir); got != "" {
		t.Errorf("within = %q for a path that does not exist", got)
	}
}

// A pointer that leaves the home must end the search: a mutant that carries on
// reads "config" relative to the working directory, which this test plants.
func TestOriginModuleStopsAtAPointerOutsideTheHome(t *testing.T) {
	cfg := "[remote \"origin\"]\n\turl = https://example.com/owner/repo\n"
	home := t.TempDir()
	outside := t.TempDir()
	cwd := t.TempDir()
	if err := os.WriteFile(filepath.Join(cwd, "config"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(cwd)

	proj := filepath.Join(home, "proj")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	gitFile := filepath.Join(proj, ".git")
	if err := os.WriteFile(gitFile, []byte("gitdir: "+outside+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(gitFile)
	if err != nil {
		t.Fatal(err)
	}
	if got := originModule(proj, home, fi); got != "" {
		t.Errorf("gitdir outside the home was followed: %q", got)
	}

	// The same for a commondir that leaves the home from a gitdir inside it.
	inner := filepath.Join(home, "wt")
	if err := os.MkdirAll(inner, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inner, "commondir"), []byte(outside+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(gitFile, []byte("gitdir: "+inner+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := originModule(proj, home, fi); got != "" {
		t.Errorf("commondir outside the home was followed: %q", got)
	}
}

func TestNormalizeRemoteRefusesAnEmptyPath(t *testing.T) {
	for _, u := range []string{"https://example.com/.git", "https://example.com//"} {
		if got := normalizeRemote(u); got != "" {
			t.Errorf("normalizeRemote(%q) = %q", u, got)
		}
	}
	if got := normalizeRemote("https://example.com/o/r.git"); got != "example.com/o/r" {
		t.Errorf("a normal remote: %q", got)
	}
}
