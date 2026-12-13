package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	cli "github.com/go-fleettools/fleettools/internal/hcli"
	"github.com/go-hamadryad/hamadryad/cobra"
	"golang.org/x/mod/module"
)

func run(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var o, e bytes.Buffer
	code := cli.Drive(RootCmd(), args, &o, &e)
	return code, o.String(), e.String()
}

func skipWindows(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/sh scripts")
	}
}

// script writes an executable shell script standing in for a Go binary that
// prints the given stderr lines.
func script(t *testing.T, body string) string {
	t.Helper()
	skipWindows(t)
	p := filepath.Join(t.TempDir(), "fake")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func lines(ls ...string) string {
	var b strings.Builder
	for _, l := range ls {
		fmt.Fprintf(&b, "echo '%s' >&2\n", l)
	}
	return b.String()
}

const (
	fooLine = "init foo @1 ms, 0.500 ms clock, 100 bytes, 3 allocs"
	barLine = "init bar @2 ms, 2.250 ms clock, 4096 bytes, 10 allocs"
)

// ---- the real thing: a Go binary with a known package-level init ----

const progSrc = `package main

import (
	"os"
	"regexp"
)

var table = func() []*int {
	s := make([]*int, 60)
	for i := range s {
		s[i] = new(int)
	}
	return s
}()

var re = regexp.MustCompile("a+b")

func main() {
	_ = table
	_ = re
	os.Exit(0)
}
`

var (
	buildOnce sync.Once
	progDir   string
	progBin   string
	buildErr  error
)

func program(t *testing.T) (dir, bin string) {
	t.Helper()
	buildOnce.Do(func() {
		progDir, buildErr = os.MkdirTemp("", "initcost-prog-")
		if buildErr != nil {
			return
		}
		must := func(name, body string) {
			if buildErr == nil {
				buildErr = os.WriteFile(filepath.Join(progDir, name), []byte(body), 0o644)
			}
		}
		must("go.mod", "module example.com/ictest\n\ngo 1.21\n")
		must("main.go", progSrc)
		progBin = filepath.Join(progDir, "ictest")
		if runtime.GOOS == "windows" {
			progBin += ".exe"
		}
		if buildErr == nil {
			c := exec.Command("go", "build", "-buildvcs=false", "-o", progBin, ".")
			c.Dir = progDir
			c.Env = append(os.Environ(), "GOWORK=off", "GOTOOLCHAIN=local", "GOFLAGS=-mod=mod")
			if out, err := c.CombinedOutput(); err != nil {
				buildErr = fmt.Errorf("go build: %v\n%s", err, out)
			}
		}
	})
	if buildErr != nil {
		t.Fatal(buildErr)
	}
	return progDir, progBin
}

func TestMain(m *testing.M) {
	code := m.Run()
	if progDir != "" {
		os.RemoveAll(progDir)
	}
	os.Exit(code)
}

func TestRunOnARealBinaryShowsItsKnownInit(t *testing.T) {
	_, bin := program(t)
	code, out, e := run(t, "run", "--rounds", "3", bin)
	if code != 0 {
		t.Fatalf("exit %d out %q err %q", code, out, e)
	}
	var mainRow string
	for _, l := range strings.Split(out, "\n") {
		if strings.HasSuffix(l, " main") {
			mainRow = l
		}
	}
	if mainRow == "" {
		t.Fatalf("no row for package main in:\n%s", out)
	}
	var clock float64
	var allocs, bytes uint64
	if _, err := fmt.Sscanf(mainRow, "%f ms %d allocs %d bytes", &clock, &allocs, &bytes); err != nil || allocs < 60 {
		t.Errorf("main row %q: allocs %d, want >= 60 (err %v)", mainRow, allocs, err)
	}
	if !strings.Contains(out, " total") {
		t.Errorf("no total row:\n%s", out)
	}
}

func TestCheckWritesThenPassesThenRefusesAGrowth(t *testing.T) {
	_, bin := program(t)
	base := filepath.Join(t.TempDir(), "initcost.json")
	if code, out, e := run(t, "check", "--baseline", base, "--write-baseline", "--rounds", "2", bin); code != 0 {
		t.Fatalf("write: exit %d out %q err %q", code, out, e)
	}
	if code, out, e := run(t, "check", "--baseline", base, "--rounds", "3", bin); code != 0 || !strings.Contains(out, "initcost: ok") || !strings.Contains(out, "startbench") {
		t.Fatalf("check: exit %d out %q err %q", code, out, e)
	}
	// Lower main's baseline: the binary now allocates more than it.
	b, err := readBaseline(base)
	if err != nil {
		t.Fatal(err)
	}
	b.Packages["main"] = 5
	if err := writeBaseline(base, b); err != nil {
		t.Fatal(err)
	}
	code, out, _ := run(t, "check", "--baseline", base, "--rounds", "3", bin)
	if code != 1 || !strings.Contains(out, "REFUSED main: allocs") {
		t.Errorf("exit %d out %q", code, out)
	}
}

func TestDenyReadsGoListNotInittrace(t *testing.T) {
	dir, bin := program(t)
	base := filepath.Join(t.TempDir(), "b.json")
	if code, _, e := run(t, "check", "--baseline", base, "--write-baseline", "--rounds", "1", bin); code != 0 {
		t.Fatal(e)
	}
	for _, c := range []struct {
		deny string
		want int
		text string
	}{
		{"regexp", 1, `denied package "regexp" is linked`},
		{"regexp/...", 1, `denied package "regexp/syntax" is linked`},
		{"net/http/...", 0, "initcost: ok"},
		{"net/http,regexp", 1, `(--deny "regexp")`},
	} {
		code, out, e := run(t, "check", "--baseline", base, "--rounds", "3", "--dir", dir, "--pkg", ".", "--deny", c.deny, bin)
		if code != c.want || !strings.Contains(out, c.text) {
			t.Errorf("--deny %s: exit %d (want %d) out %q err %q", c.deny, code, c.want, out, e)
		}
	}
}

func TestGoListFailuresAreUnreadable(t *testing.T) {
	dir, bin := program(t)
	base := filepath.Join(t.TempDir(), "b.json")
	run(t, "check", "--baseline", base, "--write-baseline", "--rounds", "1", bin)
	for name, args := range map[string][]string{
		"no such package": {"--dir", dir, "--pkg", "example.com/nope"},
		"no such dir":     {"--dir", filepath.Join(dir, "absent"), "--pkg", "."},
	} {
		a := append([]string{"check", "--baseline", base, "--rounds", "3", "--deny", "regexp"}, args...)
		if code, out, e := run(t, append(a, bin)...); code != 2 || !strings.Contains(e, "go list -deps") || (name == "no such package" && !strings.Contains(e, "exit status")) {
			t.Errorf("%s: exit %d out %q err %q", name, code, out, e)
		}
	}
	if _, err := goList(context.Background(), dir, "-x"); err == nil {
		t.Error("goList of a flag-shaped argument succeeded")
	}
}

func TestGoListOutputIsBounded(t *testing.T) {
	dir, _ := program(t)
	old := maxGoList
	maxGoList = 10
	t.Cleanup(func() { maxGoList = old })
	if _, err := goList(context.Background(), dir, "."); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("err %v", err)
	}
}

