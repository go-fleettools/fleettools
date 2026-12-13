//go:build !windows

package main

// Witnesses of the security review, round 8 of #564: a trace line torn by
// another write, a stream that costs a quadratic search, bytes of the child
// or of a baseline reaching the output raw.

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode"
)

// The runtime prints one trace line with SEVERAL writes (runtime/proc.go
// doInit1: six print calls, one write per operand). These are the pieces.
var r8Pieces = []string{"init ", "foo", " @", "1", " ms, ", "0.500", " ms clock, ", "100", " bytes, ", "9999", " allocs"}

// A write of another goroutine that lands between two of those writes tears
// the line. Whatever the tear, foo must be read or the stream refused.
func TestR8TornTraceLine(t *testing.T) {
	for _, ins := range []string{"log: ready\n", "x"} {
		for k := 1; k <= len(r8Pieces); k++ {
			in := strings.Join(r8Pieces[:k], "") + ins + strings.Join(r8Pieces[k:], "") + "\n" + barLine + "\n"
			got, err := parseStderr(strings.NewReader(in))
			if err != nil {
				continue // refused: fail closed
			}
			found := false
			for _, g := range got {
				if g.Pkg == "foo" && g.Allocs == 9999 {
					found = true
				}
				// A byte glued to the package name reads as another
				// package: one parse cannot tell, the rounds can (see
				// TestR8TornNameDiffersBetweenRounds).
				if ins == "x" && (g.Pkg == "xfoo" || g.Pkg == "foox") && g.Allocs == 9999 {
					found = true
				}
			}
			if !found {
				t.Errorf("insert %q after piece %d (%q): foo dropped without an error, rows %v", ins, k, r8Pieces[k-1], got)
			}
		}
	}
}

// A package read under another name in one round is a package present in some
// rounds and not in all: check refuses, it never takes a minimum over a hole.
func TestR8TornNameDiffersBetweenRounds(t *testing.T) {
	base := filepath.Join(t.TempDir(), "b.json")
	if err := writeBaseline(base, baseline{TotalAllocs: 13, Packages: map[string]uint64{"foo": 3, "bar": 10}}); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(t.TempDir(), "n")
	bin := script(t, `if [ -e "`+state+`" ]; then echo 'init xfoo @1 ms, 0.500 ms clock, 100 bytes, 9999 allocs' >&2; else : > "`+state+`"; echo 'init foo @1 ms, 0.500 ms clock, 100 bytes, 3 allocs' >&2; fi
`+lines(barLine))
	code, out, e := run(t, "check", "--baseline", base, "--rounds", "3", bin)
	if code != 2 || !strings.Contains(out+e, "rounds") {
		t.Errorf("exit %d, want 2 with a refusal naming the rounds\n%s%s", code, out, e)
	}
}

func TestR8TornTraceLineGatedByCheck(t *testing.T) {
	base := filepath.Join(t.TempDir(), "b.json")
	if err := writeBaseline(base, baseline{TotalAllocs: 13, Packages: map[string]uint64{"foo": 3, "bar": 10}}); err != nil {
		t.Fatal(err)
	}
	control := script(t, lines("init foo @1 ms, 0.500 ms clock, 100 bytes, 9999 allocs", barLine))
	if code, out, e := run(t, "check", "--baseline", base, control); code != 1 {
		t.Fatalf("control: exit %d, want 1\n%s%s", code, out, e)
	}
	bin := script(t, "printf 'init foo @1 ms, 0.500 ms clock, ' >&2\necho 'log: ready' >&2\necho '100 bytes, 9999 allocs' >&2\n"+lines(barLine))
	code, out, e := run(t, "check", "--baseline", base, bin)
	t.Logf("exit %d\n%s%s", code, out, e)
	if code == 0 {
		t.Errorf("a torn trace line of a package that rose from 3 to 9999 allocs passed the gate")
	}
}

