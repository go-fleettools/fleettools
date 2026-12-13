// Command initcost gates the start-up init cost of a Go binary.
//
// A package-level `var x = f()` runs at every start, even when x is never
// read. Measured by go-hamadryad: cobra's regexp.MustCompile cost 28 µs and
// 258 KB per start, and replystamp's `init main` cost 0.12 ms and 680 allocs.
// For a CLI started per tool call or per CI step that is paid thousands of
// times, and nothing in a test notices it.
//
// initcost reads what the runtime already reports: with GODEBUG=inittrace=1 it
// prints one stderr line per package with init work (format documented in
// https://pkg.go.dev/runtime, Environment Variables; see parseLine).
//
// Allocations are deterministic, so they are the gate. Wall clock is reported
// and never gated: it is a startbench measurement, and an allocation count is
// not a time proxy.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/go-fleettools/fleettools/internal/fleet"
	cli "github.com/go-fleettools/fleettools/internal/hcli"
	"github.com/go-hamadryad/hamadryad/cobra"
)

const longHelp = `Gates the start-up init cost of a Go binary, from GODEBUG=inittrace=1.

  initcost run [--rounds N] <binary> [-- args]
      run the binary N times (default 5) and print one row per package with
      init work: median clock, allocs, bytes; sorted by clock, plus a total.

  initcost check --baseline initcost.json [--pkg <import path>] [--deny a,b]
                 [--write-baseline] <binary> [-- args]
      refuse (exit 1) when the total allocs, or any package's allocs, exceed
      the baseline. --write-baseline records the current numbers instead.
      --deny lists packages (exact, or "path/..." for a subtree) that must not
      be linked into --pkg: inittrace prints only packages that DO init work,
      so a linked package with none is found by 'go list -deps <pkg>' instead
      (run in --dir, default the current directory).

Allocations are the gate. They are nearly deterministic, not exactly: a few
init functions (crypto/tls, net/http, net/netip, crypto/internal/fips140)
allocate 1 to 3 more in some runs of the SAME binary, with GC off and one
thread too (measured; the counter counts only the init goroutine's mallocs,
runtime/malloc.go inittrace, so it is not the collector). So --write-baseline
records the MAXIMUM over at least 20 rounds, and check refuses on the MINIMUM
over its rounds (default 5): noise raises some rounds, a real rise raises
all of them. Limit: a rise smaller than that noise (a few allocs, in those
packages) is not seen. Clock is reported only; wall time is a startbench
measurement, and allocations are not a time proxy. A package absent from the
baseline that now allocates counts as a rise. A package that has a trace line
in some rounds but not in all is refused, never given a minimum of 0: the
packages with init work do not change between runs of one binary, so one that
comes and goes is a record torn by another write on stderr (the runtime writes a
record in several writes, and a goroutine started by an earlier init can write
between them). A line with the trace's marker (" ms clock, ") that is not a
whole record is refused for the same reason.

stdin of the binary is /dev/null and each run is bounded by --timeout. The
binary gets initcost's WHOLE environment (it is the program being measured, as
the user runs it; secrets in the environment are visible to it as they would be
to any program you start), with GODEBUG merged with the environment's own. Give a PATH to the binary (./name): a
bare name is refused, because exec would look it up in PATH. Exit status: 0 ok,
1 refused, 2 unreadable (no inittrace line, binary will not start, a non-Go
binary, interrupted, usage).

SIGINT, SIGTERM and SIGHUP to initcost stop the measured binary and go list,
then exit 2; the signal is caught for the whole run, between rounds too and
after the last one, so a baseline is never half written. A signal that was
ignored at start (SIGHUP under nohup) stays ignored. SIGQUIT keeps its Go
default (a goroutine dump, exit 2) and does not stop the measured binary.
A signal that arrives after the verdict is computed, or while the baseline is
being written, can still end with the normal verdict: the write finishes whole.
SIGKILL cannot be caught: it leaves the binary running. Each run is in a process group of its own, killed at the end of
every run and on a timeout or signal; a child that makes
its own session (setsid) or group escapes that, and on windows no group is made,
so a timeout kills the binary only, never its children. The group is killed after the binary
was reaped, so in theory its pid could have been reused by an unrelated group in
that instant; the window is the time between two system calls.

--deny reads go list with the default build tags: pass --tags a,b when the
binary was built with -tags a,b, or a package linked only under a tag is not
seen. go list runs with GOFLAGS=-trimpath=false, its default (an ambient GOFLAGS
such as -mod=mod or -tags, in the environment or in the go env file, is
ignored), and GOPROXY=off: it reads the module cache and downloads
nothing. GOOS, GOARCH and CGO_ENABLED are NOT cleared: they choose the target
whose packages are listed, so set them as for the build of the measured binary.
A pattern also matches the copy the standard library vendors
(golang.org/x/net/... matches vendor/golang.org/x/net/idna). The baseline file
is created with the process umask.

Example, a CI step (replystamp links regexp, so deny a package it does not):

  go build -o replystamp ./cmd/replystamp
  initcost check --baseline cmd/replystamp/initcost.json --write-baseline \
      ./replystamp -- --help
  initcost check --baseline cmd/replystamp/initcost.json \
      --pkg ./cmd/replystamp --deny html/template,github.com/spf13/cobra/... \
      ./replystamp -- --help

The measured binary must exit 0 with the arguments given: a binary that exits
non-zero (replystamp without arguments exits 1) is refused as unreadable, so
give it arguments that exit 0, after "--". The arguments must also let every
init finish: a binary that handles --help inside an init (flag.Parse in an init
func exits 0 there) never reaches the end of init main, so a rise of main's
init would be invisible. check therefore refuses a Go binary whose trace has no
"init main" line; pass --no-main-init when its main package has no init work.
check needs at least 3 rounds (a single noisy round could exceed the recorded
maximum).`