func TestGoListWithNoOutputIsUnreadable(t *testing.T) {
	// A directory that is a module with no packages: `go list -deps ./...` is
	// "matched no packages" and prints nothing.
	skipWindows(t)
	d := t.TempDir()
	os.WriteFile(filepath.Join(d, "go.mod"), []byte("module example.com/empty\n\ngo 1.21\n"), 0o644)
	if _, err := goList(context.Background(), d, "./..."); err == nil {
		t.Error("goList over a module with no package succeeded")
	}
}

// ---- exit codes, on scripts that stand in for binaries ----

func TestRunPrintsRowsSortedByClockWithATotal(t *testing.T) {
	bin := script(t, lines(fooLine, barLine, "not an init line"))
	code, out, e := run(t, "run", "--rounds", "2", bin)
	if code != 0 {
		t.Fatalf("exit %d err %q", code, e)
	}
	want := []string{
		"    2.250 ms       10 allocs       4096 bytes  bar",
		"    0.500 ms        3 allocs        100 bytes  foo",
		"    2.750 ms       13 allocs       4196 bytes  total",
	}
	if got := strings.Split(strings.TrimRight(out, "\n"), "\n"); !reflect.DeepEqual(got, want) {
		t.Errorf("rows\n%q\nwant\n%q", got, want)
	}
}

