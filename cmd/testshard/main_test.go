package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/go-fleettools/fleettools/internal/cli"
)

// TestMain lets this test binary stand in for a package's compiled test binary:
// with TESTSHARD_FAKE set it answers -test.list and -test.run the way one does.
func TestMain(m *testing.M) {
	if os.Getenv("TESTSHARD_AS_CLI") != "" {
		// This test binary stands in for the testshard program itself, so a
		// test can send it a real signal. The shards it starts are this binary
		// too, as fakes: they must not become the program in turn.
		os.Unsetenv("TESTSHARD_AS_CLI")
		os.Exit(cli.Drive(RootCmd(), os.Args[1:], os.Stdout, os.Stderr))
	}
	if mode := os.Getenv("TESTSHARD_FAKE"); mode != "" {
		os.Exit(fakeBinary(mode, os.Args[1:]))
	}
	os.Exit(m.Run())
}

// First in the file on purpose: the suite runs with -failfast, and a guard
// deleted from lineWriter.Write would otherwise crash a shard's copier in a
// later test before this assertion is reached.
func TestLineWriterKeepsAnUnterminatedLine(t *testing.T) {
	var got []string
	w := &lineWriter{f: func(l string) { got = append(got, l) }}
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("Write crashed on a partial line: %v", r)
		}
	}()
	fmt.Fprint(w, "one\ntw")
	if !reflect.DeepEqual(got, []string{"one"}) {
		t.Fatalf("after a partial line got %q, want only the whole one", got)
	}
	fmt.Fprint(w, "o\nthree")
	w.flush()
	if !reflect.DeepEqual(got, []string{"one", "two", "three"}) {
		t.Fatalf("got %q", got)
	}
}

var fakeNames = []string{"TestA", "TestB", "TestC", "TestD", "TestE", "ExampleF", "FuzzG"}

func fakeBinary(mode string, args []string) int {
	flag := func(name string) string {
		for i, a := range args {
			if a == name && i+1 < len(args) {
				return args[i+1]
			}
		}
		return ""
	}
	if mode == "wrapped" && (len(args) == 0 || strings.HasPrefix(args[0], "-")) {
		fmt.Println("not started through --exec")
		return 3
	}
	pf := "" // what -test.v=test2json puts before the framing lines
	for _, a := range args {
		if a == "-test.v=test2json" {
			pf = "\x16"
		}
	}
	if mode == "sleep" {
		// Far longer than any wait of a test (10 s): a victim that dies by itself
		// would pass the group-kill assertions. Bounded, so it never lingers.
		time.Sleep(grandchildLife)
		return 0
	}
	if flag("-test.list") != "" {
		if mode == "empty" {
			return 0
		}
		if mode == "hanglist" {
			time.Sleep(time.Hour)
		}
		if mode == "noise" {
			fmt.Println("noise printed by a TestMain")
		}
		if mode == "many" {
			for i := 0; i < 12000; i++ {
				fmt.Printf("TestLongerName%06d\n", i)
			}
			return 0
		}
		if mode == "glued" {
			fmt.Print("printed without a newline") // glued to the first name
		}
		for _, n := range fakeNames {
			if swallowed(mode, n) {
				// An init printing this without a newline: the name glues
				// to it, reads as a Benchmark and drops out of the list.
				fmt.Print("BenchmarkSetup")
			}
			if mode == "swallowone" && n != "TestA" && n != "TestB" {
				continue // a one-test listing, TestA swallowed
			}
			if mode == "swallowonly" && n != "TestA" {
				continue // an empty listing, its only test swallowed
			}
			fmt.Println(n)
		}
		fmt.Println("BenchmarkX")
		if mode == "dup" {
			fmt.Println("TestA")
		}
		return 0
	}
	re := regexp.MustCompile(flag("-test.run"))
	skip := regexp.MustCompile(`\A\z.\A`) // matches nothing
	if s := flag("-test.skip"); s != "" {
		skip = regexp.MustCompile(s)
	}
	ran := 0
	code := 0
	if dir := os.Getenv("TESTSHARD_PIDDIR"); dir != "" && (mode == "hangrun" || mode == "orphan") {
		gc := exec.Command(os.Args[0])
		gc.Env = append(os.Environ(), "TESTSHARD_FAKE=sleep")
		if mode == "orphan" {
			gc.Stdout, gc.Stderr = os.Stdout, os.Stderr // holds the shard's pipe open
		}
		if err := gc.Start(); err != nil {
			fmt.Println(err)
			return 4
		}
		for name, pid := range map[string]int{"shard": os.Getpid(), "gc": gc.Process.Pid} {
			os.WriteFile(filepath.Join(dir, fmt.Sprintf("%s-%d", name, pid)), nil, 0o644)
		}
		if mode == "hangrun" {
			time.Sleep(time.Hour)
		}
	}
	var runs []string // what this process runs, in order
	for _, n := range fakeNames {
		if re.MatchString(n) && !skip.MatchString(n) {
			runs = append(runs, n)
		}
	}
	for _, n := range append(fakeNames, "BenchmarkX") {
		if !re.MatchString(n) || skip.MatchString(n) || strings.HasPrefix(n, "Benchmark") {
			continue
		}
		ran++
		fmt.Printf("%s=== RUN   %s\n", pf, n)
		switch {
		case mode == "childlast" && n == runs[len(runs)-1]:
			// A test that re-runs itself as a test2json child on the inherited
			// stdout, then ends the process green: the child's framed lines are
			// the only result this name has.
			runChild(n)
			return 0
		case mode == "childother" && n == runs[len(runs)-1] && n != runs[0]:
			runChild(runs[0]) // a test of the same shard, run by the last one
			return 0
		case mode == "childnotlast" && n == runs[0] && len(runs) > 1:
			runChild(n) // and the process goes on to print its own result
		case mode == "swallowexit" && n == "TestA":
			return 0 // began, printed no result, ended the process green
		case mode == "forgedfail" && n == "TestD":
			// A raw-marker PASS with no newline, then the real FAIL, exit 0.
			fmt.Printf("%s--- PASS: %s (0.00s) %s--- FAIL: %s (0.00s)\n", pf, n, pf, n)
			continue
		case swallowed(mode, n):
			fmt.Printf("%s--- FAIL: %s (0.00s)\n    boom\n", pf, n)
			code = 1
			continue
		case mode == "drop" && n == "TestC":
			continue
		case mode == "fail" && n == "TestD":
			fmt.Printf("%s--- FAIL: %s (0.00s)\n    boom\n", pf, n)
			code = 1
			continue
		case mode == "failzero" && n == "TestD":
			fmt.Printf("%s--- FAIL: %s (0.00s)\n    boom\n", pf, n) // and exits 0
			continue
		case mode == "forged" && n == "TestA":
			// What t.Log or a re-run child binary prints: no marker.
			fmt.Println("    x_test.go:1: parser input was --- FAIL: TestOther (0.00s)")
			fmt.Println("--- PASS: TestB (0.00s)")
		case mode == "extra" && n == "TestA":
			fmt.Printf("%s--- PASS: TestZ (0.00s)\n", pf)
		case mode == "twice" && n == "TestB":
			fmt.Printf("%s--- PASS: TestB (0.00s)\n", pf)
		}
		fmt.Printf("%s--- PASS: %s (0.00s)\n    %s--- PASS: %s/sub (0.00s)\n", pf, n, pf, n)
	}
	if mode == "timeout" {
		fmt.Println("args:", strings.Join(args, " "))
	}
	if flag("-test.skip") != "" && code == 0 {
		// What a real binary prints at the end of a run.
		if ran == 0 {
			fmt.Println("testing: warning: no tests to run")
		}
		fmt.Println("PASS")
	}
	return code
}