const (
	defaultRounds  = 5
	minCheckRounds = 3  // check refuses on a minimum: one round could be a noisy one
	writeRounds    = 20 // --write-baseline measures at least this many rounds
	maxRounds      = 100
	maxBaseline    = 1 << 20
	defaultTimeout = 30 * time.Second
)

// maxGoList bounds the output of `go list -deps`; a variable so a test can lower it.
var maxGoList = 8 << 20

func main() {
	fleet.WarnIfStale(os.Stderr)
	cli.Run(RootCmd())
}

type options struct {
	rounds   int
	timeout  time.Duration
	baseline string
	pkg      string
	deny     string
	tags     string
	dir      string
	write    bool
	noMain   bool
}

// stopSignals end the tool; each must stop the measured binary too, which sits
// in a process group of its own that a terminal or a supervisor does not reach.
// SIGQUIT is not among them: it keeps the Go default (goroutine dump, exit 2).
var stopSignals = []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP}

// sigIgnored is replaceable by a test: signal.Ignore cannot be undone in-process.
var sigIgnored = signal.Ignored

// signalCtx is ctx cancelled by one of stopSignals; the caller calls stop. A
// signal that was ignored when the process started (SIGHUP under nohup) stays
// ignored: subscribing to it would take that protection away.
func signalCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	var sigs []os.Signal
	for _, s := range stopSignals {
		if !sigIgnored(s) {
			sigs = append(sigs, s)
		}
	}
	if len(sigs) == 0 { // NotifyContext with no signal would catch every one
		return context.WithCancel(ctx)
	}
	return signal.NotifyContext(ctx, sigs...)
}

