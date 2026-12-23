// testshard runs one compiled Go test binary as several processes, each over a
// disjoint set of its top-level tests, and refuses to call the run green unless
// the shards together ran every test exactly once.
//
//	go test -c -o engine.test .
//	testshard --count 4 --exec qemu-riscv64 engine.test -test.short
//
// It exists for suites that are serial by construction (no t.Parallel) and run
// on a machine with several cores through an emulator, where one process uses
// about one of them.
package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/go-fleettools/fleettools/internal/cli"
	"github.com/go-fleettools/fleettools/internal/fleet"
	"github.com/spf13/cobra"
)

const longHelp = `Runs a compiled test binary as --count processes over disjoint sets of its
top-level tests, then proves the partition.

    go test -c -o engine.test .
    testshard --count 4 --exec qemu-riscv64 engine.test -test.short

The names come from the binary itself (-test.list), so Test, Fuzz (the seed
corpus) and Example functions are all included; Benchmark functions are not,
because go test does not run them without -bench. They are dealt round-robin
in the order the binary lists them, so tests that sit together in a file (and
so tend to cost alike) land in different shards. Each process gets
-test.run '^(A|B|...)$', -test.v=test2json, -test.paniconexit0 and
-test.timeout (--timeout, default 30m, PER PROCESS); the arguments after the
binary are passed on to every process. --timeout also bounds the whole
process, listing run included: one that has not exited a minute after the
binary's own timeout is killed with its process group (a hang in TestMain or
in the emulator is not covered by -test.timeout). SIGINT and SIGTERM to
testshard stop every process the same way, and so do SIGHUP and SIGQUIT on
unix, where each process has its own process group and the kill reaches the
whole group (elsewhere only the process itself is killed). A signal that was
ignored when testshard started stays ignored, for SIGHUP (nohup) and SIGINT
only: the Go runtime reports no other inherited ignore, so SIGTERM and SIGQUIT
always stop the run.
The working directory is --dir (default: the current one), the directory go
test would have used, so testdata/ paths keep working.

⛔ THE PARTITION IS PROVEN, NOT ASSUMED. Every shard's -test.v output is read
back and each top-level "--- PASS|FAIL|SKIP: Name" line that the testing
package itself framed (a 0x16 marker, which -test.v=test2json adds and which
a plain t.Log or a child binary run with plain -test.v does not carry) is
counted, every result on a line. The run
fails when a test was assigned and printed no result, ran twice, or ran in a
shard it was not assigned to; when ANY test reported FAIL, whatever the exit
status of its process; when a shard exited non-zero; when a shard would be
empty (--count larger than the number of tests); and when the binary lists no
tests at all, because a lane that ran nothing must not look green.

⚠ Flags that change WHICH tests run are refused (-test.run, -test.skip,
-test.list, -test.bench, -test.fuzz, -test.count): they would make the
partition unprovable. So are -test.v, -test.paniconexit0 and -test.timeout
(testshard sets them;
use --timeout) and the flags that write one output file
(-test.coverprofile, -test.cpuprofile, -test.memprofile, -test.blockprofile,
-test.mutexprofile, -test.trace, -test.testlogfile): every process would write
the same path. -test.cpu with several values is refused too: it runs every
test once per value. Anything else (-test.short, ...) is passed through.

⚠ Every line of the test list must be a Test, Fuzz, Example or Benchmark name;
any other line (an init or TestMain that prints) exits 2, because a test the
parser did not recognise would silently run in no shard. Text printed WITHOUT
a newline that ends in "Benchmark..." glues to the first name and reads as a
Benchmark, which cannot be told from the list alone, so one more process, the
SWEEP, runs every test the listing does NOT name (-test.skip '^(every listed
name)$', no -test.run; no Benchmark runs without -bench). A test that prints a
result there ran in no shard: the run is RED and names it ("ran but is not in
the test list"), whether it passed or not. The -test.skip pattern holds every
name, so it is refused (exit 2) above 100000 bytes.

⚠ SHARDS RUN AT THE SAME TIME IN THE SAME DIRECTORY. TestMain and every init
run in EACH process, so a fixture they create at a fixed path, a fixed port,
or state one test leaves for the next one collides or breaks. Two different
tests that write the same fixed path can collide. t.TempDir() is safe.

A test name must also BEGIN once: the framed "=== RUN" lines are counted too.
A child test binary that a test runs with -test.v=test2json on the inherited
stdout frames its lines exactly as the testing package does, and cannot be
told apart, but it begins a name the shard already began; so when the last
test of a shard re-runs itself that way and ends the process with
syscall.Exit(0), the child's result is the only one the name has and the run
is RED ("began 2 times"). -test.count and several -test.cpu values, the only
ways to begin a name twice on purpose, are refused.

⚠ A passing test that re-runs itself with the parent's own -test.v=test2json
(for example a crash test that expects the child to die), or that logs the
output of such a child, is RED too: it cannot be told from the case above.
Give the child plain -test.v or none. A child started with a fresh
exec.Command(os.Args[0], "-test.run=...") is not affected.

⚠ Outside the guarantee: the testing package marks only its own framing
lines, so a test that writes the marker bytes to the raw stdout itself (or
whose t.Log text contains them) can forge a result line, and the run cannot
tell it from the real one. A child that frames results for tests the shard
never reached is NOT caught when the test that ran it also reports its own
result.

Output: each line of every shard is printed with a "[k/N] " prefix as it
arrives, minus the "=== RUN" and "--- PASS" chatter that -test.v adds (--raw
keeps it), then one line per shard with its test count and wall time.

Exit status: 0 every shard passed and the partition is proven; 1 a shard
failed or the partition did not hold; 2 it could not decide (no binary, no
tests, unusable flags).`

