package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fake is a source with no git behind it.
type fake struct {
	added    map[string]map[int]bool
	files    map[string]string
	trailers []string
	tests    map[string]bool

	errAdded, errFile, errTrailers, errTest error
}

func (f fake) Added() (map[string]map[int]bool, error) { return f.added, f.errAdded }
func (f fake) File(n string) ([]byte, error)           { return []byte(f.files[n]), f.errFile }
func (f fake) Trailers() ([]string, error)             { return f.trailers, f.errTrailers }
func (f fake) HasTest(n string) (bool, error)          { return f.tests[n], f.errTest }

// whole returns a fake whose one file has every line added.
func whole(name, content string) fake {
	added := map[int]bool{}
	for i := range strings.Split(content, "\n") {
		added[i+1] = true
	}
	return fake{added: map[string]map[int]bool{name: added}, files: map[string]string{name: content}, tests: map[string]bool{}}
}

func rules(fs []finding) string {
	var r []string
	for _, f := range fs {
		r = append(r, f.rule)
	}
	return strings.Join(r, ",")
}

// The four comments of 2026-12-13, copied verbatim with their source commits
// (testdata/fixtures/SOURCES.txt). The gate judges them as they stand.
func TestFixturesAreRefused(t *testing.T) {
	cases := []struct{ fixture, as, rule string }{
		{"guardbash.go.txt", "main.go", "absolute"},
		{"index.html.txt", "index.html", "absolute"},
		{"ci.yml.txt", "ci.yml", "count-units"},
		{"extract.go.txt", "extract.go", "absolute"},
	}
	for _, c := range cases {
		t.Run(c.fixture, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join("testdata", "fixtures", c.fixture))
			if err != nil {
				t.Fatal(err)
			}
			fs, err := analyze(whole(c.as, string(data)))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(rules(fs), c.rule) {
				t.Fatalf("want a %s finding, got %v", c.rule, fs)
			}
		})
	}
}

// The second rule (go-ansible, 2026-12-13): a dependency count is refused
// unless its block names GOOS, GOARCH and CGO_ENABLED. The FAIL row is the
// agentsync comment pinned in SOURCES.txt; the PASS row is that comment with
// the triplet stated.
func TestDependencyCounts(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "fixtures", "ci.yml.txt"))
	if err != nil {
		t.Fatal(err)
	}
	fixture := strings.TrimRight(string(data), "\n")
	triplet := "\n          # on GOOS=darwin GOARCH=arm64 CGO_ENABLED=0"
	cases := []struct{ name, file, src, want string }{
		{"fixture", "ci.yml", fixture, "count-units,dep-count"},
		{"fixture with the triplet", "ci.yml", fixture + triplet, "count-units"},
		{"two of three", "a.go", "// 214 packages on GOOS=linux GOARCH=amd64\n", "dep-count"},
		{"all three, lower case", "a.go", "// 214 packages: goos linux, goarch amd64, cgo_enabled 0\n", ""},
		{"readme row", "README.md", "It has 12 dependencies.\n", "dep-count"},
		{"readme with triplet", "README.md", "It has 12 dependencies.\nGOOS GOARCH CGO_ENABLED\n", ""},
		{"readme absolute words are not read", "README.md", "It never fails.\n", ""},
		{"a count of something else", "a.go", "// 12 files\n", ""},
		{"the standard library", "a.go", "// 205 are the standard library\n", "dep-count"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fs, err := analyze(whole(c.file, c.src))
			if err != nil {
				t.Fatal(err)
			}
			if got := rules(fs); got != c.want {
				t.Fatalf("rules = %q, want %q: %v", got, c.want, fs)
			}
		})
	}
}