// RootCmd is the command, driven by tests through SetArgs/SetOut/SetErr.
func RootCmd() *cobra.Command {
	root := cli.New("initcost <run|check> [flags] <binary> [-- args]", "Gate the start-up init cost of a Go binary", longHelp)
	root.RunE = func(*cobra.Command, []string) error {
		return cli.Unanswerable("usage: initcost <run|check> [flags] <binary> [-- args]")
	}

	var ro options
	run := cli.New("run [--rounds N] <binary> [-- args]", "Print the init cost per package", longHelp)
	run.RunE = func(cmd *cobra.Command, args []string) error {
		return doRun(ctxOf(cmd), cli.Out(cmd), ro, args)
	}
	addCommon(run, &ro)

	var co options
	check := cli.New("check --baseline initcost.json [flags] <binary> [-- args]", "Refuse an init-cost rise over the baseline", longHelp)
	check.RunE = func(cmd *cobra.Command, args []string) error {
		return doCheck(ctxOf(cmd), cli.Out(cmd), co, args)
	}
	addCommon(check, &co)
	check.Flags().StringVar(&co.baseline, "baseline", "", "baseline `file` (JSON)")
	check.Flags().StringVar(&co.pkg, "pkg", "", "import path whose `go list -deps` --deny reads")
	check.Flags().StringVar(&co.tags, "tags", "", "build tags the binary was built with, for the --deny go list (comma-separated)")
	check.Flags().StringVar(&co.deny, "deny", "", "comma-separated package paths that must not be linked (exact, or path/...)")
	check.Flags().StringVar(&co.dir, "dir", ".", "directory `go list` runs in")
	check.Flags().BoolVar(&co.write, "write-baseline", false, "write the baseline from this measurement and exit 0")
	check.Flags().BoolVar(&co.noMain, "no-main-init", false, "the binary's main package has no init work: do not refuse a trace without \"init main\"")

	root.AddCommand(run, check)
	return root
}

func addCommon(c *cobra.Command, o *options) {
	c.Flags().IntVar(&o.rounds, "rounds", defaultRounds, "runs of the binary")
	c.Flags().DurationVar(&o.timeout, "timeout", defaultTimeout, "limit for each run")
}

func ctxOf(cmd *cobra.Command) context.Context {
	if ctx := cmd.Context(); ctx != nil {
		return ctx
	}
	return context.Background()
}

// target splits the operands into the binary and its arguments; a single
// leading "--" is the separator and is dropped.
func target(args []string, o options) (bin string, rest []string, err error) {
	if len(args) == 0 {
		return "", nil, cli.Unanswerable("initcost: no binary given")
	}
	if o.rounds < 1 || o.rounds > maxRounds {
		return "", nil, cli.Unanswerable("initcost: --rounds must be 1..%d, got %d", maxRounds, o.rounds)
	}
	if o.timeout <= 0 {
		return "", nil, cli.Unanswerable("initcost: --timeout must be positive")
	}
	rest = args[1:]
	if len(rest) > 0 && rest[0] == "--" {
		rest = rest[1:]
	}
	return args[0], rest, nil
}

func doRun(ctx context.Context, out io.Writer, o options, args []string) error {
	bin, rest, err := target(args, o)
	if err != nil {
		return err
	}
	ctx, stop := signalCtx(ctx) // the whole run, not one round
	defer stop()
	rows, total, err := measure(ctx, bin, rest, o)
	if err != nil {
		return cli.Unanswerable("initcost: %v", err)
	}
	printTable(out, rows, total, nil)
	// A signal after the last round ends run with exit 2 too, as the help says.
	if ctx.Err() != nil {
		return cli.Unanswerable("initcost: interrupted")
	}
	return nil
}

// envFold: environment names are case-insensitive on Windows.
var envFold = runtime.GOOS == "windows"

// cutEnvName is strings.CutPrefix for an environment entry "NAME=", folding the
// case of the name where the platform does.
func cutEnvName(e, prefix string) (string, bool) {
	if envFold && len(e) >= len(prefix) && strings.EqualFold(e[:len(prefix)], prefix) {
		return e[len(prefix):], true
	}
	return strings.CutPrefix(e, prefix)
}