func TestZeroInitLinesIsUnreadableNeverAPass(t *testing.T) {
	bin := script(t, "echo hello >&2")
	for _, args := range [][]string{{"run", bin}, {"check", "--baseline", filepath.Join(t.TempDir(), "b.json"), "--write-baseline", bin}} {
		if code, _, e := run(t, args...); code != 2 || !strings.Contains(e, "no inittrace line") {
			t.Errorf("%v: exit %d err %q", args, code, e)
		}
	}
}

func TestNonGoBinaryAndMissingBinaryAreUnreadable(t *testing.T) {
	skipWindows(t)
	if code, _, e := run(t, "run", "--rounds", "1", "/bin/echo"); code != 2 || !strings.Contains(e, "no inittrace line") {
		t.Errorf("non-Go: exit %d err %q", code, e)
	}
	if code, _, e := run(t, "run", filepath.Join(t.TempDir(), "absent")); code != 2 || !strings.Contains(e, "cannot start") {
		t.Errorf("missing: exit %d err %q", code, e)
	}
}

func TestANonZeroExitIsUnreadable(t *testing.T) {
	bin := script(t, lines(fooLine)+"exit 3")
	code, out, e := run(t, "run", "--rounds", "1", bin)
	if code != 2 || strings.Contains(out, " foo") || !strings.Contains(e, "did not exit 0") || !strings.Contains(e, "exit status 3") {
		t.Errorf("exit %d out %q err %q", code, out, e)
	}
}

func TestADenyPatternTrailingEllipsisStaysValid(t *testing.T) {
	got, err := parseDeny("a/b/...,c/d")
	if err != nil || len(got) != 2 {
		t.Errorf("parseDeny: %v, %v", got, err)
	}
}

func TestTheTotalRowNamedLikeAPackageStillShowsTheTotal(t *testing.T) {
	var b strings.Builder
	printTable(&b, []Row{{Pkg: "total", Allocs: 1}}, Row{Pkg: "total", Allocs: 5},
		&baseline{TotalAllocs: 9, Packages: map[string]uint64{"total": 2}})
	if !strings.Contains(b.String(), "[baseline 2]") || !strings.Contains(b.String(), "[baseline 9]") {
		t.Errorf("table: %q", b.String())
	}
}

func TestATimeoutIsUnreadable(t *testing.T) {
	bin := script(t, "exec sleep 20")
	start := time.Now()
	code, _, e := run(t, "run", "--rounds", "1", "--timeout", "150ms", bin)
	if code != 2 || !strings.Contains(e, "did not finish within") {
		t.Errorf("exit %d err %q", code, e)
	}
	if time.Since(start) > 10*time.Second {
		t.Error("the timeout did not stop the child")
	}
}

func TestMalformedAndOverlongStderrAreUnreadable(t *testing.T) {
	cases := map[string]string{
		"malformed":  "echo 'init x @1 ms, -3 ms clock, 1 bytes, 1 allocs' >&2",
		"overlong":   "printf 'init %5000s\\n' x >&2",
		"too many":   "yes 'init a @1 ms, 1 ms clock, 1 bytes, 1 allocs' | head -n 20001 >&2",
		"too much":   "head -c 5000000 /dev/zero | tr '\\0' 'a' | fold -w 1000 >&2",
		"many lines": "yes '' | head -n 200001 >&2",
	}
	for name, body := range cases {
		bin := script(t, body)
		if code, _, e := run(t, "run", "--rounds", "1", bin); code != 2 || !strings.Contains(e, "unreadable stderr") {
			t.Errorf("%s: exit %d err %q", name, code, e)
		}
	}
}