// grandchildLife bounds the grandchild "sleep" mode starts: far above every
// wait of a test, so it only ends if something kills it, and finite so it
// cannot outlive a run that failed to by more than this (the tests also kill
// what they recorded).
const grandchildLife = 2 * time.Minute

// runChild runs this binary as a test2json child that runs the test name, with
// the stdout and stderr of the caller.
func runChild(name string) {
	c := exec.Command(os.Args[0], "-test.run", "^"+name+"$", "-test.v=test2json")
	c.Env = append(os.Environ(), "TESTSHARD_FAKE=ok")
	c.Stdout, c.Stderr = os.Stdout, os.Stderr
	if err := c.Run(); err != nil {
		fmt.Println(err)
	}
}

// swallowed reports whether, in this mode, an init printed "BenchmarkSetup"
// with no newline just before the test n, so the listing lost it.
func swallowed(mode, n string) bool {
	switch mode {
	case "swallow", "swallowone", "swallowonly", "swallowexit":
		return n == "TestA"
	case "swallowmid":
		return n == "TestD"
	}
	return false
}

func drive(t *testing.T, mode string, args ...string) (int, string) {
	t.Helper()
	t.Setenv("TESTSHARD_FAKE", mode)
	var out, errOut bytes.Buffer
	code := cli.Drive(RootCmd(), args, &out, &errOut)
	return code, out.String() + errOut.String()
}

func TestPartitionIsDisjointAndComplete(t *testing.T) {
	var names []string
	for i := 0; i < 103; i++ {
		names = append(names, fmt.Sprintf("Test%d", i))
	}
	for _, n := range []int{2, 3, 4, 7, 103} {
		shards, err := partition(names, n)
		if err != nil {
			t.Fatal(err)
		}
		if len(shards) != n {
			t.Fatalf("%d shards, want %d", len(shards), n)
		}
		var all []string
		for i, s := range shards {
			if len(s) == 0 {
				t.Fatalf("n=%d: shard %d empty", n, i)
			}
			if d := len(s) - len(shards[0]); d < -1 || d > 1 {
				t.Fatalf("n=%d: sizes differ by %d", n, d)
			}
			all = append(all, s...)
		}
		sort.Strings(all)
		want := append([]string(nil), names...)
		sort.Strings(want)
		if !reflect.DeepEqual(all, want) {
			t.Fatalf("n=%d: union is not the list", n)
		}
	}
}

func TestPartitionRefusals(t *testing.T) {
	for _, c := range []struct {
		names []string
		n     int
		want  string
	}{
		{[]string{"TestA", "TestB"}, 1, "at least 2"},
		{[]string{"TestA", "TestB"}, 0, "at least 2"},
		{nil, 2, "no tests"},
		{[]string{"TestA", "TestB"}, 3, "empty"},
	} {
		if _, err := partition(c.names, c.n); err == nil || !strings.Contains(err.Error(), c.want) {
			// Fatal: with the guard gone a count of 0 divides by zero, and a
			// panic would hide the assertion that says what the guard is for.
			t.Fatalf("partition(%v, %d) = %v, want %q", c.names, c.n, err, c.want)
		}
	}
}

