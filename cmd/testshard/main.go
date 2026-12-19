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
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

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
-test.run '^(A|B|...)$', -test.v and -test.timeout (--timeout, default 30m,
PER PROCESS); the arguments after the binary are passed on to every process.
The working directory is --dir (default: the current one), the directory go
test would have used, so testdata/ paths keep working.

⛔ THE PARTITION IS PROVEN, NOT ASSUMED. Every shard's -test.v output is read
back and each top-level "--- PASS|FAIL|SKIP: Name" line is counted. The run
fails when a test was assigned and printed no result, ran twice, or ran in a
shard it was not assigned to; when a shard exited non-zero; when a shard
would be empty (--count larger than the number of tests); and when the binary
lists no tests at all, because a lane that ran nothing must not look green.

⚠ Flags that change WHICH tests run are refused (-test.run, -test.skip,
-test.list, -test.bench, -test.fuzz, -test.count): they would make the
partition unprovable. Anything else (-test.short, -test.timeout is set by
--timeout) is passed through.

⚠ SHARDS RUN AT THE SAME TIME IN THE SAME DIRECTORY. A test that writes a fixed
path (a file in the package directory, a name under /tmp) can collide with the
same test of another shard only if it is the same test, which cannot happen,
but two DIFFERENT tests that share a file can. t.TempDir() is safe.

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
		return run(context.Background(), cli.Out(cmd), o, args[0], args[1:])
	}
	return c
}

// refused are the test flags that change which tests run.
var refused = map[string]bool{
	"test.run": true, "test.skip": true, "test.list": true,
	"test.bench": true, "test.fuzz": true, "test.count": true,
}

// checkPassthrough refuses a flag that would make the partition unprovable.
func checkPassthrough(args []string) error {
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			continue
		}
		name := strings.TrimLeft(a, "-")
		if i := strings.IndexByte(name, '='); i >= 0 {
			name = name[:i]
		}
		if refused[name] {
			return fmt.Errorf("%s changes which tests run, so the split could not be proven; testshard sets the selection itself", a)
		}
	}
	return nil
}

// nameRE is what go accepts as a test, fuzz or example function name.
var nameRE = regexp.MustCompile(`^(Test|Fuzz|Example)(\P{Ll}\w*)?$`)

// parseList reads `-test.list .` output: one name per line. Benchmarks are
// dropped, anything else that is not a name (a TestMain's own prints) is
// ignored, and a repeated name is an error because it could not be proven.
func parseList(out string) ([]string, error) {
	seen := map[string]bool{}
	var names []string
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimSpace(l)
		if !nameRE.MatchString(l) {
			continue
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

var resultRE = regexp.MustCompile(`^--- (PASS|FAIL|SKIP): (\S+) \(`)

// verdicts counts the top-level result lines of one shard's output.
type verdicts map[string]int

func (v verdicts) note(line string) {
	if m := resultRE.FindStringSubmatch(line); m != nil && !strings.Contains(m[2], "/") {
		v[m[2]]++
	}
}

// prove compares what a shard was assigned with what it printed a result for.
func prove(assigned []string, got verdicts) []string {
	var bad []string
	want := map[string]bool{}
	for _, n := range assigned {
		want[n] = true
		switch c := got[n]; {
		case c == 0:
			bad = append(bad, "assigned but no result: "+n)
		case c > 1:
			bad = append(bad, fmt.Sprintf("ran %d times: %s", c, n))
		}
	}
	for n := range got {
		if !want[n] {
			bad = append(bad, "ran but not assigned to this shard: "+n)
		}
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
func command(ctx context.Context, o opts, bin string, args ...string) (*exec.Cmd, error) {
	argv := append(strings.Fields(o.exec), bin)
	argv = append(argv, args...)
	if len(argv) == 0 {
		return nil, errors.New("empty command")
	}
	c := exec.CommandContext(ctx, argv[0], argv[1:]...)
	c.Dir = o.dir
	c.WaitDelay = 10 * time.Second
	return c, nil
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
	lc, err := command(ctx, o, bin, "-test.list", ".")
	if err != nil {
		return cli.Unanswerable("%v", err)
	}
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

	var omu sync.Mutex
	res := make([]shardResult, len(shards))
	var wg sync.WaitGroup
	start := time.Now()
	for i := range shards {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			r := &res[i]
			r.assigned, r.got = shards[i], verdicts{}
			prefix := fmt.Sprintf("[%d/%d] ", i+1, len(shards))
			args := append([]string{"-test.run", pattern(shards[i]), "-test.v",
				"-test.timeout", o.timeout.String()}, extra...)
			c, err := command(ctx, o, bin, args...)
			if err != nil {
				r.err = err
				return
			}
			w := &lineWriter{f: func(l string) {
				r.got.note(l)
				if o.raw || !noisy(l) {
					omu.Lock()
					fmt.Fprintln(out, prefix+l)
					omu.Unlock()
				}
			}}
			c.Stdout, c.Stderr = w, w
			t0 := time.Now()
			r.err = c.Run()
			w.flush()
			r.elapsed = time.Since(t0)
			r.problems = prove(r.assigned, r.got)
		}(i)
	}
	wg.Wait()

	failed := 0
	var sum time.Duration
	for i, r := range res {
		sum += r.elapsed
		status := "ok"
		if r.err != nil || len(r.problems) > 0 {
			status = "FAIL"
			failed++
		}
		fmt.Fprintf(out, "testshard: shard %d/%d  %-4s  %5d tests  %v\n", i+1, len(res), status, len(r.assigned), r.elapsed.Round(time.Millisecond))
		if r.err != nil {
			fmt.Fprintf(out, "testshard: shard %d/%d: %v\n", i+1, len(res), r.err)
		}
		for _, p := range r.problems {
			fmt.Fprintf(out, "testshard: shard %d/%d: %s\n", i+1, len(res), p)
		}
	}
	fmt.Fprintf(out, "testshard: %d tests in %d shards, wall %v, shards added up %v\n",
		len(names), len(res), time.Since(start).Round(time.Millisecond), sum.Round(time.Millisecond))
	if failed > 0 {
		return cli.Found("%d of %d shards failed", failed, len(res))
	}
	return nil
}