func TestArgumentsAfterTheBinaryReachItAndTheSeparatorIsDropped(t *testing.T) {
	bin := script(t, `if [ "$1" = "--flag" ]; then echo '`+fooLine+`' >&2; fi`)
	if code, out, e := run(t, "run", "--rounds", "1", bin, "--", "--flag"); code != 0 || !strings.Contains(out, " foo") {
		t.Errorf("exit %d out %q err %q", code, out, e)
	}
	if code, _, _ := run(t, "run", "--rounds", "1", bin, "--flag"); code != 0 {
		t.Errorf("without the separator: exit %d", code)
	}
}

func TestUsageErrorsExitTwo(t *testing.T) {
	bin := script(t, lines(fooLine))
	base := filepath.Join(t.TempDir(), "b.json")
	cases := []struct {
		args []string
		msg  string
	}{
		{[]string{}, "usage: initcost"},
		{[]string{"bogus"}, "usage: initcost"},
		{[]string{"run"}, "no binary given"},
		{[]string{"run", "--rounds", "0", bin}, "--rounds must be"},
		{[]string{"run", "--rounds", "101", bin}, "--rounds must be"},
		{[]string{"run", "--timeout", "0s", bin}, "--timeout must be positive"},
		{[]string{"check", bin}, "--baseline is required"},
		{[]string{"check", "--baseline", base}, "no binary given"},
		{[]string{"check", "--baseline", base, bin}, "cannot read the baseline"},
		{[]string{"check", "--baseline", base, "--deny", "regexp", bin}, "--deny needs --pkg"},
		{[]string{"check", "--baseline", base, "--write-baseline", "--deny", "a,,b", "--pkg", ".", bin}, "bad package path"},
		{[]string{"check", "--baseline", filepath.Join(t.TempDir(), "no", "dir", "b.json"), "--write-baseline", bin}, "cannot write the baseline"},
		{[]string{"run", "--no-such-flag"}, "unknown flag"},
	}
	for _, c := range cases {
		if code, out, e := run(t, c.args...); code != 2 || !strings.Contains(out+e, c.msg) {
			t.Errorf("%v: exit %d out %q err %q, want %q", c.args, code, out, e, c.msg)
		}
	}
}

func TestCheckGatesEachRiseAndNamesIt(t *testing.T) {
	bin := script(t, lines(fooLine, barLine))
	dir := t.TempDir()
	check := func(b baseline) (int, string) {
		p := filepath.Join(dir, "b.json")
		if err := writeBaseline(p, b); err != nil {
			t.Fatal(err)
		}
		code, out, _ := run(t, "check", "--baseline", p, "--rounds", "3", bin)
		return code, out
	}
	// equal: ok; fewer than the baseline: ok
	if code, out := check(baseline{TotalAllocs: 13, Packages: map[string]uint64{"foo": 3, "bar": 10}}); code != 0 {
		t.Errorf("equal: %d %q", code, out)
	}
	if code, out := check(baseline{TotalAllocs: 99, Packages: map[string]uint64{"foo": 9, "bar": 99, "gone": 1}}); code != 0 {
		t.Errorf("lower: %d %q", code, out)
	}
	// total only
	if code, out := check(baseline{TotalAllocs: 12, Packages: map[string]uint64{"foo": 3, "bar": 10}}); code != 1 || !strings.Contains(out, "REFUSED total allocs 13 (minimum over 3 rounds) > baseline 12") {
		t.Errorf("total: %d %q", code, out)
	}
	// one package
	if code, out := check(baseline{TotalAllocs: 99, Packages: map[string]uint64{"foo": 2, "bar": 10}}); code != 1 || !strings.Contains(out, "REFUSED foo: allocs 3 (minimum over 3 rounds) > baseline 2") {
		t.Errorf("package: %d %q", code, out)
	}
	// a package absent from the baseline that allocates is a rise
	if code, out := check(baseline{TotalAllocs: 99, Packages: map[string]uint64{"foo": 3}}); code != 1 || !strings.Contains(out, "REFUSED bar: new init work, at least 10 allocs, not in the baseline") || !strings.Contains(out, "[not in baseline]") {
		t.Errorf("new package: %d %q", code, out)
	}
}

