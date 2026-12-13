package main

import (
	"strings"
	"testing"
)

// Review round 10 probes: want is "refuse" (a claim must be found) or "clean".
func TestR10Probes(t *testing.T) {
	const claim = "this guard always refuses, no escape"
	for _, c := range []struct{ name, file, src, want string }{
		{"go splice then block comment", "a.go", "package a\n\n// see C:\\\n/*\n" + claim + "\n*/\nvar x = 1\n", "refuse"},
		{"go splice then claim-free code word", "a.go", "package a\n\n// see C:\\\nvar always = 1\n", "clean"},
		{"go raw then splice comment", "a.go", "package a\n\nvar s = `x` // C:\\\n// " + claim + "\n", "refuse"},
		{"c splice reads the next line as comment", "a.c", "int x; // C:\\\n" + claim + "\n", "refuse"},
		{"ts non-null then division", "a.ts", "const r = total! / count; // " + claim + "\n", "refuse"},
		{"ts non-null after a paren then division", "a.ts", "const r = f()! / count; // " + claim + "\n", "refuse"},
		{"ts non-null after a bracket then division", "a.ts", "const r = a[0]! / count; // " + claim + "\n", "refuse"},
	} {
		t.Run(c.name, func(t *testing.T) {
			fs, err := analyze(whole(c.file, c.src))
			got := "clean"
			if err != nil {
				got = "unread: " + err.Error()
			} else if len(fs) > 0 {
				got = "refuse"
			}
			if got != c.want {
				t.Errorf("got %s, want %s", got, c.want)
			}
		})
	}
}

// The look-back of an of before a slash scans the line once, whatever the
// number of of keywords it holds (round 10, finding 1: it was quadratic).
func TestR10OfLookBackScansALineOnce(t *testing.T) {
	src := "x = " + strings.Repeat("a of /b/ ", 120000) + "\n"
	if len(src) < 1<<20 {
		t.Fatalf("the input is %d bytes, want at least 1 MiB", len(src))
	}
	forScans = 0
	blocksOf("js", []byte(src))
	if forScans != 1 {
		t.Fatalf("the line was scanned for for %d times, want 1", forScans)
	}
	// A for header on the line is still found, once.
	forScans = 0
	got := texts(blocksOf("js", []byte("for (const x of /a'b/g.exec(s)) // c1\nfor (const y of /c'd/g.exec(s)) // c2\n")))
	if got != "1:c1|2:c2" || forScans != 2 {
		t.Fatalf("got %q after %d scans", got, forScans)
	}
}

func TestR10IndexWord(t *testing.T) {
	for _, c := range []struct {
		s    string
		want int
	}{{"for", 0}, {"xfor for", 5}, {"forx for", 5}, {"forfor", -1}, {"a.for", 2}, {"", -1}, {"fo", -1}} {
		if got := indexWord(c.s, "for"); got != c.want {
			t.Errorf("indexWord(%q) = %d, want %d", c.s, got, c.want)
		}
	}
}