// withInittrace returns env with inittrace=1 added to GODEBUG, keeping the
// other settings and replacing any inittrace the environment already had.
func withInittrace(env []string) []string {
	out := make([]string, 0, len(env)+1)
	var godebug []string
	for _, e := range env {
		v, ok := cutEnvName(e, "GODEBUG=")
		if !ok {
			out = append(out, e)
			continue
		}
		for _, s := range strings.Split(v, ",") {
			if s != "" && !strings.HasPrefix(s, "inittrace=") {
				godebug = append(godebug, s)
			}
		}
	}
	godebug = append(godebug, "inittrace=1")
	return append(out, "GODEBUG="+strings.Join(godebug, ","))
}

// capped keeps at most max bytes and says whether it had to drop any. It always
// reports the whole write as accepted, so the child never blocks on a full pipe.
type capped struct {
	buf  bytes.Buffer
	max  int
	over bool
}

func (c *capped) Write(p []byte) (int, error) {
	n := len(p)
	if room := c.max - c.buf.Len(); n > room {
		c.over = true
		p = p[:room]
	}
	c.buf.Write(p)
	return n, nil
}

// once runs the binary once and returns its inittrace lines.
func once(ctx context.Context, bin string, args []string, timeout time.Duration) ([]Init, error) {
	// exec would search PATH for a bare name, and measure a different binary
	// than the file the caller built in the current directory.
	if !strings.ContainsAny(bin, `/`+string(os.PathSeparator)) {
		return nil, fmt.Errorf("%s: give a path to the binary (for example ./%s), not a bare name looked up in PATH", bin, bin)
	}
	// SIGINT and SIGTERM to the tool stop the measured binary too: it runs in a
	// process group of its own, which a terminal's ^C no longer reaches.
	sctx, stop := signalCtx(ctx)
	defer stop()
	tctx, cancel := context.WithTimeout(sctx, timeout)
	defer cancel()
	c := exec.CommandContext(tctx, bin, args...)
	c.Env = withInittrace(os.Environ())
	c.Stdin = nil // /dev/null
	// Own process group: a timeout, a signal or the end of the round kills the
	// children the binary started. A child that makes its own session (setsid)
	// or group escapes this; that limit is documented.
	ownGroup(c)
	c.WaitDelay = time.Second
	c.Stdout = nil
	errBuf := &capped{max: maxStderr + 1}
	c.Stderr = errBuf
	err := c.Run()
	killGroup(c) // after EVERY round: background children do not outlive it
	var ee *exec.ExitError
	switch {
	case sctx.Err() != nil:
		return nil, fmt.Errorf("%s: interrupted (%v): nothing was measured", bin, context.Cause(sctx))
	case tctx.Err() != nil:
		return nil, fmt.Errorf("%s: did not finish within %v", bin, timeout)
	case errors.Is(err, exec.ErrWaitDelay):
		// The binary exited, but a child it started still held stderr open.
		return nil, fmt.Errorf("%s: left a child process holding stderr open after it exited (killed where supported): nothing was measured", bin)
	case err != nil && !errors.As(err, &ee):
		return nil, fmt.Errorf("%s: cannot start: %v", bin, err)
	}
	// A non-zero exit or a signal is refused: a panic in init or a kill stops
	// the inittrace lines at the failing package, which would read as FEWER
	// allocs than the baseline. Pass the arguments that make the binary exit 0
	// (for example --help).
	if err != nil {
		return nil, fmt.Errorf("%s: did not exit 0 (%v): init may not have completed, nothing was measured", bin, err)
	}
	// errBuf holds at most maxStderr+1 bytes, so parseStderr refuses an
	// oversized stream by the bytes it reads: errBuf.over need not be read.
	inits, perr := parseStderr(&errBuf.buf)
	if perr != nil {
		return nil, fmt.Errorf("%s: unreadable stderr: %v", bin, perr)
	}
	if len(inits) == 0 {
		return nil, fmt.Errorf("%s: no inittrace line on stderr: not a Go binary, or built without init work (nothing was measured)", bin)
	}
	return inits, nil
}