func TestHolders(t *testing.T) {
	const claim = "// This always fails"
	cases := []struct {
		name     string
		src      string
		tests    map[string]bool
		trailers []string
		want     string
	}{
		{"unheld", claim + "\n", nil, nil, "absolute"},
		{"held by a test that exists", claim + ", held by TestX.\n", map[string]bool{"TestX": true}, nil, ""},
		{"held by colon form", claim + " (held by: FuzzY)\n", map[string]bool{"FuzzY": true}, nil, ""},
		{"held by a test that is absent", claim + ", held by TestGhost.\n", nil, nil, "absolute,held-by-missing"},
		{"held by words, not a test", claim + ", held by the type system.\n", nil, nil, "absolute"},
		{"measured is no holder", claim + " (measured: exit 3, mytool --x)\n", nil, nil, "absolute"},
		{"measured exit 0 is no holder", claim + " (measured: exit 0, true)\n", nil, nil, "absolute"},
		{"measured without a command", claim + " (measured: exit x, go vet)\n", nil, nil, "absolute"},
		{"trailer test", claim + "\n", map[string]bool{"TestT": true}, []string{"Held-by: a.go TestT", ""}, ""},
		{"trailer test, on the line", claim + "\n", map[string]bool{"TestT": true}, []string{"Held-by: a.go:1 TestT"}, ""},
		{"trailer test, on another line", claim + "\n", map[string]bool{"TestT": true}, []string{"Held-by: a.go:9 TestT"}, "absolute"},
		{"trailer test, of another file", claim + "\n", map[string]bool{"TestT": true}, []string{"Held-by: b.go TestT"}, "absolute"},
		{"trailer test, bound to no file", claim + "\n", map[string]bool{"TestT": true}, []string{"Held-by: TestT"}, "absolute"},
		{"trailer test absent", claim + "\n", nil, []string{"Held-by: a.go TestT"}, "absolute,held-by-missing"},
		{"trailer name that is no test", claim + "\n", nil, []string{"Held-by: a.go helper"}, "absolute"},
		{"trailer measured is no holder", claim + "\n", nil, []string{"Measured: a.go exit 1, go vet ./..."}, "absolute"},
		{"trailer measured, of another file", claim + "\n", nil, []string{"Measured: b.go exit 1, go vet ./..."}, "absolute"},
		{"trailer measured, bound to no file", claim + "\n", nil, []string{"Measured: exit 1, go vet ./..."}, "absolute"},
		{"quoted span wrapping onto the next line is read as text", "// the word \"always\n// fails\" is quoted\n", nil, nil, "absolute"},
		{"quoted span on one line", "// the word \"always\" is quoted\n", nil, nil, ""},
		{"claim on the line after a wrapped quoted span", "// the word \"always\n// fails\" is quoted\n// this always fails\n", nil, nil, "absolute,absolute"},
		{"stray quote, claim on the next line", "// A 3.5\" disk.\n// This always fails the build.\n// See \"x\".\n", nil, nil, "absolute"},
		{"stray backtick, claim on the next line", "// Run `go test\n// This always fails the build.\n// ./...` first.\n", nil, nil, "absolute"},
		{"holder on another line of the block", "// held by TestX\n" + claim + "\n", map[string]bool{"TestX": true}, nil, ""},
		{"holder in the next block does not count", claim + "\n\n// held by TestX\n", map[string]bool{"TestX": true}, nil, "absolute"},
		{"no claim, absent test is not read", "// held by TestGhost\n", nil, nil, ""},
		{"two names, one exists", claim + ", held by TestA, held by TestB\n", map[string]bool{"TestA": true}, nil, "held-by-missing"},
		{"weak word beside an enforcement verb", "// every entry is enforced\n", nil, nil, "scoped-absolute"},
		{"weak word alone", "// every entry is a string\n", nil, nil, ""},
		{"counts", "// of which three are external and only two are slow\n", nil, nil, "count-units"},
		{"one count", "// three are external\n", nil, nil, ""},
		{"the same count twice", "// three are external, all three are slow\n", nil, nil, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := whole("a.go", c.src)
			f.tests, f.trailers = c.tests, c.trailers
			fs, err := analyze(f)
			if err != nil {
				t.Fatal(err)
			}
			if got := rules(fs); got != c.want {
				t.Fatalf("rules = %q, want %q: %v", got, c.want, fs)
			}
		})
	}
}

// A stray quote on an OLD line of the block does not mask the added claim on
// the lines after it, and the claim is reported on its own line.
func TestAStrayQuoteOnAnOldLineHidesNothing(t *testing.T) {
	f := whole("a.go", "// A 3.5\" disk.\n// This always fails the build.\n// See \"x\".\n")
	f.added["a.go"] = map[int]bool{2: true}
	fs, err := analyze(f)
	if err != nil || len(fs) != 1 || fs[0].line != 2 {
		t.Fatalf("want one finding on line 2, got %v %v", fs, err)
	}
}

// The lines the diff adds are the claims; the rest of the block is context.
func TestOnlyAddedLinesAreClaims(t *testing.T) {
	f := whole("a.go", "// always mind\n// fine\n")
	f.added["a.go"] = map[int]bool{2: true}
	fs, err := analyze(f)
	if err != nil || len(fs) != 0 {
		t.Fatalf("old line judged: %v %v", fs, err)
	}
	f.added["a.go"] = map[int]bool{1: true}
	if fs, _ = analyze(f); len(fs) != 1 || fs[0].line != 1 {
		t.Fatalf("added line not judged: %v", fs)
	}
}

