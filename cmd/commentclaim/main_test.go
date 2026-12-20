package main

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"

	cli "github.com/go-fleettools/fleettools/internal/hcli"
)

func drive(args ...string) (int, string, string) {
	var o, e bytes.Buffer
	code := cli.Drive(RootCmd(), args, &o, &e)
	return code, o.String(), e.String()
}

func withStdin(t *testing.T, s string) {
	old := stdin
	stdin = strings.NewReader(s)
	t.Cleanup(func() { stdin = old })
}

func withSource(t *testing.T, f func(dir, base, head string) source) {
	old := newSource
	newSource = f
	t.Cleanup(func() { newSource = old })
}

// twoCommits returns a repository and a base and head differing by one comment.
func twoCommits(t *testing.T, comment string) (repo, string, string) {
	r := newRepo(t)
	r.write("a.go", "package a\n")
	base := r.commit("base")
	r.write("a.go", "package a\n"+comment)
	return r, base, r.commit("head")
}

func TestRangeMode(t *testing.T) {
	r, base, head := twoCommits(t, "// It always fails.\n")
	code, out, _ := drive("--repo", r.dir, base, head)
	if code != 1 || !strings.Contains(out, "a.go:2: absolute") || !strings.Contains(out, "1 claim(s) name no holder") {
		t.Fatalf("code %d: %s", code, out)
	}
	r2, base2, head2 := twoCommits(t, "// It fails.\n")
	if code, out, _ := drive("--repo", r2.dir, base2, head2); code != 0 || out != "" {
		t.Fatalf("code %d: %s", code, out)
	}
	if code, _, errOut := drive("--repo", r.dir, base, "no-such-ref"); code != 2 || !strings.Contains(errOut, "commentclaim:") {
		t.Fatalf("code %d: %s", code, errOut)
	}
}

func TestUsage(t *testing.T) {
	for _, args := range [][]string{{}, {"one"}, {"a", "b", "c"}, {"--hook", "x"}, {"--last", "2", "x"}, {"--last", "2", "--hook"}} {
		if code, _, errOut := drive(args...); code == 0 || !strings.Contains(errOut, "usage") {
			t.Errorf("%v: code %d, %q", args, code, errOut)
		}
	}
}

func TestHook(t *testing.T) {
	r, base, head := twoCommits(t, "// It always fails.\n")
	line := func(local, remote string) string { return "refs/heads/x " + local + " refs/heads/x " + remote + "\n" }

	t.Run("refused", func(t *testing.T) {
		withStdin(t, line(head, base))
		code, _, errOut := drive("--hook", "--repo", r.dir)
		if code != 1 || !strings.Contains(errOut, "a.go:2: absolute") {
			t.Fatalf("code %d: %s", code, errOut)
		}
	})
	t.Run("clean", func(t *testing.T) {
		withStdin(t, line(base, base))
		if code, _, errOut := drive("--hook", "--repo", r.dir); code != 0 || errOut != "" {
			t.Fatalf("code %d: %s", code, errOut)
		}
	})
	t.Run("a deletion is not judged", func(t *testing.T) {
		withStdin(t, line(zeroSHA, base))
		if code, _, errOut := drive("--hook", "--repo", r.dir); code != 0 || errOut != "" {
			t.Fatalf("code %d: %s", code, errOut)
		}
	})
	t.Run("a new branch is judged against the merge base", func(t *testing.T) {
		r.git("update-ref", "refs/remotes/origin/main", base)
		r.git("symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
		withStdin(t, line(head, zeroSHA))
		if code, _, errOut := drive("--hook", "--repo", r.dir); code != 1 || !strings.Contains(errOut, "a.go:2: absolute") {
			t.Fatalf("code %d: %s", code, errOut)
		}
	})
	t.Run("a new branch with no base is unread", func(t *testing.T) {
		bare := newRepo(t)
		withStdin(t, line(head, zeroSHA))
		if code, _, errOut := drive("--hook", "--repo", bare.dir); code != 1 || !strings.Contains(errOut, "no base for a new branch") {
			t.Fatalf("code %d: %s", code, errOut)
		}
	})
	t.Run("an unreadable line", func(t *testing.T) {
		withStdin(t, "garbage\n")
		if code, _, errOut := drive("--hook", "--repo", r.dir); code != 1 || !strings.Contains(errOut, "unreadable pre-push line") {
			t.Fatalf("code %d: %s", code, errOut)
		}
	})
	t.Run("a ref that cannot be read", func(t *testing.T) {
		withStdin(t, line("1111111111111111111111111111111111111111", base))
		if code, _, errOut := drive("--hook", "--repo", r.dir); code != 1 || !strings.Contains(errOut, "commentclaim:") {
			t.Fatalf("code %d: %s", code, errOut)
		}
	})
	t.Run("stdin that fails", func(t *testing.T) {
		old := stdin
		stdin = failing{}
		defer func() { stdin = old }()
		if code, _, errOut := drive("--hook", "--repo", r.dir); code != 1 || !strings.Contains(errOut, "reading stdin") {
			t.Fatalf("code %d: %s", code, errOut)
		}
	})
}

type failing struct{}

func (failing) Read([]byte) (int, error) { return 0, errors.New("broken pipe") }

func TestSweep(t *testing.T) {
	r := newRepo(t)
	r.write("a.go", "package a\n")
	r.commit("root")
	r.write("a.go", "package a\n// It always fails.\n")
	r.commit("one")
	r.write("a.go", "package a\n// It always fails.\n// Fine.\n")
	r.commit("two")
	r.write("a.go", "package a\n// It always fails.\n// Fine.\n// of which three, and only two\n// gone\n")
	r.commit("three")

	code, out, _ := drive("--repo", r.dir, "--last", "10")
	for _, want := range []string{"commits judged: 3 (root commits skipped: 1); commits with a finding: 2", "absolute", "count-units", " 1\n"} {
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("code %d, missing %q: %s", code, want, out)
		}
	}
	if code, _, errOut := drive("--repo", t.TempDir(), "--last", "2"); code != 2 || !strings.Contains(errOut, "commentclaim:") {
		t.Fatalf("code %d: %s", code, errOut)
	}
	withSource(t, func(string, string, string) source { return fake{errAdded: errors.New("boom")} })
	if code, _, errOut := drive("--repo", r.dir, "--last", "2"); code != 2 || !strings.Contains(errOut, "boom") {
		t.Fatalf("code %d: %s", code, errOut)
	}
}