type opts struct {
	count   int
	exec    string
	timeout time.Duration
	dir     string
	raw     bool
}

func main() {
	fleet.WarnIfStale(os.Stderr)
	cli.Run(RootCmd())
}

// RootCmd builds the command. Tests drive it through cli.Drive.
func RootCmd() *cobra.Command {
	var o opts
	c := cli.New("testshard --count N [flags] TESTBINARY [test flags...]",
		"Run one Go test binary as N processes over disjoint tests, and prove the split", longHelp)
	c.Flags().SetInterspersed(false)
	c.Flags().IntVar(&o.count, "count", 0, "number of processes (required, at least 2)")
	c.Flags().StringVar(&o.exec, "exec", "", "program that runs the binary, as go test -exec (an emulator); split on spaces")
	c.Flags().DurationVar(&o.timeout, "timeout", 30*time.Minute, "-test.timeout of EACH process")
	c.Flags().StringVar(&o.dir, "dir", "", "working directory of the processes (default: the current one)")
	c.Flags().BoolVar(&o.raw, "raw", false, "print every line, including === RUN and --- PASS")
	c.RunE = func(cmd *cobra.Command, args []string) error {
		if len(args) == 0 {
			return cli.Unanswerable("usage: testshard --count N [flags] TESTBINARY [test flags...]")
		}
		ctx, stop := stopContext(context.Background(), watched(stopSignals(), signal.Ignored))
		defer stop()
		return run(ctx, cli.Out(cmd), o, args[0], args[1:])
	}
	return c
}

// watched is the part of all that is not ignored: a signal that was ignored
// when the program started (SIGHUP under nohup) must stay ignored, and
// registering it would make the program die on it. all is read before
// anything registers, because a registered signal is no longer ignored.
func watched(all []os.Signal, ignored func(os.Signal) bool) []os.Signal {
	var out []os.Signal
	for _, s := range all {
		if !ignored(s) {
			out = append(out, s)
		}
	}
	return out
}

// stopContext is cancelled by one of sigs. With none, it is cancelled by
// nothing but its stop function: signal.NotifyContext with an empty list
// would watch EVERY signal.
func stopContext(parent context.Context, sigs []os.Signal) (context.Context, context.CancelFunc) {
	if len(sigs) == 0 {
		return context.WithCancel(parent)
	}
	return signal.NotifyContext(parent, sigs...)
}

// refused are the test flags that change which tests run.
var refused = map[string]bool{
	"test.run": true, "test.skip": true, "test.list": true,
	"test.bench": true, "test.fuzz": true, "test.count": true,
	// testshard sets these itself; a second value would override its own.
	"test.v": true, "test.timeout": true, "test.paniconexit0": true,
	// Every process would write the same file.
	"test.coverprofile": true, "test.cpuprofile": true, "test.memprofile": true,
	"test.blockprofile": true, "test.mutexprofile": true, "test.trace": true,
	"test.testlogfile": true,
}

