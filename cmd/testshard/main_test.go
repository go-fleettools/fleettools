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
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/go-fleettools/fleettools/internal/cli"
)

// TestMain lets this test binary stand in for a package's compiled test binary:
// with TESTSHARD_FAKE set it answers -test.list and -test.run the way one does.
func TestMain(m *testing.M) {
	if mode := os.Getenv("TESTSHARD_FAKE"); mode != "" {
		os.Exit(fakeBinary(mode, os.Args[1:]))
	}
	os.Exit(m.Run())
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
	if flag("-test.list") != "" {
		if mode == "empty" {
			return 0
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
			fmt.Println(n)
		}
		fmt.Println("BenchmarkX")
		if mode == "dup" {
			fmt.Println("TestA")
		}
		return 0
	}
	re := regexp.MustCompile(flag("-test.run"))
	code := 0
	for _, n := range append(fakeNames, "BenchmarkX") {
		if !re.MatchString(n) || strings.HasPrefix(n, "Benchmark") {
			continue
		}
		fmt.Printf("=== RUN   %s\n", n)
		switch {
		case mode == "drop" && n == "TestC":
			continue
		case mode == "fail" && n == "TestD":
			fmt.Printf("--- FAIL: %s (0.00s)\n    boom\n", n)
			code = 1
			continue
		case mode == "extra" && n == "TestA":
			fmt.Println("--- PASS: TestZ (0.00s)")
		case mode == "twice" && n == "TestB":
			fmt.Println("--- PASS: TestB (0.00s)")
		}
		fmt.Printf("--- PASS: %s (0.00s)\n    --- PASS: %s/sub (0.00s)\n", n, n)
	}
	if mode == "timeout" {
		fmt.Println("args:", strings.Join(args, " "))
	}
	return code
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
			t.Errorf("partition(%v, %d) = %v, want %q", c.names, c.n, err, c.want)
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
	for _, a := range []string{"-test.run", "--test.run=X", "-test.skip=Y", "-test.list", "-test.bench=.", "-test.fuzz=F", "-test.count=2",
		"-test.v", "-test.timeout=1m", "-test.coverprofile=c.out", "-test.cpuprofile", "-test.memprofile=m", "-test.blockprofile=b",
		"-test.mutexprofile=m", "-test.trace=t", "-test.testlogfile=l"} {
		if checkPassthrough([]string{a}) == nil {
			t.Errorf("%s was accepted", a)
		}
	}
	if err := checkPassthrough([]string{"-test.short", "-test.parallel=2", "positional"}); err != nil {
		t.Errorf("harmless flags refused: %v", err)
	}
}

func TestProve(t *testing.T) {
	got := verdicts{}
	for _, l := range []string{
		"--- PASS: TestA (0.00s)", "    --- PASS: TestA/sub (0.00s)", "--- SKIP: TestB (0.00s)",
		"--- FAIL: TestC/sub (0.00s)", "--- PASS: TestB (0.00s)", "--- PASS: TestX (0.01s)",
		"not a result line", "partial output--- PASS: TestÉté (0.00s)",
	} {
		got.note(l)
	}
	bad := strings.Join(prove([]string{"TestA", "TestB", "TestC", "TestÉté"}, got), "\n")
	if strings.Contains(bad, "TestÉté") {
		t.Errorf("a result glued to unterminated output was missed:\n%s", bad)
	}
	for _, w := range []string{"assigned but no result: TestC", "ran 2 times: TestB", "not assigned to this shard: TestX"} {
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
		"drop":  "assigned but no result: TestC",
		"fail":  "shard",
		"twice": "ran 2 times: TestB",
		"extra": "not assigned to this shard: TestZ",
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
		for _, w := range []string{"-test.v", "-test.timeout 7m0s", "-test.short", "-test.run ^("} {
			if !strings.Contains(line, w) {
				t.Errorf("shard %d lacks %q in %q", i, w, line)
			}
		}
	}
}

func TestLineWriterKeepsAnUnterminatedLine(t *testing.T) {
	var got []string
	w := &lineWriter{f: func(l string) { got = append(got, l) }}
	fmt.Fprint(w, "one\ntw")
	fmt.Fprint(w, "o\nthree")
	w.flush()
	if !reflect.DeepEqual(got, []string{"one", "two", "three"}) {
		t.Fatalf("got %q", got)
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
}

func TestMainStartsTheRealCommand(t *testing.T) {
	if RootCmd().Use == "" || RootCmd().Flags().Lookup("count") == nil {
		t.Fatal("RootCmd lost its shape")
	}
	if d := RootCmd().Flags().Lookup("timeout").DefValue; d != (30 * time.Minute).String() {
		t.Fatalf("default per-process timeout %s, want 30m0s", d)
	}
}