func TestParseList(t *testing.T) {
	got, err := parseList("TestA\n\nBenchmarkB\nExampleC_suffix\nFuzzD\nTest\nTestÉcole\nTestÉté\nTest_x\nTest9\nBenchmarkÉ\n")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"TestA", "ExampleC_suffix", "FuzzD", "Test", "TestÉcole", "TestÉté", "Test_x", "Test9"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for _, bad := range []string{"noise\nTestA\n", "printed without a newlineTestA\nTestB\n", "Testlower\n", "Test A\n", "Test-x\n"} {
		if _, err := parseList(bad); err == nil {
			t.Errorf("%q: a line that is not a name was ignored", bad)
		}
	}
	if _, err := parseList("TestA\nTestA\n"); err == nil {
		t.Fatal("a repeated name was accepted")
	}
}

func TestPatternSelectsExactlyItsNames(t *testing.T) {
	re := regexp.MustCompile(pattern([]string{"TestA", "Test_b.c"}))
	for n, want := range map[string]bool{"TestA": true, "Test_b.c": true, "TestAB": false, "xTestA": false, "Test_bxc": false} {
		if re.MatchString(n) != want {
			t.Errorf("%q matched = %v, want %v", n, !want, want)
		}
	}
}

func TestCheckPassthrough(t *testing.T) {
	for _, a := range []string{"-test.cpu=1,2", "-test.run", "--test.run=X", "-test.skip=Y", "-test.list", "-test.bench=.", "-test.fuzz=F", "-test.count=2",
		"-test.v", "-test.timeout=1m", "-test.coverprofile=c.out", "-test.cpuprofile", "-test.memprofile=m", "-test.blockprofile=b",
		"-test.mutexprofile=m", "-test.trace=t", "-test.testlogfile=l"} {
		if checkPassthrough([]string{a}) == nil {
			t.Errorf("%s was accepted", a)
		}
	}
	// The flags testshard sets itself are refused in every spelling: one or two
	// dashes, bare, with =value, or with the value as the next argument.
	for _, name := range []string{"test.run", "test.skip", "test.v", "test.timeout", "test.list", "test.paniconexit0"} {
		for _, args := range [][]string{
			{"-" + name}, {"--" + name}, {"-" + name + "=false"}, {"--" + name + "=false"},
			{"-" + name, "false"}, {"--" + name, "x"}, {"-test.short", "-" + name + "=1"},
		} {
			if checkPassthrough(args) == nil {
				t.Errorf("%q was accepted", args)
			}
		}
	}
	if err := checkPassthrough([]string{"-test.short", "-test.parallel=2", "positional", "-test.cpu=2", "-test.cpu", "4", "-test.cpu"}); err != nil {
		t.Errorf("harmless flags refused: %v", err)
	}
	if err := checkPassthrough([]string{"-test.cpu", "1,2"}); err == nil || !strings.Contains(err.Error(), "-test.cpu") {
		t.Errorf("-test.cpu with a separate list value was accepted: %v", err)
	}
}

func TestProve(t *testing.T) {
	got := newVerdicts()
	for _, l := range []string{
		"\x16--- PASS: TestA (0.00s)", "    \x16--- PASS: TestA/sub (0.00s)", "\x16--- SKIP: TestB (0.00s)",
		"\x16--- FAIL: TestC/sub (0.00s)", "\x16--- PASS: TestB (0.00s)", "\x16--- PASS: TestX (0.01s)",
		"not a result line", "partial output\x16--- PASS: TestÉté (0.00s)",
		"--- PASS: TestNoMarker (0.00s)", "    t.go:3: saw --- FAIL: TestLogged (0.00s)",
		"\x16--- FAIL: TestFailed (0.00s)",
	} {
		got.note(l)
	}
	bad := strings.Join(prove([]string{"TestA", "TestB", "TestC", "TestÉté", "TestFailed"}, got), "\n")
	if strings.Contains(bad, "TestÉté") {
		t.Errorf("a result glued to unterminated output was missed:\n%s", bad)
	}
	if strings.Contains(bad, "TestNoMarker") || strings.Contains(bad, "TestLogged") {
		t.Errorf("text without the framing marker was counted:\n%s", bad)
	}
	for _, w := range []string{"assigned but no result: TestC", "ran 2 times: TestB", "not assigned to this shard: TestX", "reported --- FAIL: TestFailed"} {
		if !strings.Contains(bad, w) {
			t.Errorf("missing %q in\n%s", w, bad)
		}
	}
	if strings.Contains(bad, "TestA") {
		t.Errorf("TestA was run once and reported:\n%s", bad)
	}
}

func TestRunProvesAGoodSplit(t *testing.T) {
	self, _ := os.Executable()
	code, out := drive(t, "ok", "--count", "3", "--exec", "", self, "-test.short")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	for _, w := range []string{"7 tests in 3 shards", "shard 1/3  ok", "shard 3/3  ok"} {
		if !strings.Contains(out, w) {
			t.Errorf("output lacks %q:\n%s", w, out)
		}
	}
	if strings.Contains(out, "--- PASS") || strings.Contains(out, "=== RUN") {
		t.Errorf("chatter shown without --raw:\n%s", out)
	}
	_, raw := drive(t, "ok", "--count", "2", "--raw", self)
	if !strings.Contains(raw, "--- PASS: TestA") {
		t.Errorf("--raw hid the result lines:\n%s", raw)
	}
}

