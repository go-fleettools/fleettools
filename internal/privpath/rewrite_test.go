package privpath

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const cloneRoot = "/Users/alicia/Documents/VCS/GIT/localhost/mholt-caddy-l4-audit"

func fakeClone(p, stop string) (string, string, bool) {
	if p == cloneRoot || strings.HasPrefix(p, cloneRoot+"/") {
		return cloneRoot, "github.com/mholt/caddy-l4", true
	}
	return "", "", false
}

// The shapes of the 2026-12-10 incident: a stack trace with both kinds of path
// and prose repeating the names the paths contain.
const caddyReport = "## Proof\n" +
	"goroutine 1 [running]:\n" +
	"\t/Users/alicia/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.27.4.darwin-arm64/src/testing/testing.go:1890 +0x4\n" +
	"\t" + cloneRoot + "/layer4/server.go:88 +0x1\n" +
	"The layer4 package keeps server.go small; layer4 and server.go again, see httpmatcher.go.\n"

func TestRewriteKeepsPublicNamesInProse(t *testing.T) {
	res := Rewrite(caddyReport, nil, Env{Clone: fakeClone})
	want := "## Proof\n" +
		"goroutine 1 [running]:\n" +
		"\t$GOROOT/src/testing/testing.go:1890 +0x4\n" +
		"\tgithub.com/mholt/caddy-l4/layer4/server.go:88 +0x1\n" +
		"The layer4 package keeps server.go small; layer4 and server.go again, see httpmatcher.go.\n"
	if res.Text != want {
		t.Fatalf("got:\n%s\nwant:\n%s", res.Text, want)
	}
	if res.Total() != 2 || len(res.Replacements) != 2 {
		t.Errorf("replacements %+v, want 2 distinct, 2 total", res.Replacements)
	}
	if len(res.PrivateDirs) != 1 || res.PrivateDirs[0] != "mholt-caddy-l4-audit" {
		t.Errorf("private dirs %v", res.PrivateDirs)
	}
	if len(res.Hunted) != 0 {
		t.Errorf("a directory name was hunted with no HuntDir: %v", res.Hunted)
	}
}

func TestRewriteSpellings(t *testing.T) {
	env := Env{
		ModCaches: []string{"/Users/alicia/cache/mod"},
		GOROOT:    "/Users/alicia/sdk/go1.27",
		Clone:     fakeClone,
	}
	cases := []struct{ name, in, want string }{
		{"default mod cache", "/Users/alicia/go/pkg/mod/github.com/x/y@v1.2.3/a.go", "$GOMODCACHE/github.com/x/y@v1.2.3/a.go"},
		{"custom mod cache", "/Users/alicia/cache/mod/github.com/x/y@v1.2.3/a.go", "$GOMODCACHE/github.com/x/y@v1.2.3/a.go"},
		{"toolchain", "/Users/alicia/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.27.4.linux-amd64/src/os/file.go", "$GOROOT/src/os/file.go"},
		{"goroot env", "/Users/alicia/sdk/go1.27/src/os/file.go", "$GOROOT/src/os/file.go"},
		{"other under home", "/Users/alicia/Documents/notes/todo.md", "~/Documents/notes/todo.md"},
		{"home alone", "see /Users/alicia now", "see ~ now"},
		{"trailing dot", "in /Users/alicia/a/b.go.", "in ~/a/b.go."},
		{"linux home", "/home/bob/src/x.go:3", "~/src/x.go:3"},
		{"windows", `C:\Users\bob\src\x.go`, "~/src/x.go"},
		{"clone", cloneRoot + "/a/b.go", "github.com/mholt/caddy-l4/a/b.go"},
		{"clone root", "at " + cloneRoot + ".", "at github.com/mholt/caddy-l4."},
		{"generic account kept", "/home/runner/work/x", "/home/runner/work/x"},
		{"dotdot is not resolved", "/Users/alicia/go/pkg/mod/../x", "~/go/pkg/mod/../x"},
		{"no path", "nothing here", "nothing here"},
	}
	for _, c := range cases {
		if got := Rewrite(c.in, nil, env).Text; got != c.want {
			t.Errorf("%s: %q -> %q, want %q", c.name, c.in, got, c.want)
		}
	}
}