func measure(ctx context.Context, bin string, args []string, o options) ([]Row, Row, error) {
	rounds := make([][]Init, 0, o.rounds)
	for i := 0; i < o.rounds; i++ {
		in, err := once(ctx, bin, args, o.timeout)
		if err != nil {
			return nil, Row{}, err
		}
		rounds = append(rounds, in)
	}
	return aggregate(rounds)
}

// hasMainInit says whether the trace holds the main package's own init line.
func hasMainInit(rows []Row) bool {
	for _, r := range rows {
		if r.Pkg == "main" {
			return true
		}
	}
	return false
}

// isGoBinary says whether bin carries Go build information; a shell script or
// another program does not, and has no "init main" to look for. A binary that
// cannot be OPENED (an execute-only mode) is an error, not an answer: "not Go"
// would switch the "init main" refusal off.
func isGoBinary(bin string) (bool, error) {
	f, err := os.Open(bin)
	if err != nil {
		return false, err
	}
	defer f.Close()
	_, err = buildinfo.Read(f)
	return err == nil, nil
}

// printTable prints the rows, the total, and the baseline beside each when one
// is given.
func printTable(w io.Writer, rows []Row, total Row, base *baseline) {
	line := func(r Row, isTotal bool) {
		fmt.Fprintf(w, "%9.3f ms  %7d allocs  %9d bytes  %s", r.Clock, r.Allocs, r.Bytes, r.Pkg)
		if r.Varies() {
			fmt.Fprintf(w, "  (allocs vary %d..%d between rounds; check gates the minimum, the baseline records the maximum)", r.AllocsMin, r.Allocs)
		}
		if base != nil {
			if b, ok := base.Packages[r.Pkg]; isTotal {
				fmt.Fprintf(w, "  [baseline %d]", base.TotalAllocs)
			} else if ok {
				fmt.Fprintf(w, "  [baseline %d]", b)
			} else {
				fmt.Fprint(w, "  [not in baseline]")
			}
		}
		fmt.Fprintln(w)
	}
	for _, r := range rows {
		line(r, false)
	}
	line(total, true)
}

// baseline is the file `check` compares against. encoding/json sorts the map
// keys, so the output is stable.
type baseline struct {
	TotalAllocs uint64            `json:"total_allocs"`
	Packages    map[string]uint64 `json:"packages"`
}

func newBaseline(rows []Row, total Row) baseline {
	b := baseline{TotalAllocs: total.Allocs, Packages: map[string]uint64{}}
	for _, r := range rows {
		b.Packages[r.Pkg] = r.Allocs
	}
	return b
}

func writeBaseline(path string, b baseline) error {
	data, _ := json.MarshalIndent(b, "", "  ") // a struct of a uint64 and a string map cannot fail
	// Write a temp file in the same directory, then rename it over the path:
	// rename replaces a symlink itself, never its target, and a crash leaves
	// the old baseline whole.
	// The file is created with 0666 and the process umask applies, as for any
	// file the user creates (os.CreateTemp would force 0600).
	tmp := filepath.Join(filepath.Dir(path), ".initcost-baseline-"+rand.Text())
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
	if err != nil {
		return err
	}
	_, err = f.Write(append(data, '\n'))
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

// noDuplicateKeys walks the JSON in data and refuses an object that repeats a
// key: encoding/json would silently keep the last one.
func noDuplicateKeys(data []byte) error {
	if !json.Valid(data) {
		// json.Valid also refuses a second value or garbage after the first.
		return errors.New("not one valid JSON value (malformed, or data after the baseline object)")
	}
	// Valid JSON: no Token call can fail, so walkKeys's error is always nil.
	dup, found, _ := walkKeys(json.NewDecoder(bytes.NewReader(data)))
	if found {
		return fmt.Errorf("duplicate key %q", dup)
	}
	return nil
}

// foldKey maps a key to the smallest rune of each rune's simple-folding orbit,
// the equivalence encoding/json uses to match a key to a field (K, k and the
// Kelvin sign are one letter; so are s, S and the long s).
func foldKey(k string) string {
	var sb strings.Builder
	for _, r := range k {
		m := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			if f < m {
				m = f
			}
		}
		sb.WriteRune(m)
	}
	return sb.String()
}