func TestRunFailsWhenTheSplitDoesNotHold(t *testing.T) {
	self, _ := os.Executable()
	for mode, want := range map[string]string{
		"drop": "assigned but no result: TestC",
		"fail": "shard",
		// A FAIL line with exit status 0 (TestMain doing os.Exit(0), or a
		// wrapper that loses the status) must still turn the run red.
		"failzero": "reported --- FAIL: TestD",
		"twice":    "ran 2 times: TestB",
		"extra":    "not assigned to this shard: TestZ",
	} {
		code, out := drive(t, mode, "--count", "2", self)
		if code != 1 {
			t.Errorf("%s: exit %d, want 1:\n%s", mode, code, out)
		}
		if !strings.Contains(out, want) || !strings.Contains(out, "FAIL") {
			t.Errorf("%s: output lacks %q and FAIL:\n%s", mode, want, out)
		}
	}
}

func TestRunCannotDecide(t *testing.T) {
	self, _ := os.Executable()
	for _, c := range []struct {
		mode string
		args []string
		want string
	}{
		{"empty", []string{"--count", "2", self}, "no tests"},
		{"dup", []string{"--count", "2", self}, "listed twice"},
		{"noise", []string{"--count", "2", self}, "not a test name"},
		{"glued", []string{"--count", "2", self}, "not a test name"},
		{"ok", []string{"--count", "8", self}, "empty"},
		{"ok", []string{"--count", "1", self}, "at least 2"},
		// Refused before the binary is even listed: the absent one would
		// otherwise be the error.
		{"ok", []string{"--count", "1", filepath.Join(t.TempDir(), "absent")}, "give the number of processes"},
		{"ok", []string{self}, "at least 2"},
		{"ok", []string{"--count", "2"}, "usage"},
		{"ok", []string{"--count", "2", self, "-test.run", "X"}, "is refused"},
		{"ok", []string{"--count", "2", self, "-test.coverprofile=c.out"}, "is refused"},
		{"ok", []string{"--count", "2", filepath.Join(t.TempDir(), "absent")}, "listing the tests"},
		{"ok", []string{"--count", "2", "--timeout", "0s", self}, "positive"},
	} {
		code, out := drive(t, c.mode, c.args...)
		if code != 2 || !strings.Contains(out, c.want) {
			t.Errorf("%s %v: exit %d, want 2 with %q:\n%s", c.mode, c.args, code, c.want, out)
		}
	}
}

func TestRunRefusesAPatternTooLongForOneArgument(t *testing.T) {
	self, _ := os.Executable()
	code, out := drive(t, "many", "--count", "2", self)
	want := "shard 1/2: its -test.run pattern would be 126003 bytes, too long for one argument; raise --count"
	if code != 2 || !strings.Contains(out, want) {
		t.Errorf("exit %d, want 2 with %q:\n%s", code, want, out)
	}
}

// Every shard's pattern fits, but the sweep's -test.skip holds every name.
func TestRunRefusesASweepPatternTooLongForOneArgument(t *testing.T) {
	self, _ := os.Executable()
	code, out := drive(t, "many", "--count", "4", self)
	want := "the list of all 12000 test names is 252003 bytes, too long for the one -test.skip argument of the sweep"
	if code != 2 || !strings.Contains(out, want) {
		t.Errorf("exit %d, want 2 with %q:\n%s", code, want, out)
	}
}

func TestRunItselfRefusesWhatTheCommandLineWouldHaveCaught(t *testing.T) {
	self, _ := os.Executable()
	var out bytes.Buffer
	err := run(context.Background(), &out, opts{count: 2, timeout: time.Minute}, self, []string{"-test.run", "X"})
	if err == nil || !strings.Contains(err.Error(), "-test.run") || !strings.Contains(err.Error(), "is refused") {
		t.Errorf("run with a refused flag = %v, want a refusal naming -test.run", err)
	}
}

func TestRunPassesTimeoutAndExtraFlagsToEveryShard(t *testing.T) {
	self, _ := os.Executable()
	_, out := drive(t, "timeout", "--count", "2", "--timeout", "7m", self, "-test.short")
	for i := 1; i <= 2; i++ {
		var line string
		for _, l := range strings.Split(out, "\n") {
			if strings.HasPrefix(l, fmt.Sprintf("[%d/2] args:", i)) {
				line = l
			}
		}
		for _, w := range []string{"-test.v=test2json", "-test.paniconexit0", "-test.timeout 7m0s", "-test.short", "-test.run ^("} {
			if !strings.Contains(line, w) {
				t.Errorf("shard %d lacks %q in %q", i, w, line)
			}
		}
	}
	var line string
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "[sweep] args:") {
			line = l
		}
	}
	for _, w := range []string{"-test.v=test2json", "-test.paniconexit0", "-test.timeout 7m0s", "-test.short", "-test.skip ^(TestA|TestB|TestC|TestD|TestE|ExampleF|FuzzG)$"} {
		if !strings.Contains(line, w) {
			t.Errorf("the sweep lacks %q in %q", w, line)
		}
	}
	if strings.Contains(line, "-test.run") {
		t.Errorf("the sweep must select by skipping, not by -test.run: %q", line)
	}
}

