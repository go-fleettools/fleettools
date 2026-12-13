package main

import (
	"strings"
	"testing"
)

// Review of #584, finding 1: a quote that does not close on its line, or a
// literal that is not a string at all, hid a trailing comment from the C-family
// lexer. Finding 2: block comments nest in Rust, Swift and Kotlin.
func TestR4CFamilyLexerReadsTheCommentAfterEachLanguagesLiterals(t *testing.T) {
	for _, c := range []struct{ name, kind, src, want string }{
		{"js single-quoted string holding a double quote", "js", `a = 'x"y'; // c1` + "\n", "1:c1"},
		{"js regex holding a quote in a class", "js", `a = /["]/; // c2` + "\n", "1:c2"},
		{"js regex holding a quote, comment holding quotes", "js", "f(/\"/.test(a)) // c3 \"q\"\n", "1:c3 \"q\""},
		{"js division is not a regex", "js", "x = a / b; // c4 / d\n", "1:c4 / d"},
		{"js template literal spans lines", "js", "s = `a\n// b\n` // c5\n", "3:c5"},
		{"js string holding slashes", "js", `s = "a // b" // c6` + "\n", "1:c6"},
		{"js escaped quote in a single-quoted string", "js", `s = 'it\'s // b' // c6b` + "\n", "1:c6b"},
		{"rust raw string holding a quote", "rust", `let s = r#"a " b // not"#; // c7` + "\n", "1:c7"},
		{"rust raw string spans lines", "rust", "let s = r#\"a\n// b\n\"#; // c8\n", "3:c8"},
		{"rust byte raw string", "rust", `let s = br"a // b"; // c8b` + "\n", "1:c8b"},
		{"rust lifetimes are not characters", "rust", "fn f<'a>(x: &'a str) -> &'a str { x } // c9\n", "1:c9"},
		{"rust character holding a quote", "rust", `let c = '"'; // c10` + "\n", "1:c10"},
		{"rust multibyte character", "rust", "let c = 'é'; // c11\n", "1:c11"},
		{"go unclosed quote reads the comment", "c", "s := \"abc // d\n", "1:d"},
		{"go many unclosed escapes stay linear and read the comment", "c", strings.Repeat(`'\`, 50) + " // e\n", "1:e"},
		{"swift multi-line string", "swift", "let s = \"\"\"\nx // y\n\"\"\" // z\n", "3:z"},
		{"kotlin multi-line string", "kotlin", "val s = \"\"\"\nx // y\n\"\"\" // z\n", "3:z"},
		{"java text block", "java", "String s = \"\"\"\nx // y\n\"\"\"; // z\n", "3:z"},
		{"rust nests block comments", "rust", "/* a /* b */\nalways x */\ny\n", "1:a b|2:always x"},
		{"swift nests block comments", "swift", "/* a /* b */\nalways x */\ny\n", "1:a b|2:always x"},
		{"kotlin nests block comments", "kotlin", "/* a /* b */\nalways x */\ny\n", "1:a b|2:always x"},
		{"js does not nest block comments", "js", "/* a /* b */\nalways x */\ny\n", "1:a /* b"},
		{"go does not nest block comments", "c", "/* a /* b */\nalways x */\ny\n", "1:a /* b"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := texts(blocksOf(c.kind, []byte(c.src))); got != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}

// Review of #584, finding 3: two stray inch marks paired by count masked the
// claim between them, while the comment and the README said they could not.
func TestR4TwoStrayQuotesHideNoClaim(t *testing.T) {
	for _, c := range []struct{ text, want string }{
		{`a 3" board and a 4" board always refuses`, "always"},
		{`a 3" board, it always refuses, and a 4" board`, "always"},
		{"a ` tick, always, and a ` tock", "always"},
		{`the word "always" is mentioned`, ""},
		{"the word `always` is mentioned", ""},
		{`it says "` + strings.Repeat("x ", 40) + `always" here`, "always"},
		{"it says `" + strings.Repeat("x ", 40) + "always` here", "always"},
	} {
		if w, _ := claimsOf(c.text); !strings.EqualFold(w, c.want) {
			t.Errorf("%q: claim %q, want %q", c.text, w, c.want)
		}
	}
}

// Review of #584, finding 4: the help says what a mention is, so that no one
// reads a backticked claim word as a skip marker that was denied.
func TestR4HelpNamesTheMentionRule(t *testing.T) {
	var out strings.Builder
	cmd := RootCmd()
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"--help"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "within 60 bytes") {
		t.Errorf("the help does not state the mention rule:\n%s", out.String())
	}
}

// Review of #584, finding 6: a Python docstring is the way Python comments, and
// the JavaScript extensions .jsx and .cjs are read like .js.
func TestR4PythonDocstringsAreComments(t *testing.T) {
	for _, c := range []struct{ name, src, want string }{
		{"docstring", "def f():\n    \"\"\"This always refuses.\n\n    more\n    \"\"\"\n", "2:This always refuses.|3:|4:more|5:"},
		{"one-line docstring", "def f():\n    '''A note.'''\n    pass\n", "2:A note."},
		{"raw docstring", "r\"\"\"a\"\"\"\n", "1:a"},
		{"an assigned string is not one", "x = \"\"\"always\"\"\"\n", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := texts(blocksOf("py", []byte(c.src))); got != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}

// Review of #584, finding 6: the claim in a test file is held by the file, for
// every test file the holder search reads and not only _test.go; a fixture under
// testdata is no test file.
func TestR4EveryTestFileIsExemptFromClaims(t *testing.T) {
	r := newRepo(t)
	r.write("README.md", "x\n")
	base := r.commit("base")
	r.write("a.test.ts", "// This always fails.\n")
	r.write("test_a.py", "# This always fails.\n")
	r.write("a.spec.js", "// This always fails.\n")
	r.write("src/b.ts", "// This always fails.\n")
	r.write("a/testdata/c.test.ts", "// This always fails.\n")
	head := r.commit("c")
	fs, err := analyze(gitSource{r.dir, base, head})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range fs {
		got = append(got, f.file)
	}
	if want := "a/testdata/c.test.ts src/b.ts"; strings.Join(got, " ") != want {
		t.Errorf("refused files = %q, want %q", strings.Join(got, " "), want)
	}
}

// Review of #584, finding 7: a distinct holder name costs a git grep, so a push
// naming more than the bound is refused.
func TestR4TooManyHolderNamesIsRefused(t *testing.T) {
	var sb strings.Builder
	for i := 0; i <= maxHolderNames; i++ {
		sb.WriteString("// This always fails, held by TestN" + itoa(i) + ".\n\n")
	}
	src := fakeSource{file: sb.String()}
	if _, err := analyze(src); err == nil || !strings.Contains(err.Error(), "distinct holder names") {
		t.Fatalf("err = %v", err)
	}
}

type fakeSource struct{ file string }

func (f fakeSource) Added() (map[string]map[int]bool, error) {
	m := map[int]bool{}
	for i := 1; i <= 2*(maxHolderNames+1); i++ {
		m[i] = true
	}
	return map[string]map[int]bool{"a.go": m}, nil
}
func (f fakeSource) File(string) ([]byte, error)  { return []byte(f.file), nil }
func (f fakeSource) Trailers() ([]string, error)  { return nil, nil }
func (f fakeSource) HasTest(string) (bool, error) { return true, nil }
