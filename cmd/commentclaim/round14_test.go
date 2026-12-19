package main

import (
	"os"
	"os/exec"
	"runtime"
	"runtime/debug"
	"strconv"
	"testing"
)

// Review round 14 probes: each row is red at f226e87 and green after.
func TestR14Probes(t *testing.T) {
	const claim = "this guard always refuses, no escape"
	for _, c := range []struct{ name, file, src, want string }{
		// Finding 1: in make a quote protects no #.
		{"mk apostrophe in value", "a.mk", "DESC = Alice's tool # " + claim + ", it doesn't fail open\n", "refuse"},
		{"Makefile apostrophe in value", "Makefile", "DESC = Alice's tool # " + claim + ", it doesn't fail open\n", "refuse"},
		{"Justfile apostrophe in value", "Justfile", "DESC = Alice's tool # " + claim + ", it doesn't fail open\n", "refuse"},
		{"sh apostrophe opens a string", "a.sh", "echo Alice's tool # " + claim + ", it doesn't fail open\n", "clean"},
		{"rb apostrophe after word", "a.rb", "x = y # " + claim + ", it doesn't\n", "refuse"},
		{"toml plain", "a.toml", "k = 'a' # " + claim + " 'x'\n", "refuse"},
		// Finding 3: no quote opens in the text of a block scalar.
		{"yaml block colon-space quote", "a.yml", "run: |\n  read -p \"Name: \" n # " + claim + " \"x\"\n", "refuse"},
		{"yaml block printf apostrophe", "a.yml", "run: |\n  printf 'k: '\"$v\" # " + claim + ", it doesn't fail open\n", "refuse"},
		{"yaml block quoted hash is text", "a.yml", "run: |\n  echo \"a # " + claim + "\"\n", "refuse"},
		// Finding 5: the indentation of a block scalar is its key's.
		{"yaml list run block sibling key quoted hash", "a.yml", "- run: |\n    echo\n  shell: \"bash # " + claim + "\"\n", "clean"},
		{"yaml list run block content", "a.yml", "- run: |\n    echo \"x\" # " + claim + "\n", "refuse"},
		{"yaml list entry is the block", "a.yml", "- |\n  echo \"x\" # " + claim + "\n", "refuse"},
		{"yaml nested list entries", "a.yml", "- - run: >\n      echo\n    k: \"a # " + claim + "\"\n", "clean"},
		// Finding 4: a property named if, past blanks, a private name, or a dot at
		// the end of the line before.
		{"ts property with blank after dot", "a.ts", "const r = o. if(a) / 2; // " + claim + " 'x'\n", "refuse"},
		{"ts property with blank before dot", "a.ts", "const r = o .if(a) / 2; // " + claim + " 'x'\n", "refuse"},
		{"ts private method named if", "a.ts", "const r = this.#if(a) / 2; // " + claim + " 'x'\n", "refuse"},
		{"ts dot on previous line", "a.ts", "const r = o.\n  if(a) / 2; // " + claim + " 'x'\n", "refuse"},
		{"ts dot on previous line then a comment line", "a.ts", "const r = o.\n// c\n  if(a) / 2; // " + claim + " 'x'\n", "refuse"},
		{"ts real if after dot-ending number", "a.ts", "x = 1.\nif (a) /re'/.test(s); // " + claim + "\n", "refuse"},
		{"ts real if after a number and a dot", "a.ts", "x = 1 .\nif (a) /re'/.test(s); // " + claim + "\n", "refuse"},
		{"ts if header still a header", "a.ts", "if (a) /re'/.test(s); // " + claim + "\n", "refuse"},
		{"ts dot in a template does not carry", "a.ts", "x = `a.\nb`;\nif (a) /re'/.test(s); // " + claim + "\n", "refuse"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := verdict(t, c.file, c.src); got != c.want {
				t.Errorf("got %s, want %s", got, c.want)
			}
		})
	}
}

