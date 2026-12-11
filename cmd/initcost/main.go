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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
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

Allocations are the gate: they are deterministic. Clock is reported only; wall
time is a startbench measurement, and allocations are not a time proxy. A
package absent from the baseline that now allocates counts as a rise; if a
package's allocs vary between rounds the maximum is gated and the variation
is said.

stdin of the binary is /dev/null and each run is bounded by --timeout. GODEBUG
is merged with the environment's own. Exit status: 0 ok, 1 refused, 2 unreadable
(no inittrace line, binary will not start, a non-Go binary, usage).

Example, a CI step:

  go build -o replystamp ./cmd/replystamp
  initcost check --baseline cmd/replystamp/initcost.json \
      --pkg ./cmd/replystamp --deny regexp,github.com/spf13/cobra/... \
      ./replystamp -- --help
  initcost check --baseline cmd/replystamp/initcost.json --write-baseline \
      ./replystamp -- --help

The measured binary must exit 0 with the arguments given: a binary that exits
non-zero (replystamp without arguments exits 1) is refused as unreadable, so
give it arguments that exit 0, after "--".`

const (
	defaultRounds  = 5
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
	dir      string
	write    bool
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
	check.Flags().StringVar(&co.deny, "deny", "", "comma-separated package paths that must not be linked (exact, or path/...)")
	check.Flags().StringVar(&co.dir, "dir", ".", "directory `go list` runs in")
	check.Flags().BoolVar(&co.write, "write-baseline", false, "write the baseline from this measurement and exit 0")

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
	rows, total, err := measure(ctx, bin, rest, o)
	if err != nil {
		return cli.Unanswerable("initcost: %v", err)
	}
	printTable(out, rows, total, nil)
	return nil
}

// withInittrace returns env with inittrace=1 added to GODEBUG, keeping the
// other settings and replacing any inittrace the environment already had.
func withInittrace(env []string) []string {
	out := make([]string, 0, len(env)+1)
	var godebug []string
	for _, e := range env {
		v, ok := strings.CutPrefix(e, "GODEBUG=")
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
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	c := exec.CommandContext(ctx, bin, args...)
	c.Env = withInittrace(os.Environ())
	c.Stdin = nil // /dev/null
	ownGroup(c)   // a timeout kills the binary's children too
	c.WaitDelay = time.Second
	c.Stdout = nil
	errBuf := &capped{max: maxStderr + 1}
	c.Stderr = errBuf
	err := c.Run()
	var ee *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return nil, fmt.Errorf("%s: did not finish within %v", bin, timeout)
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
	rows, total := aggregate(rounds)
	return rows, total, nil
}

// printTable prints the rows, the total, and the baseline beside each when one
// is given.
func printTable(w io.Writer, rows []Row, total Row, base *baseline) {
	line := func(r Row, isTotal bool) {
		fmt.Fprintf(w, "%9.3f ms  %7d allocs  %9d bytes  %s", r.Clock, r.Allocs, r.Bytes, r.Pkg)
		if r.Varies() {
			fmt.Fprintf(w, "  (allocs vary %d..%d between rounds; max gated)", r.AllocsMin, r.Allocs)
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
	f, err := os.CreateTemp(filepath.Dir(path), ".initcost-baseline-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(append(data, '\n'))
	if err == nil {
		err = f.Chmod(0o644)
	}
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
	var walk func() error
	walk = func() error {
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
				// encoding/json matches fields case-insensitively, so two keys
				// that differ in case are one field to it.
				fk := foldKey(k)
				if seen[fk] {
					dup, found = k, true
					return nil
				}
				seen[fk] = true
			}
			if err := walk(); err != nil || found {
				return err
			}
		}
		_, err = dec.Token() // the closing delimiter
		return err
	}
	err = walk()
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
		return baseline{}, fmt.Errorf("%s: %v", path, err)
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
		if base, err = readBaseline(o.baseline); err != nil {
			return cli.Unanswerable("initcost: cannot read the baseline: %v", err)
		}
	}
	rows, total, err := measure(ctx, bin, rest, o)
	if err != nil {
		return cli.Unanswerable("initcost: %v", err)
	}
	if o.write {
		if err := writeBaseline(o.baseline, newBaseline(rows, total)); err != nil {
			return cli.Unanswerable("initcost: cannot write the baseline: %v", err)
		}
		printTable(out, rows, total, nil)
		fmt.Fprintf(out, "initcost: wrote %s (%d packages, %d allocs)\n", o.baseline, len(rows), total.Allocs)
		return nil
	}
	printTable(out, rows, total, &base)
	var refusals []string
	if total.Allocs > base.TotalAllocs {
		refusals = append(refusals, fmt.Sprintf("total allocs %d > baseline %d", total.Allocs, base.TotalAllocs))
	}
	for _, r := range rows {
		b, ok := base.Packages[r.Pkg]
		switch {
		case !ok && r.Allocs > 0:
			refusals = append(refusals, fmt.Sprintf("%s: new init work, %d allocs, not in the baseline", r.Pkg, r.Allocs))
		case ok && r.Allocs > b:
			refusals = append(refusals, fmt.Sprintf("%s: allocs %d > baseline %d", r.Pkg, r.Allocs, b))
		}
	}
	if len(denyList) > 0 {
		deps, err := goList(ctx, o.dir, o.pkg)
		if err != nil {
			return cli.Unanswerable("initcost: %v", err)
		}
		for _, r := range rows {
			deps = append(deps, r.Pkg)
		}
		refusals = append(refusals, denyHits(deps, denyList)...)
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
				hits = append(hits, fmt.Sprintf("denied package %s is linked (--deny %s)", p, d))
			}
		}
	}
	sort.Strings(hits)
	return hits
}

// goList runs `go list -deps` with an argument vector, never through a shell,
// and returns the import paths of pkg and everything it links.
func goList(ctx context.Context, dir, pkg string) ([]string, error) {
	if strings.HasPrefix(pkg, "-") {
		return nil, fmt.Errorf("package %q looks like a flag", pkg)
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	c := exec.CommandContext(ctx, "go", "list", "-deps", "-f", "{{.ImportPath}}", pkg)
	c.Dir = dir
	c.Stdin = nil
	ownGroup(c)
	c.WaitDelay = time.Second
	so, se := &capped{max: maxGoList}, &capped{max: 8192}
	c.Stdout, c.Stderr = so, se
	if err := c.Run(); err != nil {
		return nil, fmt.Errorf("go list -deps %s: %v: %q", pkg, err, strings.TrimSpace(se.buf.String()))
	}
	if so.over {
		return nil, fmt.Errorf("go list -deps %s: output larger than %d bytes", pkg, maxGoList)
	}
	deps := strings.Fields(so.buf.String())
	if len(deps) == 0 {
		return nil, fmt.Errorf("go list -deps %s: no package listed", pkg)
	}
	return deps, nil
}