func TestRewriteHuntsTheAccountButNotComponents(t *testing.T) {
	in := "by alicia at /Users/alicia/layer4/server.go; alicia again; layer4."
	res := Rewrite(in, nil, Env{})
	want := "by <name elided> at ~/layer4/server.go; <name elided> again; layer4."
	if res.Text != want {
		t.Fatalf("got %q want %q", res.Text, want)
	}
	// Known names are hunted with no path at all.
	if got := Rewrite("signed carol", []string{"carol"}, Env{}).Text; got != "signed <name elided>" {
		t.Errorf("known name: %q", got)
	}
	// ...but a generic one is not.
	if got := Rewrite("on the runner", []string{"runner"}, Env{}).Text; got != "on the runner" {
		t.Errorf("generic name hunted: %q", got)
	}
}

func TestRewriteHuntDirOnlyWhenAllowed(t *testing.T) {
	in := "audit in mholt-caddy-l4-audit, file " + cloneRoot + "/x.go"
	var asked []string
	yes := Env{Clone: fakeClone, HuntDir: func(n string) bool { asked = append(asked, n); return true }}
	res := Rewrite(in, nil, yes)
	if want := "audit in <name elided>, file github.com/mholt/caddy-l4/x.go"; res.Text != want {
		t.Errorf("hunted: got %q want %q", res.Text, want)
	}
	if len(res.Hunted) != 1 || len(asked) != 1 {
		t.Errorf("hunted %v asked %v", res.Hunted, asked)
	}
	no := Env{Clone: fakeClone, HuntDir: func(string) bool { return false }}
	if got := Rewrite(in, nil, no).Text; !strings.Contains(got, "audit in mholt-caddy-l4-audit,") {
		t.Errorf("a refused hunt still elided: %q", got)
	}
}

func TestRewriteNamedLikeThePublicRepoIsNotPrivate(t *testing.T) {
	root := "/Users/alicia/src/caddy-l4"
	env := Env{Clone: func(p, _ string) (string, string, bool) { return root, "github.com/mholt/caddy-l4", true }}
	if res := Rewrite(root+"/a.go", nil, env); len(res.PrivateDirs) != 0 {
		t.Errorf("a clone named like its repo is public: %v", res.PrivateDirs)
	}
	env.Clone = func(p, _ string) (string, string, bool) { return root, "github.com/mholt/caddy-l4/v2", true }
	if res := Rewrite(root+"/a.go", nil, env); len(res.PrivateDirs) != 0 {
		t.Errorf("a /vN suffix is not the name: %v", res.PrivateDirs)
	}
}

func TestRewriteCountsPerDistinctStringSortedByCount(t *testing.T) {
	in := "/Users/alicia/a /Users/alicia/b /Users/alicia/c /Users/bob/d bob"
	res := Rewrite(in, nil, Env{})
	if res.Total() != 5 {
		t.Fatalf("total %d: %+v", res.Total(), res.Replacements)
	}
	if res.Replacements[0].From != "/Users/alicia/" || res.Replacements[0].Count != 3 {
		t.Errorf("not sorted by count: %+v", res.Replacements)
	}
	for i := 1; i < len(res.Replacements); i++ {
		if res.Replacements[i].Count > res.Replacements[i-1].Count {
			t.Errorf("order: %+v", res.Replacements)
		}
	}
}

func TestRewriteUNC(t *testing.T) {
	res := Rewrite(`on \\FILESERVER\share$\thesis\main.tex ok`, nil, Env{})
	if !strings.Contains(res.Text, Placeholder) || strings.Contains(res.Text, "FILESERVER") {
		t.Errorf("unc not elided: %q", res.Text)
	}
}