// The listing lost TestA (an init printed "BenchmarkSetup" with no newline) and
// TestA fails: only the sweep can run it, and the run must be red.
func TestRunIsRedWhenTheListingSwallowedAFailingTest(t *testing.T) {
	self, _ := os.Executable()
	for mode, name := range map[string]string{"swallow": "TestA", "swallowmid": "TestD"} {
		code, out := drive(t, mode, "--count", "2", self)
		if code != 1 {
			t.Errorf("%s: exit %d, want 1:\n%s", mode, code, out)
		}
		for _, w := range []string{
			"sweep      FAIL",
			"sweep: ran but is not in the test list (the listing lost its name): " + name,
			"sweep: reported --- FAIL: " + name,
			"6 tests in 2 shards",
		} {
			if !strings.Contains(out, w) {
				t.Errorf("%s: output lacks %q:\n%s", mode, w, out)
			}
		}
		var sink bytes.Buffer
		err := run(context.Background(), &sink, opts{count: 2, timeout: time.Minute}, self, nil)
		if err == nil || !strings.Contains(err.Error(), "1 of 3 processes failed (2 shards and the sweep)") {
			t.Errorf("%s: run returned %v", mode, err)
		}
		if !strings.Contains(out, "[sweep] "+name) && !strings.Contains(out, "[sweep] --- FAIL: "+name) && !strings.Contains(out, "[sweep]     boom") {
			t.Errorf("%s: the sweep's own output is not shown:\n%s", mode, out)
		}
	}
}

// A good run shows the sweep as one status line and none of its chatter.
func TestTheSweepOfAGoodRunIsQuiet(t *testing.T) {
	self, _ := os.Executable()
	code, out := drive(t, "ok", "--count", "2", self)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if !strings.Contains(out, "sweep      ok  ") || !strings.Contains(out, "0 unlisted") {
		t.Errorf("no sweep status line:\n%s", out)
	}
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "[sweep]") {
			t.Errorf("the sweep printed on a clean run: %q", l)
		}
	}
}

// A listing so damaged that it has no test, one test, or fewer than --count
// ends in a refusal and runs nothing: it never reads as green.
func TestRunRefusesAnEmptyOrTinyListingWhoseNamesWereSwallowed(t *testing.T) {
	self, _ := os.Executable()
	dir := t.TempDir()
	t.Setenv("TESTSHARD_PIDDIR", dir)
	for _, c := range []struct {
		mode  string
		count string
		want  string
	}{
		{"swallowonly", "2", "no tests"},
		{"swallowone", "1", "at least 2"},
		{"swallowone", "2", "empty"},
		{"swallow", "9", "empty"},
	} {
		code, out := drive(t, c.mode, "--count", c.count, self)
		if code != 2 || !strings.Contains(out, c.want) {
			t.Errorf("%s --count %s: exit %d, want 2 with %q:\n%s", c.mode, c.count, code, c.want, out)
		}
	}
}

func TestRunDoesNotCountTextWithoutTheFramingMarker(t *testing.T) {
	self, _ := os.Executable()
	code, out := drive(t, "forged", "--count", "2", self)
	if code != 0 {
		t.Fatalf("a logged or re-run result line made the run red, exit %d:\n%s", code, out)
	}
}

func TestRunStartsEveryProcessThroughExec(t *testing.T) {
	self, _ := os.Executable()
	code, out := drive(t, "wrapped", "--count", "2", "--exec", self, self)
	if code != 0 || !strings.Contains(out, "7 tests in 2 shards") {
		t.Fatalf("with --exec: exit %d:\n%s", code, out)
	}
	code, out = drive(t, "wrapped", "--count", "2", self)
	if code != 2 || !strings.Contains(out, "listing the tests") {
		t.Fatalf("without --exec the binary must be started bare: exit %d:\n%s", code, out)
	}
}

// pids reads the processes the fake binary recorded in dir: kind is "shard" or
// "gc" (a grandchild of the shard).
func pids(t *testing.T, dir, kind string) []int {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(dir, kind+"-*"))
	var out []int
	for _, f := range files {
		n, err := strconv.Atoi(strings.TrimPrefix(filepath.Base(f), kind+"-"))
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, n)
	}
	return out
}

// killRecorded kills every process the fake binary recorded in dir.
func killRecorded(t *testing.T, dir string) {
	t.Helper()
	for _, kind := range []string{"shard", "gc"} {
		for _, pid := range pids(t, dir, kind) {
			if p, err := os.FindProcess(pid); err == nil {
				p.Kill()
			}
		}
	}
}

// waitGone fails unless every recorded process of kind has ended within 10 s.
func waitGone(t *testing.T, dir, kind string) {
	t.Helper()
	for _, pid := range pids(t, dir, kind) {
		gone := false
		for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			p, err := os.FindProcess(pid)
			if err != nil || p.Signal(syscall.Signal(0)) != nil {
				gone = true
				break
			}
		}
		if !gone {
			t.Errorf("%s process %d is still running", kind, pid)
			if p, err := os.FindProcess(pid); err == nil {
				p.Kill() // do not leave the survivor behind
			}
		}
	}
}

