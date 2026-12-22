package privpath

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// The longest name is replaced first: "alicia" alone would leave "-extra".
func TestRewriteReplacesTheLongestNameFirst(t *testing.T) {
	r := Rewrite("alicia-extra and alicia\n", []string{"alicia", "alicia-extra"}, Env{})
	if want := NamePlaceholder + " and " + NamePlaceholder + "\n"; r.Text != want {
		t.Errorf("got %q want %q", r.Text, want)
	}
}

func TestRewriteTableOrderIsCountThenName(t *testing.T) {
	text := "zetaname zetaname alphaname betaname\n"
	known := []string{"zetaname", "alphaname", "betaname"}
	for i := 0; i < 30; i++ { // the counts live in a map: a missing tie-break shows by chance
		r := Rewrite(text, known, Env{})
		var got []string
		for _, x := range r.Replacements {
			got = append(got, x.From)
		}
		want := []string{"zetaname", "alphaname", "betaname"}
		if len(got) != 3 || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
			t.Fatalf("round %d: %v want %v", i, got, want)
		}
	}
}

func TestRewriteBareHomeAndBareCache(t *testing.T) {
	r := Rewrite("in /Users/alicia and /Users/alicia/go/pkg/mod here\n", nil, Env{})
	if want := "in ~ and $GOMODCACHE here\n"; r.Text != want {
		t.Fatalf("got %q want %q", r.Text, want)
	}
	// The bare home is replaced whole, not as a prefix followed by a slash.
	found := false
	for _, x := range r.Replacements {
		if x.From == "/Users/alicia" && x.To == "~" {
			found = true
		}
	}
	if !found {
		t.Errorf("bare home recorded as %+v", r.Replacements)
	}
}

// A clone directory called "vx" is the public repository "o/vx", not a version
// suffix: it is not private.
func TestRewriteVersionLookingNameIsNotAVersion(t *testing.T) {
	env := Env{Clone: func(p, _ string) (string, string, bool) {
		return "/Users/alicia/src/vx", "github.com/o/vx", true
	}}
	if r := Rewrite("/Users/alicia/src/vx/a.go\n", nil, env); len(r.PrivateDirs) != 0 {
		t.Errorf("private dirs %v", r.PrivateDirs)
	}
	env.Clone = func(p, _ string) (string, string, bool) {
		return "/Users/alicia/src/zzz", "github.com/o/r/v2", true
	}
	if r := Rewrite("/Users/alicia/src/zzz/a.go\n", nil, env); len(r.PrivateDirs) != 1 || r.PrivateDirs[0] != "zzz" {
		t.Errorf("a /v2 module is judged by its repository name: %v", r.PrivateDirs)
	}
	if isDigits("") || isDigits("1x") || !isDigits("12") {
		t.Error("isDigits")
	}
}

func TestFSCloneRefusesWhatIsOutsideTheHome(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	os.MkdirAll(filepath.Join(root, "other", "x"), 0o755)
	os.MkdirAll(home, 0o755)
	// A go.mod ABOVE the home, reachable from a sibling directory.
	os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.org/above\n"), 0o644)
	f := FSClone()
	for name, p := range map[string]string{
		"outside the home": filepath.Join(root, "other", "x"),
		"the home itself":  home,
		"relative":         "home/x",
	} {
		if _, _, ok := f(p, home); ok {
			t.Errorf("%s: resolved as a clone", name)
		}
	}
}

func TestFSCloneRemembersAnAnswer(t *testing.T) {
	home := filepath.Join(t.TempDir(), "home")
	proj := filepath.Join(home, "p")
	os.MkdirAll(filepath.Join(proj, "sub"), 0o755)
	gm := filepath.Join(proj, "go.mod")
	os.WriteFile(gm, []byte("module example.org/p\n"), 0o644)
	f := FSClone()
	if _, m, ok := f(filepath.Join(proj, "sub"), home); !ok || m != "example.org/p" {
		t.Fatalf("first lookup: %q %v", m, ok)
	}
	os.Remove(gm)
	if _, m, ok := f(filepath.Join(proj, "sub"), home); !ok || m != "example.org/p" {
		t.Errorf("second lookup was not served from the memo: %q %v", m, ok)
	}
}

func TestReadSmallReportsWhyItFailed(t *testing.T) {
	_, err := readSmall(filepath.Join(t.TempDir(), "absent"))
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a missing file must say so, got %v", err)
	}
	p := filepath.Join(t.TempDir(), "big")
	os.WriteFile(p, make([]byte, maxCloneRead+10), 0o644)
	if b, err := readSmall(p); err != nil || len(b) != maxCloneRead {
		t.Errorf("a big file is cut at the bound: %d %v", len(b), err)
	}
}

// A .git FILE that does not start with "gitdir:" is not a pointer, even when
// its text happens to be a path to a directory holding a config.
func TestFSCloneGitFileMustSayGitdir(t *testing.T) {
	home := filepath.Join(t.TempDir(), "home")
	proj := filepath.Join(home, "p")
	os.MkdirAll(proj, 0o755)
	os.MkdirAll(filepath.Join(home, "cfg"), 0o755)
	os.WriteFile(filepath.Join(home, "cfg", "config"), []byte("[remote \"origin\"]\n\turl = https://github.com/o/r.git\n"), 0o644)
	os.WriteFile(filepath.Join(proj, ".git"), []byte("../cfg\n"), 0o644)
	if _, m, ok := FSClone()(filepath.Join(proj, "a.go"), home); ok {
		t.Errorf("a .git file without gitdir: was followed to %q", m)
	}
	os.WriteFile(filepath.Join(proj, ".git"), []byte("gitdir: ../cfg\n"), 0o644)
	if _, m, ok := FSClone()(filepath.Join(proj, "a.go"), home); !ok || m != "github.com/o/r" {
		t.Errorf("a real gitdir pointer was not followed: %q %v", m, ok)
	}
}
