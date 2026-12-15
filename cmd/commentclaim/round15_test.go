package main

import (
	"os"
	"os/exec"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"testing"
)

// Review round 15: the lexers' string rules (H2, H3, M4, M5, L6) and the memory
// bound of a whole analysis (H1).
func TestR15Probes(t *testing.T) {
	const claim = "this guard always refuses, no escape"
	for _, c := range []struct{ name, file, src, want string }{
		// Control: a plain comment after code is read.
		{"sh plain comment is caught", "a.sh", "x=1 # " + claim + ", it doesn't fail open\n", "refuse"},
		// H2: a single-quoted string spans lines in shell, Ruby and TOML.
		{"sh awk program over lines", "a.sh", "awk '{\n print $1\n}' f # " + claim + ", it doesn't fail open\n", "refuse"},
		{"sh jq filter over lines", "a.sh", "jq '.a\n | .b' f # " + claim + ", it doesn't fail open\n", "refuse"},
		{"sh python -c over lines", "a.sh", "python3 -c 'import os\nprint(1)\n' # " + claim + ", it doesn't fail open\n", "refuse"},
		{"ruby single quote over lines", "a.rb", "x = 'a\nb' # " + claim + ", it doesn't fail open\n", "refuse"},
		{"toml literal multi-line string", "a.toml", "k = '''\na\n''' # " + claim + ", it doesn't fail open\n", "refuse"},
		{"sh text in a string over lines is refused, fail closed", "a.sh", "echo 'a\n # " + claim + "\n'\n", "refuse"},
		// H3: a backslash is not an escape in a literal string.
		{"sh backslash closes a single quote", "a.sh", "tr -d '\\' # " + claim + ", it doesn't\n", "refuse"},
		{"yaml backslash closes a single quote", "a.yml", "k: 'C:\\' # " + claim + ", it doesn't\n", "refuse"},
		{"toml backslash closes a literal string", "a.toml", "k = 'C:\\' # " + claim + ", it doesn't\n", "refuse"},
		{"sh double quote still escapes", "a.sh", "echo \"a\\\" # " + claim + "\"\n", "clean"},
		// A quote that never closes keeps the comment, and one that closes later
		// withdraws it.
		{"sh unclosed quote keeps the comment", "a.sh", "echo a 'b # " + claim + "\n", "refuse"},
		{"sh closing quote later never withdraws the comment", "a.sh", "echo a 'b # " + claim + "\nc'\n", "refuse"},
		// M4: Make has no quoting before a comment.
		{"make double quote then hash", "Makefile", "MSG = \"a # " + claim + "\"\n", "refuse"},
		{"make single quote then hash", "Makefile", "X = 'a # " + claim + "'\n", "refuse"},
		{"make word then hash", "Makefile", "X = a# " + claim + "\n", "refuse"},
		// M5: a node property before a block scalar indicator.
		{"yaml anchor then block scalar", "a.yml", "- &a |\n  read -p \"Name: \" n # " + claim + " \"x\"\n", "refuse"},
		{"yaml tag then block scalar", "a.yml", "- !!str |\n  read -p \"Name: \" n # " + claim + " \"x\"\n", "refuse"},
		{"yaml document start then block scalar", "a.yml", "--- |\n  read -p \"Name: \" n # " + claim + " \"x\"\n", "refuse"},
		{"yaml anchor key then block scalar", "a.yml", "- &a k: |\n    read -p \"Name: \" n # " + claim + " \"x\"\n", "refuse"},
		{"yaml anchor then block scalar ends at dedent", "a.yml", "- &a |\n  text\nk: v # " + claim + "\n", "refuse"},
		{"yaml document marker ends a block scalar", "a.yml", "k: |\n  text\n---\nk: v # " + claim + "\n", "refuse"},
		// L6: a member dot, then a comment or a line break, then a keyword.
		{"ts dot comment keyword regex", "a.ts", "const r = o. /* c */ if(a) / 2; // " + claim + " 'x'\n", "refuse"},
		{"ts dot then comment-only line", "a.ts", "const r = o.\n/* c */\n if(a) / 2; // " + claim + " 'x'\n", "refuse"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := verdict(t, c.file, c.src); got != c.want {
				t.Errorf("got %s, want %s", got, c.want)
			}
		})
	}
}