func setVar[T any](t *testing.T, p *T, v T) {
	old := *p
	*p = v
	t.Cleanup(func() { *p = old })
}

func TestTimeoutBoundsTheListingAndEveryShard(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("process groups")
	}
	self, _ := os.Executable()
	setVar(t, &grace, 200*time.Millisecond)
	dir := t.TempDir()
	t.Setenv("TESTSHARD_PIDDIR", dir)

	start := time.Now()
	code, out := drive(t, "hanglist", "--count", "2", "--timeout", "1s", self)
	if code != 2 || !strings.Contains(out, "listing the tests") || time.Since(start) > 20*time.Second {
		t.Errorf("a listing that hangs: exit %d after %v:\n%s", code, time.Since(start), out)
	}

	start = time.Now()
	code, out = drive(t, "hangrun", "--count", "2", "--timeout", "1s", self)
	if code != 1 || !strings.Contains(out, "after its -test.timeout, killed") || time.Since(start) > 20*time.Second {
		t.Errorf("shards that hang: exit %d after %v:\n%s", code, time.Since(start), out)
	}
	if len(pids(t, dir, "shard")) != 3 {
		t.Errorf("expected 3 processes (2 shards and the sweep) to have started, got %v", pids(t, dir, "shard"))
	}
	waitGone(t, dir, "shard")
	waitGone(t, dir, "gc") // the whole process group is killed, not just its leader
}

func TestCancellingTheRunStopsEveryShard(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("process groups")
	}
	self, _ := os.Executable()
	dir := t.TempDir()
	t.Setenv("TESTSHARD_PIDDIR", dir)
	t.Setenv("TESTSHARD_FAKE", "hangrun")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	t.Cleanup(func() { killRecorded(t, dir) }) // what a failed run left behind
	var out bytes.Buffer
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, &out, opts{count: 2, timeout: time.Hour}, self, nil)
	}()
	for end := time.Now().Add(20 * time.Second); len(pids(t, dir, "gc")) < 3 && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Error("a cancelled run reported success")
		}
	case <-time.After(20 * time.Second):
		t.Fatal("run did not return after its context was cancelled")
	}
	if len(pids(t, dir, "shard")) != 3 {
		t.Errorf("expected 3 processes (2 shards and the sweep) to have started, got %v", pids(t, dir, "shard"))
	}
	waitGone(t, dir, "shard")
	waitGone(t, dir, "gc")
}

func TestARunWaitsOnlyBrieflyForAChildHoldingItsOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("process groups")
	}
	self, _ := os.Executable()
	setVar(t, &waitDelay, 300*time.Millisecond)
	dir := t.TempDir()
	t.Setenv("TESTSHARD_PIDDIR", dir)
	t.Cleanup(func() { killRecorded(t, dir) }) // the children outlive the run by design
	start := time.Now()
	// The shards pass and exit at once, but each left a child that holds the
	// output pipe for 2 minutes.
	code, out := drive(t, "orphan", "--count", "2", self)
	if code != 1 || !strings.Contains(out, "WaitDelay") {
		t.Errorf("exit %d, want 1 naming WaitDelay:\n%s", code, out)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("waited %v for a child holding the pipe", d)
	}
}

func TestNoisy(t *testing.T) {
	for l, want := range map[string]bool{
		"=== RUN   TestA": true, "    --- PASS: TestA/x (0s)": true, "--- PASS: TestA (0s)": true,
		"=== PAUSE TestA": true, "=== CONT  TestA": true, "=== NAME  TestA": true,
		"--- FAIL: TestA (0s)": false, "--- SKIP: TestA (0s)": false, "    boom": false,
	} {
		if noisy(l) != want {
			t.Errorf("noisy(%q) = %v", l, !want)
		}
	}
}

// TestRealBinary runs the split over a really compiled test binary, which is
// what the fake cannot show: Example and Fuzz seed functions are listed, run
// and reported by go itself, a failing test fails its shard, and --dir is the
// directory relative testdata paths resolve in.
func TestRealBinary(t *testing.T) {
	if testing.Short() {
		t.Skip("compiles a test binary")
	}
	pkg, err := filepath.Abs(filepath.Join("testdata", "fixture"))
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "fixture.test")
	c := exec.Command("go", "test", "-c", "-o", bin, ".")
	c.Dir = pkg
	if b, err := c.CombinedOutput(); err != nil {
		t.Fatalf("go test -c: %v\n%s", err, b)
	}
	t.Setenv("TESTSHARD_FAKE", "")

	var out, errOut bytes.Buffer
	code := cli.Drive(RootCmd(), []string{"--count", "3", "--dir", pkg, bin}, &out, &errOut)
	if code != 0 {
		t.Fatalf("exit %d:\n%s%s", code, out.String(), errOut.String())
	}
	// 9 = TestOne, TestTwo, TestThree, TestSkipped, TestReadsData, TestÉté,
	// TestNoNewline, Example, FuzzSeed
	if !strings.Contains(out.String(), "9 tests in 3 shards") {
		t.Errorf("expected 9 tests (BenchmarkNothing excluded):\n%s", out.String())
	}

	t.Setenv("FIXTURE_FAIL", "TestThree")
	out.Reset()
	errOut.Reset()
	code = cli.Drive(RootCmd(), []string{"--count", "2", "--dir", pkg, bin}, &out, &errOut)
	if code != 1 || !strings.Contains(out.String(), "FAIL") {
		t.Errorf("a failing test: exit %d, want 1:\n%s", code, out.String())
	}

	// An init prints "BenchmarkSetup" with no newline: the listing glues it to
	// the first test, TestOne, which drops out of it, and TestOne fails. It
	// must not be a green lane.
	t.Setenv("FIXTURE_FAIL", "TestOne")
	t.Setenv("FIXTURE_GLUE", "1")
	out.Reset()
	errOut.Reset()
	code = cli.Drive(RootCmd(), []string{"--count", "2", "--dir", pkg, bin}, &out, &errOut)
	if code != 1 || !strings.Contains(out.String(), "ran but is not in the test list (the listing lost its name): TestOne") {
		t.Errorf("a swallowed failing test: exit %d, want 1 naming TestOne:\n%s", code, out.String())
	}
	if !strings.Contains(out.String(), "8 tests in 2 shards") {
		t.Errorf("expected the 8 listed tests:\n%s", out.String())
	}
	// Passing, it is still reported: a test nobody listed is not proven.
	t.Setenv("FIXTURE_FAIL", "")
	out.Reset()
	errOut.Reset()
	code = cli.Drive(RootCmd(), []string{"--count", "2", "--dir", pkg, bin}, &out, &errOut)
	if code != 1 || !strings.Contains(out.String(), "not in the test list (the listing lost its name): TestOne") {
		t.Errorf("a swallowed passing test: exit %d, want 1 naming TestOne:\n%s", code, out.String())
	}
}