func TestR14Helpers(t *testing.T) {
	for _, c := range []struct {
		l    string
		want int
	}{
		{"run: |", 0},
		{"  run: |", 2},
		{"- run: |", 2},
		{"  - run: >-", 4},
		{"- |", 0},
		{"  - - |", 4},
		{"|", 0},
		{"-\trun: |", 2},
	} {
		if got := nodeIndent(c.l); got != c.want {
			t.Errorf("nodeIndent(%q) = %d, want %d", c.l, got, c.want)
		}
	}
	for _, c := range []struct {
		l    string
		want bool
	}{
		{"o.", true}, {"o. ", true}, {"1.", false}, {"x1.", true}, {"1.5.", false},
		{"o", false}, {"", false}, {"a?.", true}, {"(a).", true},
	} {
		if got := endsInMemberDot(c.l); got != c.want {
			t.Errorf("endsInMemberDot(%q) = %v, want %v", c.l, got, c.want)
		}
	}
	for _, c := range []struct {
		l       string
		s       int
		prevDot bool
		want    bool
	}{
		{"if", 0, true, true},
		{"if", 0, false, false},
		{"  if", 2, true, true},
		{"o.if", 2, false, true},
		{"o. if", 3, false, true},
		{"o .if", 3, false, true},
		{"o.#if", 3, false, true},
		{"1.if", 2, false, false},
		{"o if", 2, false, false},
	} {
		if got := afterMemberDot(c.l, c.s, c.prevDot); got != c.want {
			t.Errorf("afterMemberDot(%q, %d, %v) = %v, want %v", c.l, c.s, c.prevDot, got, c.want)
		}
	}
	for file, want := range map[string]string{"a.mk": "make", "Makefile": "make", "sub/Justfile": "make", "Dockerfile": "hash", "a.sh": "hash"} {
		if got := kindOf(file); got != want {
			t.Errorf("kindOf(%q) = %q, want %q", file, got, want)
		}
	}
}

// sameLine reuses the array it is given and joins each run of a line once.
func TestR14SameLineKeepsTheOrderInPlace(t *testing.T) {
	in := []segment{{1, "a"}, {1, "b"}, {2, "c"}, {3, "d"}, {3, "e"}, {3, "f"}, {5, "g"}}
	got := sameLine(in)
	want := []segment{{1, "a b"}, {2, "c"}, {3, "d e f"}, {5, "g"}}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for k := range want {
		if got[k] != want[k] {
			t.Errorf("segment %d: got %v, want %v", k, got[k], want[k])
		}
	}
	if &got[0] != &in[0] {
		t.Error("sameLine copied the segments")
	}
	bs := blocksOf("js", []byte("//a\n//b\n\n//c\n"))
	if len(bs) != 2 || len(bs[0].segs) != 2 || len(bs[1].segs) != 1 {
		t.Fatalf("blocks = %v", bs)
	}
	// A block is a window: appending to it must not write into its neighbour.
	bs[0].segs = append(bs[0].segs, segment{9, "x"})
	if bs[1].segs[0].text != "c" {
		t.Errorf("appending to a block overwrote the next one: %v", bs[1].segs)
	}
}

// Every shape that makes millions of segments is read to one block and to
// allocation within a multiple of the input, whatever the shape: the CI step that
// runs this under an address-space cap (R11_AS_MB) is what holds the bound.
func TestR11SegmentBombShapes(t *testing.T) {
	// One input is one process's whole life: shapes run in a child each, so the
	// address space one leaves behind does not count against the next.
	only := os.Getenv("R14_SHAPE")
	old := debug.SetMemoryLimit(256 << 20)
	defer debug.SetMemoryLimit(old)
	for k, c := range []struct {
		name, kind string
		unit       string
		n          int
		tail       string
	}{
		{"one-char comments one line", "js", "/*a*/", maxFile / 5, "\n"},
		{"one-char comments per line", "js", "/*a*/\n", maxFile / 6, ""},
		{"line comments", "js", "//a\n", maxFile / 4, ""},
		{"yaml hash per line", "yaml", "#a\n", maxFile / 3, ""},
		{"empty then word alternating", "js", "/**/x/*a*/", maxFile / 10, "\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if only == "" {
				cmd := exec.Command(os.Args[0], "-test.run", "^TestR11SegmentBombShapes$", "-test.v")
				cmd.Env = append(os.Environ(), "R14_SHAPE="+strconv.Itoa(k))
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("shape %d: %v\n%s", k, err, out)
				}
				return
			}
			if only != strconv.Itoa(k) {
				return
			}
			src := make([]byte, 0, c.n*len(c.unit)+len(c.tail))
			for range c.n {
				src = append(src, c.unit...)
			}
			src = append(src, c.tail...)
			var before, after runtime.MemStats
			debug.FreeOSMemory() // a collection, then the free pages handed back
			runtime.ReadMemStats(&before)
			bs := blocksOf(c.kind, src)
			runtime.ReadMemStats(&after)
			if len(bs) != 1 {
				t.Fatalf("got %d blocks, want 1", len(bs))
			}
			// The bound is what the process took from the system, half of the 2 GiB
			// address space of CI: a one-segment-per-line input holds 24 bytes of
			// segment for each 3 bytes of source, and the slice grows by a quarter,
			// so what is allocated in all is a poor measure of what is held.
			got := after.TotalAlloc - before.TotalAlloc
			t.Logf("%s: TotalAlloc %d MiB, Sys %d MiB, for %d MiB", c.name, got>>20, after.Sys>>20, len(src)>>20)
			if after.Sys > 1<<30 {
				t.Fatalf("the process took %d MiB from the system for %d MiB of input", after.Sys>>20, len(src)>>20)
			}
		})
	}
}