func TestMainExitsWithTheStatus(t *testing.T) {
	oldArgs, oldExit := os.Args, cli.OsExit
	t.Cleanup(func() { os.Args, cli.OsExit = oldArgs, oldExit })
	exited := -1
	cli.OsExit = func(code int) { exited = code }
	os.Args = []string{"commentclaim"}
	main()
	if exited != 2 {
		t.Errorf("exit = %d, want 2", exited)
	}
}

func TestSourceIsInjectable(t *testing.T) {
	withSource(t, func(dir, base, head string) source {
		f := whole("a.go", "// always\n")
		return f
	})
	if code, out, _ := drive("x", "y"); code != 1 || !strings.Contains(out, "always") {
		t.Fatalf("code %d: %s", code, out)
	}
}

// FuzzExtract throws arbitrary text at each lexer. A segment must sit on a line
// of the input, and a block's lines must be consecutive.
func FuzzExtract(f *testing.F) {
	for i, s := range []string{
		"// a\n/* b\n * c */ d\n`raw // x\n` // y\n",
		"# a\necho \"# b\" $# ${#x} # c\n",
		"<!-- a\n b --><!-- c -->{{/* d */}}\n{{- /* e",
		"'\\'' \"\\\" // \n/*/ */ ",
		"a = \"\"\"x\"y\"\"\" # c 'd\n=begin\n=end\nputs \"#{h[\"it's\"]}\" # e\n",
		"k: a\n  - 'b # c 'd\n- \"e # f\"\n",
		"x = \"${upper(\"it's\")}\" // c\n/* d */ %{ e }\n",
		"x = f\"{d[\"it's\"]}\" # c\n\"\"\"d\n# e\n\"\"\"\n",
		"a: b # c\n\tdef: \\\n\tg\n",
	} {
		f.Add(uint8(i), []byte(s))
	}
	f.Fuzz(func(t *testing.T, k uint8, data []byte) {
		// every kind kindOf can return, so that each lexer is reached
		kinds := []string{"c", "hash", "html", "", "hashany", "yaml", "hcl", "py", "make", "md", "rust", "cc", "js", "java", "swift", "kotlin"}
		kind := kinds[int(k)%len(kinds)]
		lines := strings.Count(string(data), "\n") + 1
		for _, b := range blocksOf(kind, data) {
			if len(b.segs) == 0 {
				t.Fatal("empty block")
			}
			for i, s := range b.segs {
				if s.line < 1 || s.line > lines {
					t.Fatalf("line %d outside 1..%d", s.line, lines)
				}
				if i > 0 && s.line != b.segs[i-1].line+1 {
					t.Fatalf("lines %d then %d are not consecutive", b.segs[i-1].line, s.line)
				}
				claimsOf(s.text)
				cardinals(s.text)
			}
		}
	})
}

// FuzzParseDiff throws arbitrary text at the diff reader: it answers or errs.
func FuzzParseDiff(f *testing.F) {
	f.Add([]byte("+++ b/a.go\n@@ -1 +1,2 @@\n-x\n+y\n+++ z\n"))
	f.Add([]byte("+++ \"b/q\\\"\"\n@@ -0,0 +99999999999999999999 @@\n+x\n"))
	f.Add([]byte("@@ -1 +1 @@\n+x\n+++ /dev/null\n@@ -1,3 +0,0 @@\n---\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		added, err := parseDiff(data)
		if err == nil && added == nil {
			t.Fatal("no map and no error")
		}
	})
}
