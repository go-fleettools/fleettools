package main

import "testing"

// The cases below were found by review round 9: each hid a comment (or refused
// valid code) in a way the round-8 lexers did not see.
func TestR9LexerReadsWhatTheReviewerHid(t *testing.T) {
	for _, c := range []struct{ name, kind, src, want string }{
		// 1. An apostrophe in JSX text opens no string.
		{"jsx apostrophe, then a line comment", "js", "const m = <p>Don't panic</p>; // it's 214 packages\n", "1:it's 214 packages"},
		{"jsx apostrophe, then a block comment", "js", "const m = <p>Don't {/* it's 214 packages */}</p>;\n", "1:it's 214 packages"},
		{"a string after return is one", "js", "f = () => { return'a' } // c1\n", "1:c1"},
		{"a string after a space is one", "js", "x = 'a' // it's c2\n", "1:it's c2"},
		// 4. Keywords used as names.
		{"of as a variable divides", "js", "let of = 4; a = of / 2; // 214 packages\n", "1:214 packages"},
		{"new as a JSX attribute", "js", "const m = <Item new />; // 214 packages\n", "1:214 packages"},
		{"for-of over a regex still reads it", "js", "for (const x of /a'b/g.exec(s)) // c3\n", "1:c3"},
		{"for-of over a regex holding slashes", "js", "for (const x of /\\/\\//g) // c3\n", "1:c3"},
		{"an empty f-string in a field", "py", "x = f\"{f'' + ''}\" # c11\n", "1:c11"},
		{"a nested f-string reusing its quote", "py", "x = f\"{f'{'#'}'}\" # c12\n", "1:c12"},
		{"a raw string in a field is no f-string", "py", "x = f\"{r'{'}\" # c10\n", "1:c10"},
		{"nested f-string with the same quote", "py", "x = f\"{f'{'a'}'}\" # c9\n", "1:c9"},
		{"a name ending in for is no for header", "js", "let xfor = 1, of = 4; a = of / 2; // c5\n", "1:c5"},
		{"a name starting with for is no for header", "js", "let forx = 1, of = 4; a = of / 2; // c6\n", "1:c6"},
		// 5. A // comment that ends in a backslash continues.
		{"c line splice continues a comment", "cc", "int x; // note \\\n214 packages\nint y;\n", "1:note \\|2:214 packages"},
		{"go reads the line after a backslash as code", "c", "x := 1 // C:\\\n/* 214 packages */\n", "1:C:\\|2:214 packages"},
		{"ts non-null assertion then a division", "js", "const r = total! / count; // it's 214 packages\n", "1:it's 214 packages"},
		{"ts non-null assertion after a call", "js", "const r = f()! / count; // it's 214 packages\n", "1:it's 214 packages"},
		{"a negation then a regex is still one", "js", "ok = !/a'b/.test(s); // c13\n", "1:c13"},
		{"c line splice ends with the backslash", "cc", "int x; // note \\\n214 packages\nint y; // c4\n", "1:note \\|2:214 packages|3:c4"},
		// 6. Raw string prefixes.
		{"rust cr raw string", "rust", "let s = cr#\"a\"b\"#;\n// 214 packages\nlet t = \"x\";\n", "2:214 packages"},
		{"an identifier with an underscore before R is no raw string", "cc", "f(MY_R\"(\"); // 214 packages\nint z = g(\")\");\n", "1:214 packages"},
		// 2. PEP 701: the other quote inside {}.
		{"pep701 odd quote then a comment", "py", "x = f\"{'\"'}\" # 214 packages \"\n", "1:214 packages \""},
		{"python else adjoining a string", "py", "x = 1 if y else'a.' # 214 packages 'q'\n", "1:214 packages 'q'"},
		// 3. PEP 701: a replacement field over several lines.
		{"pep701 multiline field", "py", "x = f\"list: {\", \".join([\n    'a',  # 214 packages\n])}\"\n", "2:214 packages"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := texts(blocksOf(c.kind, []byte(c.src))); got != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}

// Valid code is not refused (findings 3 and 7).
func TestR9ValidCodeIsNotRefused(t *testing.T) {
	for _, c := range []struct{ file, src string }{
		{"a.py", "x = f\"list: {\", \".join([\n    'a',\n])}\"\n"},
		{"a.py", "x = 1 if y else'a.'\n"},
		{"a.py", "x = f\"{x:'>10}\" + f'{y!r:{w}}' + f\"{{literal}}\"\n"},
		{"a.py", "x = f'{f\"{a}\"}' # c\n"},
		{"a.py", "x = f\"{f'{'a'}'}\"\n"},
		{"a.rs", "let s = cr#\"a\"b\"#;\n"},
		{"a.tsx", "const m = <p>Don't panic</p>;\n"},
	} {
		if _, err := analyze(whole(c.file, c.src)); err != nil {
			t.Errorf("%s %q: valid code was refused: %v", c.file, c.src, err)
		}
	}
}

// An f-string field that is not understood is a refusal and never a silent
// pass (finding 2).
func TestR9AnFStringNotUnderstoodIsRefused(t *testing.T) {
	for _, src := range []string{
		"x = f\"{'\n",               // a field string that does not close on its line
		"x = f\"{a\n y = 1\n",       // a field that never closes
		"x = f\"abc\n",              // text that does not close
		"x = f\"{'''a'''}\" # c\n",  // a triple-quoted string in a field
		"x = f\"{f'''a'''}\" # c\n", // a triple-quoted f-string in a field
	} {
		if _, err := analyze(whole("a.py", src)); err == nil {
			t.Errorf("%q: not refused", src)
		}
	}
}

// A candidate under testdata holds nothing and is not even read.
func TestR9ACandidateUnderTestdataIsNotRead(t *testing.T) {
	read := func(string) ([]byte, error) { t.Error("a file under testdata was read"); return nil, nil }
	ok, err := declaredInAny([]byte("H:a/testdata/x_test.go\x00"), "H:", read, nil, "TestX")
	if ok || err != nil {
		t.Fatalf("got %v, %v", ok, err)
	}
}

func TestR9ContinuationAndRawOpenEdges(t *testing.T) {
	for _, c := range []struct {
		s    string
		want bool
	}{{`a\\`, false}, {`a\\\`, true}, {`a\b`, false}, {`a\`, true}, {``, false}} {
		if got := contEnd(c.s); got != c.want {
			t.Errorf("contEnd(%q) = %v", c.s, got)
		}
	}
	for _, l := range []string{`s = R"a b(x)a b"`, `s = R"abc`, `s = R"a)b(`, `s = R"0123456789abcdefgh(`} {
		if d, _, ok := cxxRawOpen(l, indexQuote(l)); ok {
			t.Errorf("%q opened a raw string with delimiter %q", l, d)
		}
	}
}

func indexQuote(l string) int {
	for i := 0; i < len(l); i++ {
		if l[i] == '"' {
			return i
		}
	}
	return -1
}

// A line continued inside an f-string text, a blank line in a block comment and
// a quote that follows a failed scan on its line.
func TestR9LineStatesCarryOver(t *testing.T) {
	for _, c := range []struct{ name, kind, src, want string }{
		{"f-string text continued by a backslash", "py", "x = f\"a \\\nb # no\" # yes\n", "2:yes"},
		{"blank line in a block comment", "hcl", "/* a\n\n b */\n", "1:a|2:|3:b"},
		{"escaped quote after an unclosed one", "c", "x = \"a\\\" // c8\n", "1:c8"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := texts(blocksOf(c.kind, []byte(c.src))); got != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}