// Every framed result on a line is read: a forged PASS before the real FAIL
// must not hide it.
func TestNoteReadsEveryResultOnALine(t *testing.T) {
	got := newVerdicts()
	got.note("\x16--- PASS: TestD (0.00s) \x16--- FAIL: TestD (0.00s)")
	if !got.failed["TestD"] || got.n["TestD"] != 2 {
		t.Fatalf("a FAIL after a PASS on one line was lost: n=%v failed=%v", got.n, got.failed)
	}
	got = newVerdicts()
	got.note("\x16--- FAIL: TestD (0.00s) \x16--- PASS: TestD (0.00s)")
	if !got.failed["TestD"] {
		t.Fatalf("a FAIL before a PASS on one line was lost: %v", got.failed)
	}
}

func TestRunIsRedWhenARealFailFollowsAForgedPassOnOneLine(t *testing.T) {
	self, _ := os.Executable()
	code, out := drive(t, "forgedfail", "--count", "2", self)
	if code != 1 || !strings.Contains(out, "reported --- FAIL: TestD") {
		t.Fatalf("exit %d, want 1 naming TestD:\n%s", code, out)
	}
}

// A lost test that began and ended the process green printed no result: the
// sweep still sees that it ran.
func TestRunIsRedWhenALostTestEndedTheSweepWithoutAResult(t *testing.T) {
	self, _ := os.Executable()
	code, out := drive(t, "swallowexit", "--count", "2", self)
	if code != 1 || !strings.Contains(out, "ran but is not in the test list (the listing lost its name): TestA") {
		t.Fatalf("exit %d, want 1 naming TestA:\n%s", code, out)
	}
}

// The shape of the miss: the last test of a shard runs itself as a test2json
// child on the inherited stdout and ends the process with exit 0. The child's
// framed lines are the only result the name has, so without a count of the
// starts the shard is green with the parent's own result missing.
func TestRunIsRedWhenAShardsLastTestRanItselfAsAChildAndExited(t *testing.T) {
	self, _ := os.Executable()
	code, out := drive(t, "childlast", "--count", "2", self)
	if code != 1 {
		t.Fatalf("exit %d, want 1:\n%s", code, out)
	}
	// Shard 1 is TestA TestC TestE FuzzG, shard 2 TestB TestD ExampleF.
	for _, w := range []string{"shard 1/2: began 2 times: FuzzG", "shard 2/2: began 2 times: ExampleF"} {
		if !strings.Contains(out, w) {
			t.Errorf("missing %q in\n%s", w, out)
		}
	}
	if strings.Contains(out, "began 2 times: TestA") || strings.Contains(out, "began 2 times: TestB") {
		t.Errorf("a test that ran once was reported:\n%s", out)
	}
}

func TestRunIsRedWhenATestRanItselfAsAChildAndWentOn(t *testing.T) {
	self, _ := os.Executable()
	code, out := drive(t, "childnotlast", "--count", "2", self)
	if code != 1 || !strings.Contains(out, "began 2 times: TestA") || !strings.Contains(out, "ran 2 times: TestA") {
		t.Fatalf("exit %d, want 1 naming TestA twice:\n%s", code, out)
	}
}

func TestRunIsRedWhenTheLastTestRanAnotherTestOfItsShardAsAChild(t *testing.T) {
	self, _ := os.Executable()
	code, out := drive(t, "childother", "--count", "2", self)
	if code != 1 || !strings.Contains(out, "assigned but no result: FuzzG") || !strings.Contains(out, "ran 2 times: TestA") {
		t.Fatalf("exit %d, want 1 naming FuzzG and TestA:\n%s", code, out)
	}
}

