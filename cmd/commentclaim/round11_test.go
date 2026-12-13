package main

import (
	"runtime"
	"runtime/debug"
	"strings"
	"testing"
)

// verdict is "refuse" when analyze finds a claim, "clean" when it finds none.
func verdict(t *testing.T, file, src string) string {
	t.Helper()
	fs, err := analyze(whole(file, src))
	if err != nil {
		return "unread: " + err.Error()
	}
	if len(fs) > 0 {
		return "refuse"
	}
	return "clean"
}

// Review round 11 probes.
func TestR11Probes(t *testing.T) {
	const claim = "this guard always refuses, no escape"
	for _, c := range []struct{ name, file, src, want string }{
		// Finding 2: C has no backtick string.
		{"c backtick in #error then block comment", "a.c", "#error don`t\n/* " + claim + " */\nint x;\n", "refuse"},
		{"c++ backtick in a comment then block comment", "a.cc", "int x; // a ` b\n/* " + claim + " */\n", "refuse"},
		{"go raw string still spans lines", "a.go", "package a\n\nvar s = `\n// " + claim + "\n`\n", "clean"},
		// Finding 3: a quote after a word is not a string opener in YAML and shell.
		// Shell has no inch mark: a " always opens a string (POSIX 2.2 Quoting).
		{"shell concat then quote in a comment", "a.sh", "echo a\"x \" # " + claim + " \"y\"\n", "refuse"},
		{"shell concat with an expansion", "a.sh", "tag=v\"${VER}\" # " + claim + " \"pinned\"\n", "refuse"},
		{"yaml plain scalar quote then quote in a comment", "a.yml", "k: a\"x \" # " + claim + " \"y\"\n", "refuse"},
		{"hcl concat then quote in a comment", "a.tf", "x = a\"b \" // " + claim + " \"y\"\n", "refuse"},
		{"yaml quoted scalar still hides a hash", "a.yml", "k: \"a # " + claim + "\"\n", "clean"},
		{"yaml list quoted scalar still hides a hash", "a.yml", "- \"a # " + claim + "\"\n", "clean"},
		{"ts if header then regex", "a.ts", "if (ok) /[']/.test(s); // " + claim + " 'x'\n", "refuse"},
		{"ts for-of name division after an earlier for", "a.ts", "for (const x of y) {} a = of / 2; // " + claim + "\n", "refuse"},
		{"ts for await of regex", "a.ts", "for await (const x of /a'b/g.exec(s)) // " + claim + "\n", "refuse"},
		{"ts paren division still divides", "a.ts", "a = (b) / 2; // " + claim + "\n", "refuse"},
		{"yaml inch mark", "a.yml", "size: 3\" board # " + claim + " \"x\"\n", "refuse"},
		{"shell string after an equals sign still hides a hash", "a.sh", "x=\"a # " + claim + "\"\n", "clean"},
		// Finding 4: a run of ! is still a non-null assertion.
		{"ts double non-null division", "a.ts", "const r = a!! / b; // " + claim + "\n", "refuse"},
		{"ts bang then regex", "a.ts", "const r = !!/a'b/.test(s); // " + claim + "\n", "refuse"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := verdict(t, c.file, c.src); got != c.want {
				t.Errorf("got %s, want %s", got, c.want)
			}
		})
	}
}

// The test for a docstring looks at the start of a line once per line, however
// many triple quotes the line holds (round 11, finding 1: it was quadratic).
func TestR11DocstringLookBackScansALineOnce(t *testing.T) {
	src := "x = " + strings.Repeat(`"""a""" `, 150000) + "\n"
	if len(src) < 1<<20 {
		t.Fatalf("the input is %d bytes, want at least 1 MiB", len(src))
	}
	leadScans = 0
	blocksOf("py", []byte(src))
	if leadScans != 1 {
		t.Fatalf("the line start was scanned %d times, want 1", leadScans)
	}
	// Many lines: one scan each.
	leadScans = 0
	blocksOf("py", []byte(strings.Repeat("\"\"\"a\"\"\" \"\"\"b\"\"\"\n", 1000)))
	if leadScans != 1000 {
		t.Fatalf("1000 lines were scanned %d times, want 1000", leadScans)
	}
}

func TestR11DocstringStartsItsLine(t *testing.T) {
	for _, c := range []struct{ src, want string }{
		{"  rb\"\"\"hello\"\"\"\n", "1:hello"},
		{"\"\"\"hello\"\"\"\n", "1:hello"},
		{"x = \"\"\"hello\"\"\"\n", ""},
		{"rbx\"\"\"hello\"\"\"\n", ""},
		{"\t\t\"\"\"hello\"\"\" \"\"\"two\"\"\"\n", "1:hello"},
	} {
		if got := texts(blocksOf("py", []byte(c.src))); got != c.want {
			t.Errorf("%q: got %q, want %q", c.src, got, c.want)
		}
	}
	if got, want := leadEnd("  rb\"\"\""), 4; got != want {
		t.Errorf("leadEnd = %d, want %d", got, want)
	}
}

// A file of 16 MiB of empty block comments, the largest the reader takes, is read
// to a bounded result: one block, and allocation within a multiple of the input.
func TestR11SegmentBomb(t *testing.T) {
	// 256 MiB, not 512: the segments (96 MiB) grow by doubling and leave their old
	// arrays as garbage; with the collector held off until 512 MiB the process
	// reached the 2048 MiB address-space cap of CI (run 49118878056, "out of
	// memory: cannot allocate 100663296-byte block, 284786688 in use"). The live
	// data is about 200 MiB, so 256 forces the collection and holds the bound.
	old := debug.SetMemoryLimit(256 << 20)
	defer debug.SetMemoryLimit(old)
	src := []byte(strings.Repeat("/**/", maxFile/4) + "\n")
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	bs := blocksOf("js", src)
	runtime.ReadMemStats(&after)
	if len(bs) != 1 {
		t.Fatalf("got %d blocks, want 1", len(bs))
	}
	if got, bound := after.TotalAlloc-before.TotalAlloc, uint64(48*len(src)); got > bound {
		t.Fatalf("allocated %d bytes for %d bytes of input, bound %d", got, len(src), bound)
	}
}
