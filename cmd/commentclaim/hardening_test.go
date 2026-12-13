package main

import (
	"runtime"
	"strings"
	"testing"
)

func TestParseDiffRefusesABinaryFileThatHasAKind(t *testing.T) {
	cases := []struct {
		name, line string
		refused    bool
	}{
		{"a source file", "Binary files a/x.go and b/x.go differ", true},
		{"a source file added", "Binary files /dev/null and b/x.go differ", true},
		{"a quoted name", `Binary files "a/q\"x.go" and "b/q\"x.go" differ`, true},
		{"a name with no ' and '", "Binary files x.go differ", true},
		{"an unreadable quoted name", `Binary files a/x and "b/q differ`, true},
		{"a deleted file has nothing added", "Binary files a/x.go and /dev/null differ", false},
		{"a file with no kind", "Binary files a/bin and b/bin differ", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := parseDiff([]byte("diff --git a/x b/x\n" + c.line + "\n"))
			if (err != nil) != c.refused {
				t.Fatalf("err = %v, refused = %v", err, c.refused)
			}
		})
	}
}

// The holder must be a declaration, in the head tree, of a test file.
func TestHasTestReadsDeclarationsOnly(t *testing.T) {
	r := newRepo(t)
	r.write("a.go", "package a\n")
	r.write("a_test.go", "package a\n\n// TODO: TestMention and func TestInComment(t *testing.T)\nvar s = `\n`\nfunc TestGo(t *testing.T) {}\nfunc (s *S) TestMethod(t *testing.T) {}\n")
	r.write("t_test.py", "def helper(): pass\n    def test_py(self):\n        pass\nasync def test_async():\n    pass\n# def test_commented\n")
	r.write("a_test.rs", "pub async fn rust_test() {}\nfn rust_plain<T>() {}\n")
	r.write("a.test.js", "function jsFunc() {}\ntest('jsTest', () => {})\n  it(\"jsIt\", () => {})\n")
	r.write("a.bats", "@test \"batsTest\" {\n}\n")
	r.write("a_test.c", "static void c_test(void) {}\n")
	r.write("a_test.sh", "shell_test() {\n}\n")
	head := r.commit("c")
	g := gitSource{r.dir, head, head}
	for name, want := range map[string]bool{
		"TestGo": true, "TestMethod": true, "test_py": true, "test_async": true,
		"rust_test": true, "rust_plain": true, "jsFunc": true, "jsTest": true, "jsIt": true,
		"batsTest": true, "c_test": true, "shell_test": true,
		"TestMention": false, "TestInComment": false, "test_commented": false, "TestGhost": false,
		"s": false, "helper": true, "TestG": false,
	} {
		got, err := g.HasTest(name)
		if err != nil || got != want {
			t.Errorf("HasTest(%q) = %v, %v; want %v", name, got, err, want)
		}
	}
}

func TestAMentionInATestFileHoldsNothing(t *testing.T) {
	r := newRepo(t)
	r.write("a.go", "package a\n")
	base := r.commit("base")
	r.write("a.go", "package a\n// This always fails the build, held by TestGhost.\n")
	r.write("a_test.go", "package a\n\n// TODO: write a test TestGhost.\n")
	head := r.commit("c")
	fs, err := analyze(gitSource{r.dir, base, head})
	if err != nil || rules(fs) != "absolute,held-by-missing" {
		t.Fatalf("%v %v", fs, err)
	}
}

func TestHashCommentAfterAnApostropheOrAnOpenQuote(t *testing.T) {
	cases := []struct {
		name, src string
		want      int
	}{
		{"an apostrophe", "echo it's done # a comment\n", 1},
		{"an apostrophe, twice", "echo it's done, isn't it # a comment\n", 1},
		{"a quoted string, then a comment", "x='a b' # a comment\n", 1},
		{"a quoted string hides its hash", "echo 'a # b'\n", 0},
		{"a double-quoted string hides its hash", "echo \"a # b\"\n", 0},
		{"a quote that never closes", "echo \"oops # a comment\n", 1},
		{"a quote after a space", "echo 'a' # c\n", 1},
		{"a quote at the start of the line", "'a # b'\n", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := len(lexHash(strings.Split(c.src, "\n"))); got != c.want {
				t.Fatalf("%d segments, want %d", got, c.want)
			}
		})
	}
}

func TestSameLineJoinsEachRunOnce(t *testing.T) {
	got := sameLine([]segment{{1, "a"}, {1, "b"}, {1, "c"}, {2, "d"}, {3, "e"}, {3, "f"}})
	want := []segment{{1, "a b c"}, {2, "d"}, {3, "e f"}}
	if len(got) != len(want) {
		t.Fatalf("%v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("%d: %v, want %v", i, got[i], want[i])
		}
	}
}

// Allocation counts are exact under load: 4x the comments on one line must cost
// about 4x the allocations, not 16x.
func TestOneLineOfCommentsIsLinear(t *testing.T) {
	mallocs := func(n int) float64 {
		src := []byte(strings.Repeat("/*x*/", n))
		var a, b runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&a)
		blocksOf("c", src)
		runtime.ReadMemStats(&b)
		return float64(b.Mallocs - a.Mallocs)
	}
	bytesOf := func(n int) float64 {
		src := []byte(strings.Repeat("/*x*/", n))
		var a, b runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&a)
		blocksOf("c", src)
		runtime.ReadMemStats(&b)
		return float64(b.TotalAlloc - a.TotalAlloc)
	}
	const n = 1 << 12
	if r := mallocs(4*n) / mallocs(n); r > 5 {
		t.Errorf("4x the segments made %.1fx the allocations", r)
	}
	if r := bytesOf(4*n) / bytesOf(n); r > 5 {
		t.Errorf("4x the segments allocated %.1fx the bytes", r)
	}
}