func TestAnAbsentPackageWithoutAllocationsIsNotARefusal(t *testing.T) {
	bin := script(t, lines("init zero @1 ms, 0.001 ms clock, 0 bytes, 0 allocs"))
	p := filepath.Join(t.TempDir(), "b.json")
	writeBaseline(p, baseline{Packages: map[string]uint64{}})
	if code, out, _ := run(t, "check", "--baseline", p, "--rounds", "3", bin); code != 0 {
		t.Errorf("exit %d out %q", code, out)
	}
}

// Rounds give 1, 2, 3 allocs: the variation is said, and the MINIMUM (1) is
// what is compared with the baseline (which records a maximum).
func TestAllocsThatVaryAreReportedAndTheMinIsGated(t *testing.T) {
	mk := func() string {
		return script(t, `f="$0.n"; n=$(cat "$f" 2>/dev/null || echo 0); n=$((n+1)); echo $n > "$f"
echo "init foo @1 ms, 0.5 ms clock, 10 bytes, $n allocs" >&2`)
	}
	p := filepath.Join(t.TempDir(), "b.json")
	writeBaseline(p, baseline{TotalAllocs: 1, Packages: map[string]uint64{"foo": 1}})
	code, out, _ := run(t, "check", "--baseline", p, "--rounds", "3", mk())
	if code != 0 || !strings.Contains(out, "allocs vary 1..3 between rounds; check gates the minimum") {
		t.Errorf("minimum at the baseline: exit %d out %q", code, out)
	}
	writeBaseline(p, baseline{TotalAllocs: 0, Packages: map[string]uint64{"foo": 0}})
	code, out, _ = run(t, "check", "--baseline", p, "--rounds", "3", mk())
	if code != 1 || !strings.Contains(out, "REFUSED foo: allocs 1 (minimum over 3 rounds) > baseline 0") ||
		!strings.Contains(out, "REFUSED total allocs 1 (minimum over 3 rounds) > baseline 0") {
		t.Errorf("minimum above the baseline: exit %d out %q", code, out)
	}
}

func TestWriteBaselineIsStableSortedJSON(t *testing.T) {
	bin := script(t, lines(fooLine, barLine))
	p := filepath.Join(t.TempDir(), "b.json")
	if code, out, _ := run(t, "check", "--baseline", p, "--write-baseline", "--rounds", "1", bin); code != 0 || !strings.Contains(out, "wrote") {
		t.Fatalf("exit %d out %q", code, out)
	}
	got, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	want := "{\n  \"total_allocs\": 13,\n  \"packages\": {\n    \"bar\": 10,\n    \"foo\": 3\n  }\n}\n"
	if string(got) != want {
		t.Errorf("baseline\n%s\nwant\n%s", got, want)
	}
	b, err := readBaseline(p)
	if err != nil || b.TotalAllocs != 13 || b.Packages["bar"] != 10 {
		t.Errorf("round trip: %+v %v", b, err)
	}
}