// -test.count and several -test.cpu values are what would make a name begin
// twice on purpose: both are refused before anything runs, and one -test.cpu
// value does not repeat a name.
func TestRunRefusesWhatWouldRepeatANameOnPurpose(t *testing.T) {
	self, _ := os.Executable()
	for _, a := range [][]string{{"-test.count=2"}, {"-test.count", "2"}, {"-test.cpu=1,2"}} {
		code, out := drive(t, "ok", append([]string{"--count", "2", self}, a...)...)
		if code != 2 || !strings.Contains(out, "refused") {
			t.Errorf("%v: exit %d, want 2 refused:\n%s", a, code, out)
		}
	}
	code, out := drive(t, "ok", "--count", "2", self, "-test.cpu=2")
	if code != 0 {
		t.Fatalf("one -test.cpu value: exit %d, want 0:\n%s", code, out)
	}
}

func TestProveReadsHowManyTimesATestBegan(t *testing.T) {
	got := newVerdicts()
	for _, l := range []string{
		"\x16=== RUN   TestA", "\x16--- PASS: TestA (0.00s)",
		"\x16=== RUN   TestB", "\x16=== RUN   TestB", "\x16--- PASS: TestB (0.00s)",
		"\x16=== RUN   TestB/sub", "\x16=== RUN   TestB/sub",
		"\x16=== RUN   TestC", "\x16=== RUN   TestC", "\x16=== RUN   TestC", "\x16--- PASS: TestC (0.00s)",
		"=== RUN   TestA", "    x_test.go:1: === RUN   TestA",
	} {
		got.note(l)
	}
	want := []string{"began 2 times: TestB", "began 3 times: TestC"}
	if bad := prove([]string{"TestA", "TestB", "TestC"}, got); !reflect.DeepEqual(bad, want) {
		t.Fatalf("got %q, want %q", bad, want)
	}
	if bad := proveUnlisted(got); len(bad) != 3 {
		t.Fatalf("the sweep names each started test once: %q", bad)
	}
}

// The signals reach the real program, not a context: this test binary stands
// in for testshard (TESTSHARD_AS_CLI), the shards hang with a grandchild each,
// and a real signal must end testshard AND every process it started.
func TestASignalToTheProgramStopsEveryShard(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("process groups and signals")
	}
	self, _ := os.Executable()
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT} {
		t.Run(sig.String(), func(t *testing.T) {
			dir := t.TempDir()
			c := exec.Command(self, "--count", "2", "--timeout", "1h", self)
			c.Env = append(os.Environ(), "TESTSHARD_AS_CLI=1", "TESTSHARD_FAKE=hangrun", "TESTSHARD_PIDDIR="+dir)
			if err := c.Start(); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- c.Wait() }()
			t.Cleanup(func() {
				c.Process.Kill() // a no-op once it has gone
				killRecorded(t, dir)
			})
			for end := time.Now().Add(20 * time.Second); len(pids(t, dir, "gc")) < 3 && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			}
			if len(pids(t, dir, "gc")) < 3 {
				t.Fatalf("the shards did not start: %v", pids(t, dir, "gc"))
			}
			if err := c.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				if err == nil {
					t.Error("testshard exited 0 after a signal")
				}
			case <-time.After(30 * time.Second):
				t.Fatalf("testshard did not stop after %v", sig)
			}
			waitGone(t, dir, "shard")
			waitGone(t, dir, "gc")
		})
	}
}

func TestProveUnlisted(t *testing.T) {
	got := newVerdicts()
	if bad := proveUnlisted(got); len(bad) != 0 {
		t.Fatalf("nothing ran, yet %v", bad)
	}
	got.note("\x16=== RUN   TestStarted")
	got.note("\x16=== RUN   TestStarted/sub")
	if bad := strings.Join(proveUnlisted(got), "\n"); !strings.Contains(bad, "the listing lost its name): TestStarted") || strings.Contains(bad, "sub") {
		t.Fatalf("a test that began without a result: %q", bad)
	}
	got = newVerdicts()
	got.note("\x16--- PASS: TestX (0.00s)")
	got.note("\x16--- FAIL: TestY (0.00s)")
	got.note("    \x16--- PASS: TestX/sub (0.00s)")
	bad := strings.Join(proveUnlisted(got), "\n")
	for _, w := range []string{"the listing lost its name): TestX", "the listing lost its name): TestY", "reported --- FAIL: TestY"} {
		if !strings.Contains(bad, w) {
			t.Errorf("missing %q in\n%s", w, bad)
		}
	}
	if strings.Contains(bad, "sub") || strings.Contains(bad, "FAIL: TestX") {
		t.Errorf("a subtest or a passing test was misreported:\n%s", bad)
	}
}

func TestQuietSweep(t *testing.T) {
	for l, want := range map[string]bool{
		"PASS": true, "testing: warning: no tests to run": true,
		"FAIL": false, "panic: boom": false, "--- FAIL: TestX (0.00s)": false, "PASS: x": false,
	} {
		if quietSweep(l) != want {
			t.Errorf("quietSweep(%q) = %v", l, !want)
		}
	}
}

func TestMainStartsTheRealCommand(t *testing.T) {
	if RootCmd().Use == "" || RootCmd().Flags().Lookup("count") == nil {
		t.Fatal("RootCmd lost its shape")
	}
	if d := RootCmd().Flags().Lookup("timeout").DefValue; d != (30 * time.Minute).String() {
		t.Fatalf("default per-process timeout %s, want 30m0s", d)
	}
}