func TestR15Helpers(t *testing.T) {
	for l, want := range map[string]int{"- &a |": 0, "- !!str |": 0, "- &a key: |": 2, "- k: |": 2, "k: |": 0} {
		if got := nodeIndent(l); got != want {
			t.Errorf("nodeIndent(%q) = %d, want %d", l, got, want)
		}
	}
	for l, want := range map[string]bool{"---": true, "--- |": true, "...": true, "-- x": false, "a ---": false, "": false} {
		if got := docMarker(l); got != want {
			t.Errorf("docMarker(%q) = %v, want %v", l, got, want)
		}
	}
	if !afterMemberDot("o. /* c */ if", 11, false) {
		t.Error("afterMemberDot: a comment between the dot and the name")
	}
	if !endsInMemberDot("o. /* c */") || endsInMemberDot("o /* c */") {
		t.Error("endsInMemberDot")
	}
}

// A dependency count is let through when its block names the triplet, however the
// names are spread over its lines, and refused when one is missing.
func TestR15DepCountTripletOverLines(t *testing.T) {
	all := "// GOOS\n// GOARCH\n// CGO_ENABLED\n// 12 packages\n"
	if got := verdict(t, "a.go", all); got != "clean" {
		t.Errorf("triplet named: %s", got)
	}
	for _, miss := range []string{"GOOS", "GOARCH", "CGO_ENABLED"} {
		src := strings.Replace(all, miss, "x", 1)
		if got := verdict(t, "a.go", src); got != "refuse" {
			t.Errorf("%s missing: %s", miss, got)
		}
	}
	if got := verdict(t, "a.go", "// goos\n// Goarch\n// cgo_enabled\n// 12 packages\n"); got != "clean" {
		t.Errorf("triplet in lower case: %s", got)
	}
}

func TestR15LineSet(t *testing.T) {
	var s lineSet
	for _, n := range []int{1, 2, 5, 9, 10} {
		if !s.add(n) {
			t.Fatalf("add(%d) refused", n)
		}
	}
	if len(s.runs) != 3 || s.count() != 5 {
		t.Fatalf("runs = %v, count = %d", s.runs, s.count())
	}
	if s.add(10) || s.add(2) || s.count() != 5 {
		t.Error("a line that does not follow the set was taken")
	}
	for n, want := range map[int]bool{0: false, 1: true, 2: true, 3: false, 4: false, 5: true, 6: false, 8: false, 9: true, 10: true, 11: false} {
		if got := s.has(n); got != want {
			t.Errorf("has(%d) = %v, want %v", n, got, want)
		}
	}
	if (lineSet{}).has(1) {
		t.Error("an empty set holds a line")
	}
}