func TestFSClone(t *testing.T) {
	home := t.TempDir()
	mk := func(rel, content string) string {
		p := filepath.Join(home, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	mk("a/go.mod", "// c\nmodule example.org/a/v2\n\ngo 1.22\n")
	mk("a/pkg/x.go", "package x")
	mk("b/.git/config", "[core]\n\tbare = false\n[remote \"origin\"]\n\turl = git@github.com:own/repo.git\n")
	mk("b/sub/y.go", "package y")
	mk("c/go.mod", "module ../evil\n")
	mk("c/.git/config", "[remote \"origin\"]\n\turl = https://user:tok@host.example/o/r.git\n")
	// A linked worktree: .git is a file, the config lives with the common dir.
	mk("main/.git/config", "[remote \"origin\"]\n\turl = https://github.com/own/wt\n")
	mk("main/.git/worktrees/w/commondir", "../..\n")
	mk("w/.git", "gitdir: "+filepath.Join(home, "main/.git/worktrees/w")+"\n")
	mk("w/z.go", "package z")
	mk("d/none.txt", "")

	f := FSClone()
	for _, c := range []struct {
		p, root, mod string
		ok           bool
	}{
		{"a/pkg/x.go", "a", "example.org/a/v2", true},
		{"b/sub/y.go", "b", "github.com/own/repo", true},
		{"c/anything", "c", "host.example/o/r", true}, // a hostile module line is refused, the remote is used
		{"w/z.go", "w", "github.com/own/wt", true},
		{"d/none.txt", "", "", false},
		{"a/pkg/../x.go", "", "", false},
	} {
		p := filepath.Join(home, c.p)
		if strings.Contains(c.p, "..") {
			p = home + "/" + c.p // Join would clean the dots away
		}
		root, mod, ok := f(p, home)
		wantRoot := ""
		if c.root != "" {
			wantRoot = filepath.Join(home, c.root)
		}
		if root != wantRoot || mod != c.mod || ok != c.ok {
			t.Errorf("%s: got (%q,%q,%v) want (%q,%q,%v)", c.p, root, mod, ok, wantRoot, c.mod, c.ok)
		}
	}
	if _, _, ok := f(home, home); ok {
		t.Error("the home directory itself must not resolve")
	}
	if _, _, ok := f("relative/p", home); ok {
		t.Error("a relative path must not resolve")
	}
}

func TestCleanModuleRefusesImplausible(t *testing.T) {
	for _, m := range []string{"", "a b", "../x", "a/../b", strings.Repeat("a", 300), "/abs"} {
		if cleanModule(m) != "" {
			t.Errorf("%q accepted", m)
		}
	}
	if cleanModule("example.org/a/b") == "" {
		t.Error("plain module refused")
	}
}

func FuzzRewrite(f *testing.F) {
	for _, s := range []string{
		caddyReport,
		"/Users/alicia/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.27.4.darwin-arm64",
		`C:\Users\bob\x\..\y`,
		"/home/.zpkg/a/b /home/runner/x \\\\h\\s\\a\\b",
		"/Users/ab/ /Users//Users/alicia/x.",
	} {
		f.Add(s, "carol")
	}
	f.Fuzz(func(t *testing.T, text, name string) {
		// Bound the work: the fuzzer is not the place to test a 1 GiB input.
		if len(text) > 1<<16 || len(name) > 256 {
			t.Skip()
		}
		env := Env{
			Clone:   fakeClone,
			HuntDir: func(string) bool { return true },
		}
		res := Rewrite(text, []string{name}, env)
		if res.Total() < 0 {
			t.Fatal("negative total")
		}
		// A text with no path marker, no backslash and no name to hunt is
		// returned unchanged.
		l := strings.ToLower(text)
		if !strings.Contains(l, "/users") && !strings.Contains(l, "/home") &&
			!strings.Contains(l, "users") && !strings.Contains(text, `\`) &&
			// A UNC path is private too, and its lead is two slashes of
			// either kind (unc.go: [/\\]{2,16}).
			!strings.Contains(text, "//") &&
			(name == "" || genericAccounts[name] || len(name) < minBareAccount || !strings.Contains(l, strings.ToLower(name))) &&
			// The name is hunted as the reader sees it as well: a full-width 0
			// is a 0 once normalised, and the text is hunted in that spelling.
			(len(name) < minBareAccount || genericAccounts[name] || normView(name) == "" || !strings.Contains(strings.ToLower(normView(text)), strings.ToLower(normView(name)))) {
			if res.Text != text {
				t.Fatalf("changed a text with nothing private: %q (name %q) -> %q", text, name, res.Text)
			}
		}
		for _, r := range res.Replacements {
			if r.Count <= 0 {
				t.Fatalf("empty replacement %+v", r)
			}
		}
	})
}
