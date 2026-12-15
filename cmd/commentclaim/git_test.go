package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseDiff(t *testing.T) {
	const d = `diff --git a/a.go b/a.go
--- a/a.go
+++ b/a.go
@@ -1,2 +3 @@
-old1
-old2
\ No newline at end of file
+// new
@@ -9,0 +10,3 @@
+// x
+++ not a header
+// z
diff --git a/gone.go b/gone.go
--- a/gone.go
+++ /dev/null
@@ -1,2 +0,0 @@
---- looks like a header
-b
diff --git "a/q\"x.go" "b/q\"x.go"
--- "a/q\"x.go"
+++ "b/q\"x.go"
@@ -0,0 +1 @@
+// q
diff --git a/bin b/bin
Binary files a/bin and b/bin differ
`
	got, err := parseDiff([]byte(d))
	if err != nil {
		t.Fatal(err)
	}
	if a := got["a.go"]; a.count() != 4 || !a.has(3) || !a.has(10) || !a.has(11) || !a.has(12) {
		t.Errorf("a.go = %v", got["a.go"])
	}
	if q := got["q\"x.go"]; q.count() != 1 || !q.has(1) {
		t.Errorf("quoted = %v", got)
	}
	if _, ok := got["gone.go"]; ok || got[""].count() != 0 {
		t.Errorf("a deleted file has no added lines: %v", got)
	}
}

func TestParseDiffContextLines(t *testing.T) {
	got, err := parseDiff([]byte("+++ b/a.go\n@@ -1,2 +1,3 @@\n c1\n+n\n c2\n"))
	if err != nil || !got["a.go"].has(2) || got["a.go"].count() != 1 {
		t.Fatalf("%v %v", got, err)
	}
}

func TestGroup(t *testing.T) {
	if got := group(nil, 1); got != "" {
		t.Errorf("group(nil) = %q", got)
	}
	if got := group([]string{"a", "b"}, 1); got != "b" {
		t.Errorf("group = %q", got)
	}
	if got := group([]string{"a"}, 2); got != "" {
		t.Errorf("group short = %q", got)
	}
}

func TestParseDiffErrors(t *testing.T) {
	for _, d := range []string{"+++ b/a\n@@ -x +y @@\n", "+++ \"b/a\n"} {
		if _, err := parseDiff([]byte(d)); err == nil {
			t.Errorf("no error for %q", d)
		}
	}
}

// repo is a throwaway git repository for the end-to-end tests.
type repo struct {
	t   *testing.T
	dir string
}

func newRepo(t *testing.T) repo {
	r := repo{t, t.TempDir()}
	r.git("init", "-q", "-b", "main")
	return r
}

func (r repo) git(args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", append([]string{"-C", r.dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (r repo) write(name, content string) {
	r.t.Helper()
	p := filepath.Join(r.dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

// commit stages everything and returns the new HEAD.
func (r repo) commit(msg string) string {
	r.git("add", "-A")
	r.git("commit", "-q", "-m", msg)
	return r.git("rev-parse", "HEAD")
}

func TestGitSource(t *testing.T) {
	r := newRepo(t)
	r.write("a.go", "package a\n")
	r.write("a_test.go", "package a\n\nfunc TestHeld(t *testing.T) {}\n\nfunc TestHeldMore(t *testing.T) {}\n")
	r.write("gone.go", "package a\n")
	r.write("README.md", "x\n")
	base := r.commit("base")

	cases := []struct {
		name, comment, msg, want string
	}{
		{"unheld", "// This always fails.\n", "c", "absolute"},
		{"held", "// This always fails, held by TestHeld.\n", "c", ""},
		{"prefix of another name is not the name", "// This always fails, held by TestHel.\n", "c", "absolute,held-by-missing"},
		{"absent", "// This always fails, held by TestGhost.\n", "c", "absolute,held-by-missing"},
		{"measured is no holder", "// This always fails (measured: exit 1, go vet).\n", "c", "absolute"},
		{"trailer", "// This always fails.\n", "c\n\nHeld-by: a.go TestHeld\n", ""},
		{"trailer without a file", "// This always fails.\n", "c\n\nHeld-by: TestHeld\n", "absolute"},
		{"trailer measured is no holder", "// This always fails.\n", "c\n\nMeasured: a.go exit 2, tool x\n", "absolute"},
		{"no claim", "// This fails.\n", "c", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r.git("checkout", "-q", "-B", "work", base)
			r.write("a.go", "package a\n"+c.comment)
			r.write("README.md", "never always\n")
			r.git("rm", "-q", "gone.go")
			head := r.commit(c.msg)
			fs, err := analyze(gitSource{r.dir, base, head})
			if err != nil {
				t.Fatal(err)
			}
			if got := rules(fs); got != c.want {
				t.Fatalf("rules = %q, want %q: %v", got, c.want, fs)
			}
		})
	}

	t.Run("errors", func(t *testing.T) {
		bad := gitSource{r.dir, base, "no-such-ref"}
		if _, err := bad.Added(); err == nil {
			t.Error("Added: no error")
		}
		if _, err := bad.Trailers(); err == nil {
			t.Error("Trailers: no error")
		}
		if _, err := bad.File("a.go"); err == nil {
			t.Error("File: no error")
		}
		if _, err := bad.HasTest("TestHeld"); err == nil {
			t.Error("HasTest: no error")
		}
		if ok, err := (gitSource{r.dir, base, base}).HasTest("not an identifier"); ok || err != nil {
			t.Errorf("HasTest on a non-identifier = %v, %v", ok, err)
		}
		if ok, err := (gitSource{r.dir, base, base}).HasTest("TestAbsent"); ok || err != nil {
			t.Errorf("HasTest on an absent name = %v, %v", ok, err)
		}
	})

	t.Run("stderr is kept up to its bound", func(t *testing.T) {
		w := &capWriter{max: 8}
		for _, p := range []string{"abcde", "fghij", "klm"} {
			if n, err := w.Write([]byte(p)); n != len(p) || err != nil {
				t.Fatalf("Write(%q) = %d, %v", p, n, err)
			}
		}
		if got := w.String(); got != "abcdefgh" {
			t.Errorf("kept %q, want abcdefgh", got)
		}
	})

	t.Run("a file over the bound is unread", func(t *testing.T) {
		old := maxFile
		maxFile = 4
		defer func() { maxFile = old }()
		if _, err := (gitSource{r.dir, base, base}).File("a.go"); err == nil || !strings.Contains(err.Error(), "(4 bytes allowed)") {
			// Only gitLimit's check of out.over writes this. When git exits
			// before the cancel, cmd.Run reports the copy error, which also
			// says "bound": the message of the check is the witness.
			t.Fatalf("err = %v", err)
		}
	})
}