func TestR15ParseDiffRefusals(t *testing.T) {
	for name, in := range map[string]string{
		"lines out of order":   "+++ b/a.go\n@@ -0,0 +3,1 @@\n+x\n@@ -0,0 +1,1 @@\n+y\n",
		"hunk start too large": "+++ b/a.go\n@@ -0,0 +2147483647,2 @@\n+x\n+y\n",
		"hunk count too large": "+++ b/a.go\n@@ -0,0 +2,2147483647 @@\n+x\n",
	} {
		if _, err := parseDiff([]byte(in)); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	got, err := parseDiff([]byte("+++ b/a.go\n@@ -1,2 +1,3 @@\n a\n-b\n+c\n+d\n e\n\\ No newline\n"))
	if err != nil {
		t.Fatal(err)
	}
	if s := got["a.go"]; s.count() != 2 || !s.has(2) || !s.has(3) {
		t.Errorf("added = %v", s.runs)
	}
}

func TestR15SegList(t *testing.T) {
	var l segList
	for i := 1; i <= 70000; i++ {
		l.add(segment{i, "x"})
	}
	l.pop(69990)
	if l.n != 10 || len(l.all()) != 10 || l.last().line != 10 {
		t.Fatalf("n = %d, len = %d", l.n, len(l.all()))
	}
	l = segList{}
	l.add(segment{1, "x"})
	l.pop(1)
	l.add(segment{2, "y"})
	if got := l.all(); len(got) != 1 || got[0].line != 2 {
		t.Errorf("after pop to empty: %v", got)
	}
	d := segList{drop: true}
	d.add(segment{1, "x"})
	d.add(segment{2, "y"})
	d.pop(1)
	if d.n != 1 || d.all() != nil {
		t.Errorf("drop list: n = %d", d.n)
	}
	// segsOf lexes a small list once, and a large one again into its exact size.
	for _, c := range []struct{ n, passes int }{{10, 1}, {segChunk + 10, 2}} {
		passes := 0
		got := segsOf(func(sl *segList) {
			passes++
			for i := 1; i <= c.n; i++ {
				sl.add(segment{i, "x"})
			}
		})
		if passes != c.passes || len(got) != c.n {
			t.Errorf("n=%d: %d passes, %d segments", c.n, passes, len(got))
		}
		if c.passes == 2 && cap(got) != len(got) {
			t.Errorf("n=%d: cap %d, len %d: the list is not of its exact size", c.n, cap(got), len(got))
		}
	}
}

// bombSource is a source with one big file of which every line is added.
type bombSource struct {
	name string
	data []byte
	set  lineSet
}

func (b bombSource) Added() (map[string]lineSet, error) {
	return map[string]lineSet{b.name: b.set}, nil
}
func (b bombSource) File(string) ([]byte, error)  { return b.data, nil }
func (b bombSource) Trailers() ([]string, error)  { return nil, nil }
func (b bombSource) HasTest(string) (bool, error) { return false, nil }

// A whole analysis of one file of the bound holds its memory to a multiple of the
// input for every shape that makes millions of comment lines (round 15, H1; CI run
// 49143141699 held the yaml shape of round 14 out of a 2 GiB address space).
func TestR11SegmentBombAnalyze(t *testing.T) {
	only := os.Getenv("R15_SHAPE")
	old := debug.SetMemoryLimit(256 << 20)
	defer debug.SetMemoryLimit(old)
	for k, c := range []struct{ name, file, unit string }{
		{"js line comments", "a.js", "//a\n"},
		{"makefile hash lines", "Makefile", "#a\n"},
		{"markdown lines", "a.md", "a\n"},
		{"c spliced line comment", "a.c", "//\\\n"},
		{"yaml hash lines", "a.yml", "#a\n"},
		{"shell hash lines", "a.sh", "#a\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if only == "" {
				cmd := exec.Command(os.Args[0], "-test.run", "^TestR11SegmentBombAnalyze$", "-test.v")
				cmd.Env = append(os.Environ(), "R15_SHAPE="+strconv.Itoa(k))
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("shape %d: %v\n%s", k, err, out)
				}
				return
			}
			if only != strconv.Itoa(k) {
				return
			}
			data := []byte(strings.Repeat(c.unit, maxFile/len(c.unit)))
			var set lineSet
			set.runs = []lineRun{{1, int32(maxFile/len(c.unit)) + 2}}
			src := bombSource{c.file, data, set}
			debug.FreeOSMemory()
			if _, err := analyze(src); err != nil {
				t.Fatalf("analyze: %v", err)
			}
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			t.Logf("%s: Sys %d MiB for %d MiB", c.name, m.Sys>>20, len(data)>>20)
			if m.Sys > 768<<20 {
				t.Fatalf("the process took %d MiB from the system for %d MiB of input", m.Sys>>20, len(data)>>20)
			}
		})
	}
}

// parseDiff of a diff of the bound (git.go maxGitOut) of one-line additions keeps
// its added lines as one run, not a map entry each.
func TestR11SegmentBombParseDiff(t *testing.T) {
	only := os.Getenv("R15_DIFF")
	if only == "" {
		cmd := exec.Command(os.Args[0], "-test.run", "^TestR11SegmentBombParseDiff$", "-test.v")
		cmd.Env = append(os.Environ(), "R15_DIFF=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("child: %v\n%s", err, out)
		}
		return
	}
	old := debug.SetMemoryLimit(256 << 20)
	defer debug.SetMemoryLimit(old)
	head := "+++ b/a.go\n@@ -0,0 +1," + strconv.Itoa((maxGitOut-64)/2) + " @@\n"
	diff := []byte(head + strings.Repeat("+\n", (maxGitOut-64)/2))
	debug.FreeOSMemory()
	got, err := parseDiff(diff)
	if err != nil {
		t.Fatal(err)
	}
	s := got["a.go"]
	if len(s.runs) != 1 || s.count() != (maxGitOut-64)/2 {
		t.Fatalf("runs = %v", s.runs)
	}
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	t.Logf("Sys %d MiB for %d MiB", m.Sys>>20, len(diff)>>20)
	if m.Sys > 512<<20 {
		t.Fatalf("the process took %d MiB from the system for %d MiB of diff", m.Sys>>20, len(diff)>>20)
	}
}
