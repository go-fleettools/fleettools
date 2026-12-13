package main

// Tests that pin the fixes for the security findings of #564, beyond the
// reviewer's own tests in review564_sec_test.go: boundaries and error paths.

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSec564ParseLineNameCharacters(t *testing.T) {
	tail := " @1 ms, 1 ms clock, 1 bytes, 1 allocs"
	for name, pkg := range map[string]string{
		"escape":       "a\x1b[2Kb",
		"bell":         "a\x07",
		"del":          "a\x7f",
		"invalid utf8": "a\xffb",
		"c1 control":   "a\u0085b",
	} {
		if _, _, err := parseLine("init " + pkg + tail); err == nil {
			t.Errorf("%s: a package name %q was accepted", name, pkg)
		}
	}
	in, ok, err := parseLine("init example.com/例/x" + tail)
	if err != nil || !ok || in.Pkg != "example.com/例/x" {
		t.Errorf("a printable non-ASCII name: %+v %v %v", in, ok, err)
	}
}

func TestSec564StderrByteBoundWithCRLF(t *testing.T) {
	// 21 bytes + CR LF per line: counted as 22 by line, read as 23.
	crlf := strings.Repeat(strings.Repeat("x", 21)+"\r\n", 190000)
	if len(crlf) <= maxStderr {
		t.Fatalf("the input is %d bytes, not over %d", len(crlf), maxStderr)
	}
	if _, err := parseStderr(strings.NewReader(fooLine + "\n" + crlf)); err == nil || !strings.Contains(err.Error(), "bytes of stderr") {
		t.Errorf("CRLF stream over the bound: %v", err)
	}
}

func TestSec564StderrByteBoundEdge(t *testing.T) {
	head := fooLine + "\n"
	pad := func(total int) string {
		var b strings.Builder
		b.WriteString(head)
		for rest := total - len(head); rest > 0; {
			n := min(rest, 1001)
			b.WriteString(strings.Repeat("x", n-1) + "\n")
			rest -= n
		}
		return b.String()
	}
	if s := pad(maxStderr); len(s) != maxStderr {
		t.Fatalf("built %d bytes", len(s))
	} else if in, err := parseStderr(strings.NewReader(s)); err != nil || len(in) != 1 {
		t.Errorf("exactly %d bytes: %v %v", maxStderr, in, err)
	}
	if _, err := parseStderr(strings.NewReader(pad(maxStderr) + "\n")); err == nil {
		t.Errorf("%d bytes accepted", maxStderr+1)
	}
}

func TestSec564BaselineMalformedJSONShapes(t *testing.T) {
	d := t.TempDir()
	for name, body := range map[string]string{
		"bad key":          `{1:2}`,
		"truncated":        `{"total_allocs":`,
		"nested truncated": `{"packages":{`,
		"nested duplicate": `{"total_allocs":1,"packages":{"a":1,"a":2}}`,
		"array value":      `{"total_allocs":1,"packages":{"a":[1,{"b":1}]}}`,
	} {
		p := filepath.Join(d, strings.ReplaceAll(name, " ", "-"))
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := readBaseline(p); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	ok := filepath.Join(d, "ok")
	if err := os.WriteFile(ok, []byte(`{"total_allocs":1,"packages":{"a":1,"b":2}}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if b, err := readBaseline(ok); err != nil || b.TotalAllocs != 1 || len(b.Packages) != 2 {
		t.Errorf("a valid baseline: %+v %v", b, err)
	}
}

// noDuplicateKeys must itself refuse malformed input, not leave it to the
// decoder that runs after it.
func TestSec564NoDuplicateKeysReadsSyntax(t *testing.T) {
	for _, bad := range []string{``, `{`, `{"a":`, `{"a":{`, `{1:2}`, `{"a":[1,`, `[`} {
		// A real decoder repeats its syntax error for ever, so a walk that
		// ignores it never ends. The budget turns that into an assertion.
		b := &budget{dec: json.NewDecoder(strings.NewReader(bad)), left: 1000}
		if _, _, err := walkKeys(b); err == nil || errors.Is(err, errBudget) {
			t.Errorf("%q: the decoder's error was not returned: %v", bad, err)
		}
	}
	for _, good := range []string{`{}`, `{"a":1,"b":{"a":2},"c":[{"a":1},{"a":2}]}`, `7`, `"s"`} {
		if err := noDuplicateKeys([]byte(good)); err != nil {
			t.Errorf("%q: %v", good, err)
		}
	}
	if err := noDuplicateKeys([]byte(`{"":1,"":2}`)); err == nil {
		t.Errorf("a repeated empty key: no error")
	}
	if err := noDuplicateKeys([]byte(`{"a":[{"k":1,"k":2}]}`)); err == nil || !strings.Contains(err.Error(), `"k"`) {
		t.Errorf("a duplicate inside an array: %v", err)
	}
}

func TestSec564BaselineDirectoryIsNotRegular(t *testing.T) {
	if _, err := readBaseline(t.TempDir()); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("a directory: %v", err)
	}
}

func TestSec564WriteBaselineReplacesALinkAtomically(t *testing.T) {
	skipWindows(t)
	d := t.TempDir()
	victim := filepath.Join(d, "victim")
	if err := os.WriteFile(victim, []byte("precious\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(d, "b.json")
	if err := os.Symlink(victim, link); err != nil {
		t.Fatal(err)
	}
	if err := writeBaseline(link, baseline{TotalAllocs: 7, Packages: map[string]uint64{"a": 7}}); err != nil {
		t.Fatal(err)
	}
	st, err := os.Lstat(link)
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0o600 != 0o600 { // the umask decides the rest
		t.Errorf("the path after the write: %v %v", st, err)
	}
	if b, err := readBaseline(link); err != nil || b.TotalAllocs != 7 {
		t.Errorf("read back: %+v %v", b, err)
	}
	ents, _ := os.ReadDir(d)
	if len(ents) != 2 {
		t.Errorf("a temp file was left behind: %v", ents)
	}
}

func TestSec564WriteBaselineFailuresLeaveNothing(t *testing.T) {
	d := t.TempDir()
	if err := writeBaseline(filepath.Join(d, "no-such-dir", "b.json"), baseline{}); err == nil {
		t.Error("a missing directory was accepted")
	}
	target := filepath.Join(d, "dir")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeBaseline(target, baseline{}); err == nil {
		t.Error("a directory was replaced by a file")
	}
	ents, _ := os.ReadDir(d)
	if len(ents) != 1 {
		t.Errorf("a temp file was left behind: %v", ents)
	}
}