// r8Prog builds a real Go binary: package noise starts a goroutine that writes
// to stderr (unless R8_QUIET is set), package dep allocates n times in init.
func r8Prog(t *testing.T, n int) string {
	t.Helper()
	dir := t.TempDir()
	w := func(name, body string) {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	w("go.mod", "module r8prog\n\ngo 1.22\n")
	w("noise/noise.go", `package noise

import "os"

var Stop = make(chan struct{})

func init() {
	if os.Getenv("R8_QUIET") != "" {
		return
	}
	go func() {
		b := []byte("log: warming\n")
		for {
			select {
			case <-Stop:
				return
			default:
				os.Stderr.Write(b)
			}
		}
	}()
}
`)
	w("dep/dep.go", fmt.Sprintf(`package dep

import _ "r8prog/noise"

var Sink [][]byte

func init() {
	for i := 0; i < %d; i++ {
		Sink = append(Sink, make([]byte, 64))
	}
}
`, n))
	w("main.go", `package main

import (
	"r8prog/dep"
	"r8prog/noise"
)

var keep = func() int { return len(dep.Sink) }()

func main() { close(noise.Stop) }
`)
	bin := filepath.Join(dir, "prog")
	c := exec.Command("go", "build", "-buildvcs=false", "-o", bin, ".")
	c.Dir = dir
	c.Env = append(os.Environ(), "GOWORK=off", "GOTOOLCHAIN=local", "GOFLAGS=-mod=mod")
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	return bin
}

// With a real binary: how often does one run lose the line of r8prog/dep
// without an error?
func TestR8RealBinaryConcurrentStderr(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs a real Go binary")
	}
	bin := r8Prog(t, 5000)
	var intact, refused, dropped int
	var sample string
	for i := 0; i < 100; i++ {
		in, err := once(context.Background(), bin, nil, 20*time.Second)
		if err != nil {
			refused++
			if sample == "" {
				sample = err.Error()
			}
			continue
		}
		ok := false
		for _, r := range in {
			if r.Pkg == "r8prog/dep" && r.Allocs >= 5000 {
				ok = true
			}
		}
		if ok {
			intact++
		} else {
			dropped++
		}
	}
	t.Logf("100 runs: intact %d, refused %d (first: %s), silently dropped %d", intact, refused, sample, dropped)
	if dropped > 0 {
		t.Errorf("%d of 100 runs lost the trace line of r8prog/dep with no error", dropped)
	}
}

// End to end: the baseline holds dep at 10 allocs, the binary now does 5000.
func TestR8RealBinaryConcurrentStderrCheck(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs a real Go binary")
	}
	small, big := r8Prog(t, 10), r8Prog(t, 5000)
	base := filepath.Join(t.TempDir(), "b.json")
	t.Setenv("R8_QUIET", "1")
	if code, out, e := run(t, "check", "--baseline", base, "--write-baseline", small); code != 0 {
		t.Fatalf("write: exit %d\n%s%s", code, out, e)
	}
	if code, out, e := run(t, "check", "--baseline", base, big); code != 1 {
		t.Fatalf("control (quiet): exit %d, want 1\n%s%s", code, out, e)
	}
	os.Unsetenv("R8_QUIET")
	var codes [3]int
	var passOut string
	for i := 0; i < 20; i++ {
		code, out, _ := run(t, "check", "--baseline", base, "--rounds", "5", big)
		if code < 0 || code > 2 {
			t.Fatalf("exit %d", code)
		}
		codes[code]++
		if code == 0 && passOut == "" {
			passOut = out
		}
	}
	t.Logf("20 checks of 5 rounds: exit 0 %d, exit 1 %d, exit 2 %d", codes[0], codes[1], codes[2])
	if codes[0] > 0 {
		t.Errorf("%d of 20 checks answered ok for a rise from 10 to 5000 allocs:\n%s", codes[0], passOut)
	}
}

func r8Controls(s string) []rune {
	var bad []rune
	for _, r := range s {
		if r != '\n' && (unicode.IsControl(r) || !unicode.IsPrint(r) && r != ' ') {
			bad = append(bad, r)
		}
	}
	return bad
}