// tokenReader is the part of *json.Decoder walkKeys reads; a test drives each
// error path with a scripted one.
type tokenReader interface {
	Token() (json.Token, error)
	More() bool
}

// walkKeys reads one JSON value from dec and refuses a repeated object key at
// any depth, or any error the decoder reports.
func walkKeys(dec tokenReader) (dup string, found bool, err error) {
	var walk func(depth int) error
	walk = func(depth int) error {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		d, ok := tok.(json.Delim)
		if !ok {
			return nil
		}
		seen := map[string]bool{}
		for dec.More() {
			if d == '{' {
				kt, err := dec.Token()
				if err != nil {
					return err
				}
				k, _ := kt.(string) // an object key is always a string
				// encoding/json matches the struct's FIELDS (the top-level keys)
				// case-insensitively, so two top-level keys that differ in case
				// are one field to it. Keys of the "packages" map are matched
				// exactly: import paths that differ in case are distinct.
				fk := k
				if depth == 0 {
					fk = foldKey(k)
				}
				if seen[fk] {
					dup, found = k, true
					return nil
				}
				seen[fk] = true
			}
			if err := walk(depth + 1); err != nil || found {
				return err
			}
		}
		_, err = dec.Token() // the closing delimiter
		return err
	}
	err = walk(0)
	return dup, found, err
}

func readBaseline(path string) (baseline, error) {
	// O_NONBLOCK: opening a FIFO must not wait for a writer.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return baseline{}, err
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return baseline{}, fmt.Errorf("%s is not a regular file", path)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBaseline+1))
	if err != nil || len(data) > maxBaseline {
		return baseline{}, fmt.Errorf("%s is unreadable or larger than %d bytes", path, maxBaseline)
	}
	if err := noDuplicateKeys(data); err != nil {
		return baseline{}, fmt.Errorf("%s: %v", path, err)
	}
	var b baseline
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&b); err != nil {
		// %q: the decoder's type error carries a key of the file verbatim.
		return baseline{}, fmt.Errorf("%s: %q", path, err.Error())
	}
	if b.Packages == nil {
		return baseline{}, fmt.Errorf("%s: no \"packages\" object", path)
	}
	return b, nil
}

