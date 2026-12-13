//go:build !windows

package main

// Witnesses of the review of 801732d, round 8 of #564.

import (
	"path/filepath"
	"strings"
	"testing"
)

// The runtime writes a record in six writes and another goroutine's write can
// land between two of them: every split leaves a line with the marker and no
// complete record. It is refused, never dropped.
func TestR8InterleavedRecordIsRefused(t *testing.T) {
	for _, in := range []string{
		"init foo @1 ms, 0.500 ms clock, x\n100 bytes, 9999 allocs\n",
		"init foo @1 ms, 0.500 ms clock, 100x\n bytes, 9999 allocs\n",
		"init foo @1 ms, 0.500 ms clock, 100 bytes, x\n9999 allocs\n",
		"init foo @1 ms, 0.500 ms clock, 100 bytes, 9999x\n allocs\n",
		"init foo @1 ms, 0.500 ms clock, 100 bytes, 9999 allocsx\n\n",
	} {
		got, err := parseStderr(strings.NewReader(in + barLine + "\n"))
		if err != nil {
			continue
		}
		found := false
		for _, g := range got {
			found = found || g.Pkg == "foo"
		}
		if !found {
			t.Errorf("%q: foo silently dropped, rows %v", in, got)
		}
	}
	if _, err := parseStderr(strings.NewReader("init foo @1 ms, 0.500 ms clock, 100 bytes, 9999 allocsx\n")); err == nil {
		t.Errorf("a marker without the ending was accepted")
	}
}

// The ending is its own refusal, with its own words: a marker line without it
// is half a record, whether or not it opens with "init ".
func TestR8MarkerWithoutEndingNamesTheCause(t *testing.T) {
	for _, line := range []string{
		"init foo @1 ms, 0.500 ms clock, 100 bytes, 9999 allocsx",
		"init foo @1 ms, 0.500 ms clock, 100 bytes, 9999",
		"log init foo @1 ms, 0.500 ms clock, 100 bytes, 9999",
	} {
		_, ok, err := parseLine(line)
		if ok || err == nil || !strings.Contains(err.Error(), "without a complete record") {
			t.Errorf("%q: ok %v err %v", line, ok, err)
		}
	}
}

func TestR8InterleavedRecordFailsCheck(t *testing.T) {
	base := filepath.Join(t.TempDir(), "b.json")
	if err := writeBaseline(base, baseline{TotalAllocs: 13, Packages: map[string]uint64{"foo": 3, "bar": 10}}); err != nil {
		t.Fatal(err)
	}
	bin := script(t, lines("init foo @1 ms, 0.500 ms clock, 100 bytes, 9999 allocsx", "", barLine))
	if code, out, e := run(t, "check", "--baseline", base, bin); code == 0 {
		t.Errorf("rise 3 -> 9999 passed: exit 0\n%s%s", out, e)
	}
}

// The glued-line search is linear: the record is located from the last marker,
// one candidate, not once per "init " of the line.
func TestR8GluedSearchIsLinear(t *testing.T) {
	rec := "init foo @1 ms, 0.500 ms clock, 100 bytes, 3 allocs"
	line := "x" + strings.Repeat("init ", (maxLine-1-len(rec))/len("init ")) + rec
	if len(line) > maxLine {
		t.Fatalf("line %d > %d", len(line), maxLine)
	}
	if in, ok, err := parseLine(line); err != nil || !ok || in.Pkg != "foo" || in.Allocs != 3 {
		t.Fatalf("got %+v ok=%v err=%v", in, ok, err)
	}
	if n := testing.AllocsPerRun(5, func() { parseLine(line) }); n > 8 {
		t.Errorf("%v allocations for one glued line of %d bytes, want a constant", n, len(line))
	}
	// A record whose package ends in "init" is still found.
	if in, ok, err := parseLine("zz init foo/init @1 ms, 0.5 ms clock, 1 bytes, 2 allocs"); err != nil || !ok || in.Pkg != "foo/init" {
		t.Errorf("pkg ending in init: %+v ok=%v err=%v", in, ok, err)
	}
}

func TestR8GluedStartRefusals(t *testing.T) {
	for _, line := range []string{
		"0.5 ms clock, 1 bytes, 2 allocs",                 // fewer than four spaces before the marker
		"junk foo @1 ms, 0.5 ms clock, 1 bytes, 2 allocs", // no "init " before the package
		"a b c d e ms clock, 1 bytes, 2 allocs",           // four spaces, no "init "
	} {
		if _, ok, err := parseLine(line); ok || err == nil {
			t.Errorf("%q: ok=%v err=%v, want an error", line, ok, err)
		}
	}
}