// Nothing a child prints on stderr reaches the tool's output raw.
func TestR8ChildBytesNeverReachTheOutputRaw(t *testing.T) {
	base := filepath.Join(t.TempDir(), "b.json")
	if err := writeBaseline(base, baseline{TotalAllocs: 13, Packages: map[string]uint64{"foo": 3, "bar": 10}}); err != nil {
		t.Fatal(err)
	}
	esc := `\033[2J\007`
	for _, body := range []string{
		`printf 'init fo` + esc + `o @1 ms, 0.5 ms clock, 1 bytes, 1 allocs\n' >&2`,
		`printf '` + esc + `init foo @1 ms, 0.5 ms clock, 1 bytes, 1 allocs\n' >&2`,
		`printf '` + esc + ` init foo @1 ms, 0.5 ms clock, 1 bytes, -1 allocs\n' >&2`,
		`printf 'init foo @1 ms, 0.5 ms clock, 1` + esc + ` bytes, 1 allocs\n' >&2`,
		`printf 'init foo @` + esc + ` ms, 0.5 ms clock, 1 bytes, 1 allocs\n' >&2`,
		`printf 'init f\377\376o @1 ms, 0.5 ms clock, 1 bytes, 1 allocs\n' >&2`,
		`printf 'init f\342\200\256o @1 ms, 0.5 ms clock, 1 bytes, 1 allocs\n' >&2`,
		`printf 'init f\302\233o @1 ms, 0.5 ms clock, 1 bytes, 1 allocs\n' >&2`,
		`printf '\377` + esc + ` ms clock, 1 allocs\n' >&2`,
		`printf '` + esc + `\n' >&2; exit 3`,
		`head -c 5000 /dev/zero | tr '\0' '` + "\x1b" + `' >&2; echo >&2`,
	} {
		for _, sub := range []string{"run", "check"} {
			args := []string{sub}
			if sub == "check" {
				args = append(args, "--baseline", base)
			}
			code, out, e := run(t, append(args, script(t, body))...)
			if bad := r8Controls(out + e); len(bad) > 0 {
				t.Errorf("%s %q: exit %d, raw %q in the output %q", sub, body, code, string(bad), out+e)
			}
		}
	}
}

// No raw control byte of a baseline file reaches an error, on any error path.
func TestR8BaselineBytesNeverReachTheOutputRaw(t *testing.T) {
	bin := script(t, lines(fooLine))
	for _, body := range []string{
		"{\"total_allocs\":1,\"packages\":{\"a\x1b[2J\":-1}}",
		"{\"total_allocs\":1,\"packages\":{\"a\\u001b[2J\":\"s\"}}",
		"{\"total_allocs\":1,\"pack\\u001b[2Jages\":{}}",
		"{\"total_allocs\":1,\"x\\u001b[2J\":1,\"x\\u001b[2J\":2}",
		"{\"total_allocs\":\"\\u001b[2J\"}",
		"{\"total_allocs\":1,\"packages\":{\"\\u009b2J\":1e99}}",
		"{\"total_allocs\":1,\"packages\":{\"a\":1}}\x1b[2J",
		"\x1b[2J",
		"{\"total_allocs\":1,\"packages\":{\"\\u202e\":[]}}",
	} {
		p := filepath.Join(t.TempDir(), "b.json")
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		code, out, e := run(t, "check", "--baseline", p, bin)
		if code != 2 {
			t.Errorf("%q: exit %d, want 2", body, code)
		}
		if bad := r8Controls(out + e); len(bad) > 0 {
			t.Errorf("%q: raw %q in the output %q", body, string(bad), out+e)
		}
	}
}

// A "--" meant for the measured binary must reach it.
func TestR8DoubleDashForTheChild(t *testing.T) {
	bin := script(t, `[ "$1" = "--" ] || exit 7`+"\n"+lines(fooLine))
	code, out, e := run(t, "run", "--rounds", "1", bin, "--", "--", "x")
	t.Logf("exit %d %s%s", code, out, e)
	if code != 0 {
		t.Errorf("the child did not receive its own \"--\": exit %d", code)
	}
}

// Cost of the glued-record search on a stream that stays within every bound.
func TestR8GluedSearchCost(t *testing.T) {
	rec := "init foo @1 ms, 0.500 ms clock, 100 bytes, 3 allocs"
	pad := (maxLine - 2 - len(rec) - 1) / 5
	line := "x" + strings.Repeat("init ", pad) + rec + "\n"
	n := maxStderr / len(line)
	in := strings.Repeat(line, n)
	start := time.Now()
	got, err := parseStderr(strings.NewReader(in))
	d := time.Since(start)
	t.Logf("%d bytes, %d lines of %d bytes, %d candidates a line: %d rows, err %v, %v", len(in), n, len(line), pad+1, len(got), err, d)
	plain := strings.Repeat(rec+"\n", len(in)/(len(rec)+1))
	start = time.Now()
	got, err = parseStderr(strings.NewReader(plain))
	t.Logf("same size of plain records: %d rows, err %v, %v", len(got), err, time.Since(start))
	if d > 5*time.Second {
		t.Errorf("one round's parse took %v", d)
	}
}