func TestFilesWithoutAKindAreNotRead(t *testing.T) {
	f := whole("notes.txt", "<!-- never -->\n")
	f.errFile = errors.New("must not be read")
	if fs, err := analyze(f); err != nil || len(fs) != 0 {
		t.Fatalf("%v %v", fs, err)
	}
}

func TestAnalyzeErrors(t *testing.T) {
	boom := errors.New("boom")
	mk := func(edit func(*fake)) fake {
		f := whole("a.go", "// always\n")
		edit(&f)
		return f
	}
	cases := map[string]fake{
		"added":    mk(func(f *fake) { f.errAdded = boom }),
		"trailers": mk(func(f *fake) { f.errTrailers = boom }),
		"file":     mk(func(f *fake) { f.errFile = boom }),
		"test":     mk(func(f *fake) { f.files["a.go"] = "// always, held by TestX\n"; f.errTest = boom }),
	}
	for name, f := range cases {
		if _, err := analyze(f); !errors.Is(err, boom) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

// A _test.go file is the holder of what its comments say; a package count in it
// is still judged.
func TestTestFilesAreNotJudgedForClaims(t *testing.T) {
	fs, err := analyze(whole("a_test.go", "// this always fails\n// 214 packages\n"))
	if err != nil || rules(fs) != "dep-count" {
		t.Fatalf("%v %v", fs, err)
	}
}

// A test name looked up twice is asked of the source once.
func TestTestLookupIsCached(t *testing.T) {
	f := whole("a.go", "// always, held by TestX\n// impossible, held by TestX\n\n// always, held by TestX\n")
	f.tests["TestX"] = true
	n := 0
	c := &counting{fake: f, n: &n}
	if _, err := analyze(c); err != nil || n != 1 {
		t.Fatalf("lookups = %d, err = %v", n, err)
	}
}

type counting struct {
	fake
	n *int
}

func (c *counting) HasTest(name string) (bool, error) { *c.n++; return c.fake.HasTest(name) }

func TestClaimsOf(t *testing.T) {
	cases := []struct{ in, word, rule string }{
		{"It always defaults", "always", "absolute"},
		{"It never defaults", "", ""},
		{"It never defaults, guarded", "", ""},
		{"ALWAYS clean", "ALWAYS", "absolute"},
		{"this can't happen", "", ""},
		{"nobody can open it", "", ""},
		{"a gate nothing can keep green", "", ""},
		{"there was no way to say", "", ""},
		{"there is no way around it", "no way around", "absolute"},
		{"NO ESCAPE", "NO ESCAPE", "absolute"},
		{"a missing key fails the build", "fails the build", "absolute"},
		{"this is impossible", "impossible", "absolute"},
		{"made it impossible to tell", "impossible", "absolute"},
		{"the guard that always refuses", "always", "absolute"},
		{"has always spelled", "", ""},
		{"almost always", "", ""},
		{"not always its own field", "", ""},
		{"as commands always have", "", ""},
		{"always", "always", "absolute"},
		{"it has always, then always fails", "always", "absolute"},
		{"all inputs are enforced", "all", "scoped-absolute"},
		{"every then is enforced", "every", "scoped-absolute"},
		{"only then is enforced", "", ""},
		{"all of them", "", ""},
		{"an everyday word", "", ""},
		{"neverland", "", ""},
		// Real false positives of the 200-commit sweep, one per class.
		{"enforced, because \"all\" and \"only\" are everywhere in prose", "", ""},
		{"a `guarantee` word is a mention", "", ""},
		{"check in particular was unreachable by construction, since every", "", ""},
		// "that" was a hedge for these two; it is not one any more, because
		// "the guard that always refuses" is the commonest promise of a guard.
		{"reporter is a reporter that always reports.", "always", "absolute"},
		{"turns this program into one that always", "always", "absolute"},
		{"is unreachable by construction", "by construction", "absolute"},
	}
	for _, c := range cases {
		if w, r := claimsOf(c.in); w != c.word || r != c.rule {
			t.Errorf("claimsOf(%q) = %q, %q; want %q, %q", c.in, w, r, c.word, c.rule)
		}
	}
}

func TestCardinals(t *testing.T) {
	got := cardinals("Four lanes, of which Three are slow; only five remain; one is left")
	// "Four lanes" has no linking word and "one" is not counted.
	if strings.Join(got, ",") != "three,five" {
		t.Fatalf("cardinals = %v", got)
	}
}

func TestFindingString(t *testing.T) {
	s := finding{"a.go", 3, "absolute", "never", "it never fails"}.String()
	if s != `a.go:3: absolute: "never" in "it never fails"` {
		t.Fatal(s)
	}
}