func doCheck(ctx context.Context, out io.Writer, o options, args []string) error {
	bin, rest, err := target(args, o)
	if err != nil {
		return err
	}
	if o.baseline == "" {
		return cli.Unanswerable("initcost: --baseline is required")
	}
	denyList, err := parseDeny(o.deny)
	if err != nil {
		return cli.Unanswerable("initcost: %v", err)
	}
	if len(denyList) > 0 && o.pkg == "" {
		return cli.Unanswerable("initcost: --deny needs --pkg, the package whose dependencies are read")
	}
	var base baseline
	if !o.write {
		if o.rounds < minCheckRounds {
			return cli.Unanswerable("initcost: check needs at least %d rounds (--rounds %d): it gates the minimum, and one noisy round could exceed the recorded maximum", minCheckRounds, o.rounds)
		}
		if base, err = readBaseline(o.baseline); err != nil {
			return cli.Unanswerable("initcost: cannot read the baseline: %v", err)
		}
	}
	if o.write {
		// More rounds for the recorded maximum, so the noise is seen at its widest.
		o.rounds = max(o.rounds, writeRounds)
	}
	ctx, stop := signalCtx(ctx) // the whole run, not one round
	defer stop()
	rows, total, err := measure(ctx, bin, rest, o)
	if err != nil {
		return cli.Unanswerable("initcost: %v", err)
	}
	// A signal after the last round ends every mode with exit 2 and writes
	// nothing: checked before the write and before the verdict.
	interrupted := func() error {
		if ctx.Err() != nil {
			return cli.Unanswerable("initcost: interrupted")
		}
		return nil
	}
	isGo := false
	if !o.noMain && !hasMainInit(rows) {
		var gerr error
		if isGo, gerr = isGoBinary(bin); gerr != nil {
			return cli.Unanswerable("initcost: cannot read %q to tell whether it is a Go binary: %q", bin, gerr.Error())
		}
	}
	if isGo {
		const why = "no \"init main\" line in the trace: the binary may have exited inside an init (a --help handled by flag.Parse in an init), which hides a rise of main's init; give arguments that let every init finish, or pass --no-main-init when main has no init work"
		if !o.write {
			return cli.Unanswerable("initcost: %s: %s", bin, why)
		}
		// Writing stays possible, so the hole is seen; the gate refuses it.
		fmt.Fprintf(out, "warning: %s: %s (check will refuse this baseline's binary)\n", bin, why)
	}
	if o.write {
		// A signal in any round, between two, or after the last, ended the run
		// above, before this point: the file is whole or absent, never torn,
		// and no temp file stays. One that lands during the write lets it
		// finish, because the signal context is still installed.
		if err := interrupted(); err != nil {
			return err
		}
		if err := writeBaseline(o.baseline, newBaseline(rows, total)); err != nil {
			return cli.Unanswerable("initcost: cannot write the baseline: %v", err)
		}
		printTable(out, rows, total, nil)
		fmt.Fprintf(out, "initcost: wrote %s (%d packages, %d allocs)\n", o.baseline, len(rows), total.Allocs)
		return nil
	}
	printTable(out, rows, total, &base)
	var refusals []string
	// The gate reads the MINIMUM over the rounds: noise only adds a few
	// allocations to some rounds, so a rise the minimum shows is in every run.
	if total.AllocsMin > base.TotalAllocs {
		refusals = append(refusals, fmt.Sprintf("total allocs %d (minimum over %d rounds) > baseline %d", total.AllocsMin, o.rounds, base.TotalAllocs))
	}
	for _, r := range rows {
		b, ok := base.Packages[r.Pkg]
		switch {
		case !ok && r.AllocsMin > 0:
			refusals = append(refusals, fmt.Sprintf("%s: new init work, at least %d allocs, not in the baseline", r.Pkg, r.AllocsMin))
		case ok && r.AllocsMin > b:
			refusals = append(refusals, fmt.Sprintf("%s: allocs %d (minimum over %d rounds) > baseline %d", r.Pkg, r.AllocsMin, o.rounds, b))
		}
	}
	if len(denyList) > 0 {
		deps, err := goList(ctx, o.dir, o.pkg, o.tags)
		if err != nil {
			return cli.Unanswerable("initcost: %v", err)
		}
		for _, r := range rows {
			deps = append(deps, r.Pkg)
		}
		refusals = append(refusals, denyHits(deps, denyList)...)
	}
	if err := interrupted(); err != nil {
		return err
	}
	fmt.Fprintln(out, "note: clock is reported, never gated: wall time is a startbench measurement (allocations are not a time proxy)")
	if len(refusals) == 0 {
		fmt.Fprintln(out, "initcost: ok")
		return nil
	}
	for _, r := range refusals {
		fmt.Fprintln(out, "REFUSED "+r)
	}
	return cli.Found("initcost: %d refusal(s)", len(refusals))
}

func parseDeny(s string) ([]string, error) {
	if s == "" {
		return nil, nil
	}
	var out []string
	for _, p := range strings.Split(s, ",") {
		p = strings.TrimSpace(p)
		if p == "" || p == "/..." || strings.ContainsAny(p, " \t\n") {
			return nil, fmt.Errorf("--deny: bad package path %q", p)
		}
		// "..." is a wildcard only as the "/..." suffix; anywhere else the
		// pattern equals no import path and would silently disarm the gate.
		root, _ := strings.CutSuffix(p, "/...")
		if strings.Contains(root, "...") {
			return nil, fmt.Errorf("--deny: %q can match nothing: \"...\" is only valid as a trailing \"/...\"", p)
		}
		// An import path has no empty, "." or ".." element: a pattern with
		// one ("regexp/", "/regexp", "a//b", "./x") equals no import path.
		for _, seg := range strings.Split(root, "/") {
			if seg == "" || seg == "." || seg == ".." {
				return nil, fmt.Errorf("--deny: %q can match nothing: an empty, \".\" or \"..\" path element", p)
			}
		}
		out = append(out, p)
	}
	return out, nil
}