// checkPassthrough refuses a flag that would make the partition unprovable.
func checkPassthrough(args []string) error {
	for i, a := range args {
		if !strings.HasPrefix(a, "-") {
			continue
		}
		name, value, hasValue := strings.Cut(strings.TrimLeft(a, "-"), "=")
		if refused[name] {
			return fmt.Errorf("%s is refused: it changes which tests run, is set by testshard itself (-test.v, -test.paniconexit0, --timeout), or would make every process write one file", a)
		}
		if name == "test.cpu" {
			if !hasValue && i+1 < len(args) {
				value = args[i+1]
			}
			if strings.Contains(value, ",") {
				return fmt.Errorf("%s is refused: several -test.cpu values run every test once per value, which testshard cannot prove", a)
			}
		}
	}
	return nil
}

// isName reports whether s is prefix alone or prefix followed by an identifier
// whose first rune is not lower case: go's own rule (testing's isTest), with
// Unicode letters and digits.
func isName(s, prefix string) bool {
	rest, ok := strings.CutPrefix(s, prefix)
	if !ok {
		return false
	}
	// An empty rest (the bare prefix) is a name: DecodeRuneInString gives
	// RuneError, which is not lower case, and the loop below has nothing to refuse.
	if r, _ := utf8.DecodeRuneInString(rest); unicode.IsLower(r) {
		return false
	}
	for _, r := range rest {
		if r != '_' && !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

// parseList reads `-test.list .` output: one name per line. Benchmarks are
// dropped. Any other non-empty line that is not a Test, Fuzz or Example name
// is an error, because a test the parser did not recognise would be assigned
// to no shard and nothing would report it. A repeated name is an error too,
// because it could not be proven.
func parseList(out string) ([]string, error) {
	seen := map[string]bool{}
	var names []string
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimSpace(l)
		if l == "" || isName(l, "Benchmark") {
			continue
		}
		if !isName(l, "Test") && !isName(l, "Fuzz") && !isName(l, "Example") {
			return nil, fmt.Errorf("the test list holds a line that is not a test name (output of an init or TestMain?): %q", l)
		}
		if seen[l] {
			return nil, fmt.Errorf("%s is listed twice", l)
		}
		seen[l] = true
		names = append(names, l)
	}
	return names, nil
}

// partition deals names round-robin into count shards.
func partition(names []string, count int) ([][]string, error) {
	if count < 2 {
		return nil, fmt.Errorf("--count %d: a split needs at least 2 processes", count)
	}
	if len(names) == 0 {
		return nil, errors.New("the binary lists no tests: nothing to run, which must not look green")
	}
	if count > len(names) {
		return nil, fmt.Errorf("--count %d is larger than the %d tests: a shard would be empty", count, len(names))
	}
	shards := make([][]string, count)
	for i, n := range names {
		shards[i%count] = append(shards[i%count], n)
	}
	return shards, nil
}

// pattern is the -test.run regexp selecting exactly names.
func pattern(names []string) string {
	q := make([]string, len(names))
	for i, n := range names {
		q[i] = regexp.QuoteMeta(n)
	}
	return "^(" + strings.Join(q, "|") + ")$"
}

// maxArg is below Linux's per-argument limit (128 KiB) with room to spare.
const maxArg = 100000

// grace is how long a process may outlive its own -test.timeout before it is
// killed: a hang in TestMain or in an emulator is not covered by that flag.
// go test adds the same minute.
var grace = time.Minute

// waitDelay is how long after a process exits its output pipe may stay open
// (a child that inherited it) before the run stops waiting.
var waitDelay = 10 * time.Second

// marker is the byte -test.v=test2json puts before the testing package's own
// framing lines, mid-line too, and escapes in everything a test prints.
const marker = "\x16"

// resultRE is anchored to the marker, not to the line start: a test that
// prints without a final newline puts its own "--- PASS" mid-line, but text
// that merely looks like a result (t.Log, a re-run child) has no marker.
var resultRE = regexp.MustCompile(marker + `--- (PASS|FAIL|SKIP): (\S+) \(`)

// unmark removes the test2json markers (framing 0x16, error begin 0x0f, error
// end 0x0e) from a line meant for a human.
var unmark = strings.NewReplacer("\x16", "", "\x0f", "", "\x0e", "")

// verdicts counts the top-level result lines of one shard's output, and keeps
// the names that reported FAIL.
type verdicts struct {
	n       map[string]int
	failed  map[string]bool
	started map[string]int // framed "=== RUN" lines per top-level name
}

func newVerdicts() verdicts {
	return verdicts{n: map[string]int{}, failed: map[string]bool{}, started: map[string]int{}}
}

// startRE is the framed "=== RUN" line of a test that began.
var startRE = regexp.MustCompile(marker + `=== RUN +(\S+)`)

// note reads EVERY framed result and start on the line, not the first: two
// can share a line (output without a final newline), and a FAIL anywhere on
// it must win over a PASS before it.
func (v verdicts) note(line string) {
	for _, m := range resultRE.FindAllStringSubmatch(line, -1) {
		if strings.Contains(m[2], "/") {
			continue
		}
		v.n[m[2]]++
		if m[1] == "FAIL" {
			v.failed[m[2]] = true
		}
	}
	for _, m := range startRE.FindAllStringSubmatch(line, -1) {
		if !strings.Contains(m[1], "/") {
			v.started[m[1]]++
		}
	}
}

// prove compares what a shard was assigned with what it printed a result for.
func prove(assigned []string, got verdicts) []string {
	var bad []string
	want := map[string]bool{}
	for _, n := range assigned {
		want[n] = true
		switch c := got.n[n]; {
		case c == 0:
			bad = append(bad, "assigned but no result: "+n)
		case c > 1:
			bad = append(bad, fmt.Sprintf("ran %d times: %s", c, n))
		}
		// A name testshard runs once begins once (-test.count and several
		// -test.cpu values are refused): a second "=== RUN" is a child test2json
		// binary framing on the inherited stdout, whose result may be the only
		// one the name has, the parent having ended the process green.
		if b := got.started[n]; b > 1 {
			bad = append(bad, fmt.Sprintf("began %d times: %s", b, n))
		}
	}
	for n := range got.n {
		if !want[n] {
			bad = append(bad, "ran but not assigned to this shard: "+n)
		}
	}
	for n := range got.failed {
		bad = append(bad, "reported --- FAIL: "+n)
	}
	sort.Strings(bad)
	return bad
}

// lineWriter hands whole lines to f, one at a time.
type lineWriter struct {
	mu  sync.Mutex
	buf []byte
	f   func(string)
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, p...)
	for {
		i := bytes.IndexByte(w.buf, '\n')
		if i < 0 {
			return len(p), nil
		}
		w.f(string(w.buf[:i]))
		w.buf = w.buf[i+1:]
	}
}