func TestReadBaselineRefusesWhatItCannotTrust(t *testing.T) {
	d := t.TempDir()
	w := func(name, s string) string {
		p := filepath.Join(d, name)
		os.WriteFile(p, []byte(s), 0o644)
		return p
	}
	cases := map[string]string{
		"not json":      "nope",
		"unknown field": `{"total_allocs":1,"packages":{},"x":1}`,
		"negative":      `{"total_allocs":-1,"packages":{}}`,
		"no packages":   `{"total_allocs":1}`,
		"too large":     `{"total_allocs":1,"packages":{},"pad":"` + strings.Repeat("a", maxBaseline) + `"}`,
	}
	for name, body := range cases {
		if _, err := readBaseline(w(name, body)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := readBaseline(w("big", cases["too large"])); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("too large: %v", err)
	}
	if _, err := readBaseline(filepath.Join(d, "absent")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a missing file: %v", err)
	}
	if _, err := readBaseline(d); err == nil || strings.Contains(err.Error(), "JSON") || strings.Contains(err.Error(), "EOF") {
		t.Errorf("a directory was not refused as a read error: %v", err)
	}
}

func TestWithInittraceMergesGODEBUG(t *testing.T) {
	cases := []struct{ in, want []string }{
		{[]string{"A=1"}, []string{"A=1", "GODEBUG=inittrace=1"}},
		{[]string{"GODEBUG=x=1,y=2", "A=1"}, []string{"A=1", "GODEBUG=x=1,y=2,inittrace=1"}},
		{[]string{"GODEBUG=inittrace=0,,x=1"}, []string{"GODEBUG=x=1,inittrace=1"}},
	}
	for _, c := range cases {
		if got := withInittrace(c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q: %q, want %q", c.in, got, c.want)
		}
	}
}

func TestMatchesAndDenyHits(t *testing.T) {
	for _, c := range []struct {
		pat, pkg string
		want     bool
	}{
		{"regexp", "regexp", true},
		{"regexp", "regexp/syntax", false},
		{"regexp/...", "regexp", true},
		{"regexp/...", "regexp/syntax", true},
		{"regexp/...", "regexpx", false},
	} {
		if got := matches(c.pat, c.pkg); got != c.want {
			t.Errorf("matches(%q,%q) = %v", c.pat, c.pkg, got)
		}
	}
	got := denyHits([]string{"b", "a", "a", "c"}, []string{"a", "b", "a"})
	if len(got) != 2 || !strings.Contains(got[0], `package "a" `) || !strings.Contains(got[1], `package "b" `) {
		t.Errorf("hits %q", got)
	}
}

func TestCappedKeepsTheCapAndAcceptsEverything(t *testing.T) {
	c := &capped{max: 4}
	if n, err := c.Write([]byte("abcdefgh")); n != 8 || err != nil || c.buf.String() != "abcd" || !c.over {
		t.Errorf("n %d err %v kept %q over %v", n, err, c.buf.String(), c.over)
	}
}

func TestCtxOfWithoutAContext(t *testing.T) {
	if ctxOf(&cobra.Command{}) == nil {
		t.Error("nil context")
	}
	type key struct{}
	c := &cobra.Command{}
	c.SetContext(context.WithValue(context.Background(), key{}, "v"))
	if ctxOf(c).Value(key{}) != "v" {
		t.Error("the command's own context was replaced")
	}
}

func TestMainExitsWithTheStatus(t *testing.T) {
	oldArgs, oldExit := os.Args, cli.OsExit
	t.Cleanup(func() { os.Args, cli.OsExit = oldArgs, oldExit })
	exited := -1
	cli.OsExit = func(code int) { exited = code }
	os.Args = []string{"initcost"}
	main()
	if exited != 2 {
		t.Errorf("exit = %d, want 2", exited)
	}
}

// ---- the parser ----

func TestParseLine(t *testing.T) {
	good := map[string]Init{
		"init runtime @0.008 ms, 0.5 ms clock, 123 bytes, 4 allocs":       {"runtime", 0.5, 123, 4},
		"init github.com/x/y @12 ms, 0.034 ms clock, 0 bytes, 0 allocs":   {"github.com/x/y", 0.034, 0, 0},
		"init main @1 ms, 1e-3 ms clock, 281474976710656 bytes, 1 allocs": {"main", 0.001, 1 << 48, 1},
	}
	for line, want := range good {
		got, ok, err := parseLine(line)
		if err != nil || !ok || got != want {
			t.Errorf("%q: %+v %v %v, want %+v", line, got, ok, err, want)
		}
	}
	for _, line := range []string{"", "hello", "init: failed"} {
		if _, ok, err := parseLine(line); ok || err != nil {
			t.Errorf("%q: ok %v err %v, want ignored", line, ok, err)
		}
	}
	bad := []string{
		"init x @1 ms, 1 ms clock, 1 bytes, 1 allocs extra", // marker, no ending: half a record
		"init x @1 ms, 1 ms clock, 1 bytes allocs",
		"init x @1 ms, 1 ms clock, 1 bytes, 1 junk allocs",
		"init x 1 ms, 1 ms clock, 1 bytes, 1 allocs",
		"init x @1 ms, 1 ms clock, 1 bytes, 1 allocs allocs",
		"init x @1 ms, -1 ms clock, 1 bytes, 1 allocs",
		"init x @1 ms, NaN ms clock, 1 bytes, 1 allocs",
		"init x @1 ms, +Inf ms clock, 1 bytes, 1 allocs",
		"init x @1 ms, 1e13 ms clock, 1 bytes, 1 allocs",
		"init x @-1 ms, 1 ms clock, 1 bytes, 1 allocs",
		"init x @z ms, 1 ms clock, 1 bytes, 1 allocs",
		"init x @1 ms, z ms clock, 1 bytes, 1 allocs",
		"init x @1 ms, 1 ms clock, -1 bytes, 1 allocs",
		"init x @1 ms, 1 ms clock, 1 bytes, -1 allocs",
		"init x @1 ms, 1 ms clock, 1.5 bytes, 1 allocs",
		"init x @1 ms, 1 ms clock, 99999999999999999999 bytes, 1 allocs",
		"init x @1 ms, 1 ms clock, 281474976710657 bytes, 1 allocs",
		"init x @1 ms, 1 ms clock, 1 bytes, 281474976710657 allocs",
		"init " + strings.Repeat("p", maxPkgLen+1) + " @1 ms, 1 ms clock, 1 bytes, 1 allocs",
	}
	for _, line := range bad {
		if _, ok, err := parseLine(line); ok || err == nil {
			t.Errorf("%.60q: ok %v err %v, want an error", line, ok, err)
		}
	}
	if s := clip(strings.Repeat("a", 500)); len(s) != 123 {
		t.Errorf("clip: %d", len(s))
	}
	if v, err := ms("1.5"); err != nil || v != 1.5 || math.IsNaN(v) {
		t.Errorf("ms: %v %v", v, err)
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, fmt.Errorf("disk on fire") }

func TestParseStderrBounds(t *testing.T) {
	good := fooLine + "\nnoise\n" + barLine + "\n"
	in, err := parseStderr(strings.NewReader(good))
	if err != nil || len(in) != 2 {
		t.Fatalf("%v %v", in, err)
	}
	long := strings.Repeat("a", maxLine+1) + "\n"
	for name, s := range map[string]string{
		"long line":  long,
		"malformed":  "init x @1 ms, 1 ms clock, 1 bytes, x allocs\n",
		"many lines": strings.Repeat("\n", maxLines+1),
		"many inits": strings.Repeat(fooLine+"\n", maxInitLines+1),
		"many bytes": strings.Repeat(strings.Repeat("a", 4000)+"\n", maxStderr/4000+10),
	} {
		if _, err := parseStderr(strings.NewReader(s)); err == nil {
			t.Errorf("%s: accepted", name)
		} else if name == "long line" && !strings.Contains(err.Error(), "longer than") {
			t.Errorf("long line: %v", err)
		}
	}
	if _, err := parseStderr(errReader{}); err == nil {
		t.Error("a read error was accepted")
	}
}

func TestAggregateMedianMissingRoundsAndOrder(t *testing.T) {
	r := func(pkg string, clock float64, allocs uint64) Init { return Init{pkg, clock, allocs * 10, allocs} }
	rows, total, err := aggregate([][]Init{
		{r("a", 1, 5), r("b", 9, 1)},
		{r("a", 3, 7), r("b", 9, 3)},
		{r("a", 2, 5), r("b", 9, 1), r("b", 1, 1)}, // b twice in a round is summed
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].Pkg != "b" || rows[1].Pkg != "a" {
		t.Fatalf("rows %+v", rows)
	}
	if b := rows[0]; b.Clock != 9 || b.Allocs != 3 || b.AllocsMin != 1 || !b.Varies() {
		t.Errorf("b %+v", b)
	}
	if a := rows[1]; a.Clock != 2 || a.Allocs != 7 || a.AllocsMin != 5 || a.Bytes != 70 {
		t.Errorf("a %+v", a)
	}
	if total.Allocs != 10 || total.AllocsMin != 6 || total.Clock != 12 {
		t.Errorf("total %+v", total)
	}
	// A package in some rounds only is refused, never given a minimum of 0.
	if _, _, err := aggregate([][]Init{{r("a", 1, 5), r("b", 9, 1)}, {r("a", 3, 7)}, {r("a", 2, 5)}}); err == nil || !strings.Contains(err.Error(), `"b" is in 1 of 3 rounds`) {
		t.Errorf("a package missing from rounds: %v", err)
	}
	// equal clocks sort by name
	rows, _, _ = aggregate([][]Init{{r("z", 1, 1), r("y", 1, 1)}})
	if rows[0].Pkg != "y" {
		t.Errorf("tie order %+v", rows)
	}
}

// ---- the corpus ----

// TestFuzzCorpusNamesAreValidInAModuleZip: a corpus file named "nul" made a
// fleettools tag uninstallable (v0.207.0), so every name here goes through the
// checker the go command uses.
func TestFuzzCorpusNamesAreValidInAModuleZip(t *testing.T) {
	err := filepath.Walk("testdata", func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		path := "cmd/initcost/" + filepath.ToSlash(p)
		if cerr := module.CheckFilePath(path); cerr != nil {
			t.Errorf("%s: %v", path, cerr)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func FuzzParseLine(f *testing.F) {
	for _, s := range []string{
		fooLine,
		"init runtime @0.008 ms, 0.5 ms clock, 123 bytes, 4 allocs",
		"init x @1 ms, NaN ms clock, 1 bytes, 1 allocs",
		"init x @1 ms, 1 ms clock, -1 bytes, 1 allocs",
		"init x @1 ms, 1 ms clock, 99999999999999999999 bytes, 1 allocs",
		"init x @1 ms, 1e999 ms clock, 1 bytes, 1 allocs",
		"init  allocs",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		in, ok, err := parseLine(s)
		if ok && err != nil {
			t.Fatalf("ok with an error")
		}
		// A line carrying the trace's marker is never dropped silently.
		if !ok && err == nil && strings.Contains(s, " ms clock, ") {
			t.Fatalf("marker line dropped silently: %q", s)
		}
		if ok && (math.IsNaN(in.Clock) || math.IsInf(in.Clock, 0) || in.Clock < 0 || in.Bytes > maxCount || in.Allocs > maxCount || in.Pkg == "") {
			t.Fatalf("accepted %+v from %q", in, s)
		}
	})
}

func FuzzParseStderr(f *testing.F) {
	f.Add(fooLine + "\nnoise\n" + barLine + "\n")
	f.Add("\n\n\n")
	f.Add(strings.Repeat("a", maxLine+10))
	f.Fuzz(func(t *testing.T, s string) {
		in, err := parseStderr(strings.NewReader(s))
		if err == nil && len(in) > maxInitLines {
			t.Fatalf("%d lines accepted", len(in))
		}
	})
}