// matches reports whether pkg is pat, or, for "path/...", path or below it.
func matches(pat, pkg string) bool {
	// The standard library vendors golang.org/x/... as vendor/golang.org/x/...;
	// it is the same code, linked, so a pattern for the module matches it too.
	if v, ok := strings.CutPrefix(pkg, "vendor/"); ok && matchPath(pat, v) {
		return true
	}
	return matchPath(pat, pkg)
}

func matchPath(pat, pkg string) bool {
	if root, ok := strings.CutSuffix(pat, "/..."); ok {
		return pkg == root || strings.HasPrefix(pkg, root+"/")
	}
	return pkg == pat
}

// denyHits names each denied package found, once, sorted.
func denyHits(pkgs, deny []string) []string {
	seen := map[string]bool{}
	var hits []string
	for _, p := range pkgs {
		for _, d := range deny {
			if matches(d, p) && !seen[p] {
				seen[p] = true
				hits = append(hits, fmt.Sprintf("denied package %q is linked (--deny %q)", p, d))
			}
		}
	}
	sort.Strings(hits)
	return hits
}

// goList runs `go list -deps` with an argument vector, never through a shell,
// and returns the import paths of pkg and everything it links.
//
// tags is the -tags list the measured binary was built with ("" for none):
// without it go list reads the default build constraints, and a package linked
// only under a tag is not seen.
func goList(ctx context.Context, dir, pkg string, tags ...string) ([]string, error) {
	if strings.HasPrefix(pkg, "-") {
		return nil, fmt.Errorf("package %q looks like a flag", pkg)
	}
	sctx, stop := signalCtx(ctx)
	defer stop()
	ctx, cancel := context.WithTimeout(sctx, 2*time.Minute)
	defer cancel()
	argv := []string{"list", "-deps", "-f", "{{.ImportPath}}"}
	for _, t := range tags {
		if strings.HasPrefix(t, "-") {
			return nil, fmt.Errorf("--tags %q looks like a flag", t)
		}
		if t != "" {
			argv = append(argv, "-tags="+t)
		}
	}
	argv = append(argv, pkg)
	c := exec.CommandContext(ctx, "go", argv...)
	c.Dir = dir
	// No ambient GOFLAGS (-mod=mod would let go list edit go.mod) and no network:
	// the later entry of a variable wins in exec. An EMPTY GOFLAGS counts as
	// unset, so cmd/go then reads the go env file (`go env -w GOFLAGS=...`);
	// a non-empty one overrides the file, and -trimpath=false is the default
	// of go list, so it changes nothing else.
	c.Env = append(os.Environ(), "GOFLAGS=-trimpath=false", "GOPROXY=off")
	c.Stdin = nil
	ownGroup(c)
	c.WaitDelay = time.Second
	so, se := &capped{max: maxGoList}, &capped{max: 8192}
	c.Stdout, c.Stderr = so, se
	err := c.Run()
	killGroup(c)
	if sctx.Err() != nil {
		return nil, fmt.Errorf("go list -deps %q: interrupted", pkg)
	}
	if err != nil {
		return nil, fmt.Errorf("go list -deps %q: %v: %q", pkg, err, strings.TrimSpace(se.buf.String()))
	}
	if so.over {
		return nil, fmt.Errorf("go list -deps %q: output larger than %d bytes", pkg, maxGoList)
	}
	deps := strings.Fields(so.buf.String())
	if len(deps) == 0 {
		return nil, fmt.Errorf("go list -deps %q: no package listed", pkg)
	}
	return deps, nil
}