func (w *lineWriter) flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.buf) > 0 {
		w.f(string(w.buf))
		w.buf = nil
	}
}

// command builds the process for the binary with its arguments.
// argv always holds bin, so it is never empty.
func command(ctx context.Context, o opts, bin string, args ...string) *exec.Cmd {
	argv := append(strings.Fields(o.exec), bin)
	argv = append(argv, args...)
	c := exec.CommandContext(ctx, argv[0], argv[1:]...)
	c.Dir = o.dir
	c.WaitDelay = waitDelay
	ownGroup(c)
	return c
}

// noisy lines are what -test.v adds to a run that went well.
func noisy(l string) bool {
	t := strings.TrimLeft(l, " ")
	return strings.HasPrefix(t, "=== RUN") || strings.HasPrefix(t, "=== PAUSE") ||
		strings.HasPrefix(t, "=== CONT") || strings.HasPrefix(t, "=== NAME") ||
		strings.HasPrefix(t, "--- PASS")
}

type shardResult struct {
	assigned []string
	got      verdicts
	elapsed  time.Duration
	err      error
	problems []string
}

func run(ctx context.Context, out io.Writer, o opts, bin string, extra []string) error {
	if o.count < 2 {
		return cli.Unanswerable("--count %d: give the number of processes, at least 2", o.count)
	}
	if o.timeout <= 0 {
		return cli.Unanswerable("--timeout must be positive")
	}
	if err := checkPassthrough(extra); err != nil {
		return cli.Unanswerable("%v", err)
	}
	if abs, err := filepath.Abs(bin); err == nil {
		bin = abs // --dir changes the working directory, not what bin names
	}
	lctx, lcancel := context.WithTimeout(ctx, o.timeout+grace)
	defer lcancel()
	lc := command(lctx, o, bin, "-test.list", ".")
	var lout, lerr bytes.Buffer
	lc.Stdout, lc.Stderr = &lout, &lerr
	if err := lc.Run(); err != nil {
		return cli.Unanswerable("listing the tests of %s: %v\n%s", bin, err, lerr.String())
	}
	names, err := parseList(lout.String())
	if err != nil {
		return cli.Unanswerable("%v", err)
	}
	shards, err := partition(names, o.count)
	if err != nil {
		return cli.Unanswerable("%v", err)
	}
	for i, s := range shards {
		if len(pattern(s)) > maxArg {
			return cli.Unanswerable("shard %d/%d: its -test.run pattern would be %d bytes, too long for one argument; raise --count", i+1, o.count, len(pattern(s)))
		}
	}

	if len(pattern(names)) > maxArg {
		return cli.Unanswerable("the list of all %d test names is %d bytes, too long for the one -test.skip argument of the sweep", len(names), len(pattern(names)))
	}

	var omu sync.Mutex
	// One process per shard, then the sweep: it skips every listed name and so
	// runs whatever the listing lost.
	res := make([]shardResult, len(shards)+1)
	var wg sync.WaitGroup
	start := time.Now()
	for i := range res {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			r := &res[i]
			sweep := i == len(shards)
			prefix := fmt.Sprintf("[%d/%d] ", i+1, len(shards))
			sel := []string{"-test.skip", pattern(names)}
			if sweep {
				prefix = "[sweep] "
				r.got = newVerdicts()
			} else {
				r.assigned, r.got = shards[i], newVerdicts()
				sel = []string{"-test.run", pattern(shards[i])}
			}
			args := append(append(sel, "-test.v=test2json",
				"-test.paniconexit0", "-test.timeout", o.timeout.String()), extra...)
			sctx, scancel := context.WithTimeout(ctx, o.timeout+grace)
			defer scancel()
			c := command(sctx, o, bin, args...)
			w := &lineWriter{f: func(l string) {
				r.got.note(l)
				l = unmark.Replace(l)
				if o.raw || !(noisy(l) || sweep && quietSweep(l)) {
					omu.Lock()
					fmt.Fprintln(out, prefix+l)
					omu.Unlock()
				}
			}}
			c.Stdout, c.Stderr = w, w
			t0 := time.Now()
			r.err = c.Run()
			if r.err != nil && errors.Is(sctx.Err(), context.DeadlineExceeded) {
				r.err = fmt.Errorf("still running %v after its -test.timeout, killed: %w", grace, r.err)
			}
			w.flush()
			r.elapsed = time.Since(t0)
			if sweep {
				r.problems = proveUnlisted(r.got)
			} else {
				r.problems = prove(r.assigned, r.got)
			}
		}(i)
	}
	wg.Wait()

	failed := 0
	var sum time.Duration
	for i, r := range res {
		sum += r.elapsed
		who := fmt.Sprintf("shard %d/%d", i+1, len(shards))
		count := fmt.Sprintf("%5d tests", len(r.assigned))
		if i == len(shards) {
			who = "sweep    "
			count = fmt.Sprintf("%5d unlisted", len(r.got.n))
		}
		status := "ok"
		if r.err != nil || len(r.problems) > 0 {
			status = "FAIL"
			failed++
		}
		fmt.Fprintf(out, "testshard: %s  %-4s  %s  %v\n", who, status, count, r.elapsed.Round(time.Millisecond))
		if r.err != nil {
			fmt.Fprintf(out, "testshard: %s: %v\n", strings.TrimSpace(who), r.err)
		}
		for _, p := range r.problems {
			fmt.Fprintf(out, "testshard: %s: %s\n", strings.TrimSpace(who), p)
		}
	}
	fmt.Fprintf(out, "testshard: %d tests in %d shards, wall %v, processes added up %v\n",
		len(names), len(shards), time.Since(start).Round(time.Millisecond), sum.Round(time.Millisecond))
	if failed > 0 {
		return cli.Found("%d of %d processes failed (%d shards and the sweep)", failed, len(res), len(shards))
	}
	return nil
}

// quietSweep lines are what the sweep prints when it has nothing to report.
func quietSweep(l string) bool {
	return l == "PASS" || strings.HasPrefix(l, "testing: warning: no tests to run")
}

// proveUnlisted judges the sweep, which skips every listed name: a test that
// printed a result there was not in the listing (an init or TestMain printed
// text without a newline that swallowed its name), so it ran in no shard.
// That is a red run, never a silent one.
func proveUnlisted(got verdicts) []string {
	var bad []string
	lost := map[string]bool{}
	for n := range got.n {
		lost[n] = true
	}
	// A test that began and printed no result (it ended the process with
	// os.Exit(0)) ran just the same.
	for n := range got.started {
		lost[n] = true
	}
	for n := range lost {
		bad = append(bad, "ran but is not in the test list (the listing lost its name): "+n)
	}
	for n := range got.failed {
		bad = append(bad, "reported --- FAIL: "+n)
	}
	sort.Strings(bad)
	return bad
}
