// vulnscan runs govulncheck over every repository of a list and says, for each,
// whether a known vulnerability is REACHABLE from its code -- and, as loudly,
// whether the scan could read the code at all.
//
// Written on 2026-10-10, after thirteen standard-library advisories (fixed in
// go1.27.2) and five x/net HTTP/2 ones (GO-2026-6603/6610/6611/6612/6617, fixed
// in golang.org/x/net v0.60.0) were published together, and one organisation
// turned out to reach them in 23 of 31 repositories through gRPC's HTTP/2
// server transport. Dependabot had raised nothing: it matches requirements, not
// reachability, and does not load the code.
//
// Every repository is cloned at depth 1 into a scratch directory, scanned, and
// removed. Each rule below is a wrong answer some earlier sweep gave:
//
//   - ⛔ UNREAD IS NOT CLEAN. govulncheck that cannot load the packages still
//     prints its config to stdout, with no finding, and exits 1. Read as JSON
//     alone that is a clean repository. See judge.
//   - ⛔ GOOS=linux, not the host's. Linux-only files are invisible on darwin,
//     and nineteen findings were hidden that way before. -goos adds more.
//   - ⛔ THE STANDARD LIBRARY IS JUDGED BY ONE VERSION, the toolchain the scan
//     runs under -- so it is set (-go), not inherited from the host, and a scan
//     whose config reports another version is refused.
//   - ⛔ A `replace => ../X` NEEDS X. A sibling repository of the same
//     organisation is cloned next to the repository, or the load fails.
//   - ⛔ EVERY MODULE, not the root one: a nested go.mod is a separate build.
//
// It makes no GitHub REST call per repository -- cloning over https costs the
// API budget nothing, and Renovate shares that budget.
//
// Exit status: 0 when every repository was read and none reaches anything, 1
// when something is reachable, 2 when anything could not be read -- a refusal
// to answer outranks an answer.
package main

import (
	"bufio"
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
	"sync"
	"time"

	"github.com/go-fleettools/fleettools/internal/cli"
	"github.com/go-fleettools/fleettools/internal/fleet"
	"github.com/spf13/cobra"
)

// childMarker is set in the environment of every process this starts.
//
// ⛔ A TOOL THAT RUNS COMMANDS CAN END UP RUNNING ITSELF, and the refusal has
// to be by ENVIRONMENT, not by path: a sibling sweeper relaunched its own test
// suite through a different binary name. Nothing here should ever start
// vulnscan, so a vulnscan that finds this set refuses to start.
const childMarker = "VULNSCAN_CHILD"

// maxJobs is the ceiling on -j. A scan loads every package of a module and
// type-checks it; on the shared host that runs these sweeps the load was ~10
// before one started.
const maxJobs = 3

type config struct {
	goTool      string   // -go: GOTOOLCHAIN for every scan
	goos        []string // GOOS values, each scanned separately
	goarch      string
	govulncheck string
	work        string
	keep        bool
	timeout     time.Duration
	atTag       bool // scan the published tag instead of the default branch
}

// moduleResult is one module scanned under one GOOS.
type moduleResult struct {
	Dir  string `json:"dir"`
	GOOS string `json:"goos"`
	scan
}

// result is one repository's answer, and one line of the -state file.
type result struct {
	Repo   string `json:"repo"`
	Status string `json:"status"`
	// Ref is the tag that was scanned under --at-tag, so that a CLEAN is
	// legible: clean ABOUT WHAT is the whole question this flag answers. Empty
	// means the default branch, which is what every scan before this did.
	Ref       string         `json:"ref,omitempty"`
	Called    []Finding      `json:"called,omitempty"`
	Imported  int            `json:"imported_only"`
	Required  int            `json:"required_only"`
	Err       string         `json:"error,omitempty"`
	Modules   []moduleResult `json:"modules,omitempty"`
	Siblings  []string       `json:"siblings,omitempty"`
	Notes     []string       `json:"notes,omitempty"`
	CIGo      []string       `json:"ci_go,omitempty"`
	ScannedAt string         `json:"scanned_at"`
	Seconds   float64        `json:"seconds"`
}

// report is the -json file.
type report struct {
	Generated   string         `json:"generated"`
	Go          string         `json:"go"`
	GOOS        []string       `json:"goos"`
	GOARCH      string         `json:"goarch"`
	Govulncheck string         `json:"govulncheck"`
	Listed      int            `json:"listed"`
	Totals      map[string]int `json:"totals"`
	Pending     int            `json:"pending"` // listed but not scanned yet
	Repos       []result       `json:"repos"`
}

const longHelp = `Clones each repository listed and asks govulncheck whether it reaches a known
vulnerability, under each GOOS named.

--go is the GOTOOLCHAIN every scan runs with: the standard library's findings
are decided by that one version, so a sweep that silently resolved another
answered a different question.

--at-tag scans each repository's highest published vX.Y.Z tag instead of its
default branch, because the default branch is the tree NOBODY IMPORTS. Measured
on go-xrkit/player, 2026-11-15: at v0.1.0, the only version published then, the
code CALLED five vulnerabilities -- four x/net HTTP/2 advisories and one in
brotli -- while main was clean, the modules carrying them having left the graph.
Without the flag this tool would have printed that repository CLEAN, truthfully,
about a tree no consumer had ever fetched. The default is unchanged: main
answers "is our work exposed", the tag answers "are our consumers exposed", and
only the second is somebody else's problem. A repository with no such tag is
NO-TAG -- nothing is published, so nothing was measured, and it is counted in
the totals rather than folded into CLEAN. Scanning both refs doubles a sweep
that already costs a clone and a govulncheck per repository.

--state appends each finished repository and skips the ones it already holds, so
a sweep interrupted after four hours resumes rather than starting again;
--rescan ignores it and --retry-unread asks again only about the repositories
that could not be read.

--selftest judges the recorded fixtures and exits: a known positive, a known
clean, and a known LOAD FAILURE -- because a scan that could not load the
packages prints no finding, and read as JSON alone that is a clean repository.

Exit status: 0 the sweep ran, 1 something was found, 2 it could not run.`

func main() {
	fleet.WarnIfStale(os.Stderr)
	cli.Run(RootCmd())
}

// scanOptions are the flags, gathered so that the command can bind them and the
// sweep can read them.
type scanOptions struct {
	list, jsonOut, state     string
	rescan, retry            bool
	jobs                     int
	goTool, goosList, goarch string
	gvc, work                string
	keep                     bool
	timeout                  time.Duration
	self                     bool
	atTag                    bool
}

// RootCmd builds the command with the real runner behind it.
func RootCmd() *cobra.Command { return command(realRunner) }

// command is shared with run below, which injects a runner of its own: the
// tests must not start real processes, and that injection is the only reason
// run keeps a signature of its own.
func command(exe runner) *cobra.Command {
	var o scanOptions
	home, _ := os.UserHomeDir()
	c := cli.New("vulnscan [flags]",
		"Which repositories reach a known vulnerability", longHelp)
	c.RunE = func(cmd *cobra.Command, _ []string) error {
		return cli.FromStatus(scanFleet(cmd.InOrStdin(), cli.Out(cmd), cli.Err(cmd), &o, exe))
	}
	f := c.Flags()
	f.StringVar(&o.list, "list", "", "file of org/repo lines (# comments allowed); stdin when empty")
	f.StringVar(&o.jsonOut, "json", "", "write the per-repository report here (rewritten as the sweep goes)")
	f.StringVar(&o.state, "state", "", "append each finished repository here, and skip the ones it already holds")
	f.BoolVar(&o.rescan, "rescan", false, "with --state, scan every repository again")
	f.BoolVar(&o.retry, "retry-unread", false, "with --state, scan again the repositories that were UNREAD")
	// --jobs keeps the old -j as its shorthand.
	f.IntVarP(&o.jobs, "jobs", "j", 2, fmt.Sprintf("repositories scanned at once (at most %d)", maxJobs))
	f.StringVar(&o.goTool, "go", "go1.27.3",
		"GOTOOLCHAIN for every scan: the toolchain CI builds with, which decides every standard-library finding")
	f.StringVar(&o.goosList, "goos", "linux", "comma-separated GOOS values; each module is scanned under each")
	f.StringVar(&o.goarch, "goarch", "amd64", "GOARCH for every scan")
	f.StringVar(&o.gvc, "govulncheck", filepath.Join(home, "go", "bin", "govulncheck"), "govulncheck binary")
	f.StringVar(&o.work, "work", "", "scratch directory for clones (default: a new one under $TMPDIR)")
	f.BoolVar(&o.keep, "keep", false, "keep each clone after scanning it")
	f.BoolVar(&o.atTag, "at-tag", false,
		"scan each repository's highest published vX.Y.Z tag instead of its default branch: what a consumer resolves")
	f.DurationVar(&o.timeout, "timeout", 20*time.Minute, "per clone and per govulncheck run")
	f.BoolVar(&o.self, "selftest", false,
		"judge the recorded fixtures and exit: a known positive, a known clean, a known load failure")
	return c
}

// run keeps the signature this command's tests were written against, including
// the injected runner and the reader they hand it in place of stdin.
func run(stdin io.Reader, stdout, stderr io.Writer, args []string, exe runner) int {
	c := command(exe)
	c.SetIn(stdin)
	return cli.Drive(c, args, stdout, stderr)
}

// realRunner is replaced by a panic in TestMain: see runner.
var realRunner runner = execRunner

func execRunner(ctx context.Context, dir string, env []string, name string, args ...string) ([]byte, []byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = append(append(os.Environ(), childMarker+"=1"), env...)
	cmd.WaitDelay = 10 * time.Second
	var out, errb strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	if ctx.Err() != nil {
		err = fmt.Errorf("%w (%v)", ctx.Err(), err)
	}
	return []byte(out.String()), []byte(errb.String()), err
}

// scanFleet is the whole sweep. The name avoids `sweep`, which this package's
// own tests already use for a helper -- the sixth such collision in this
// migration, and the reason to read a package before adding a function to it.
func scanFleet(stdin io.Reader, stdout, stderr io.Writer, o *scanOptions, exe runner) int {
	if os.Getenv(childMarker) != "" {
		fmt.Fprintf(stderr, "vulnscan: refusing to run under %s=1 -- something vulnscan started is starting vulnscan\n", childMarker)
		return 2
	}
	// ⛔ THE SWEEP BELOW IS UNCHANGED, and these ten lines are why. It read its
	// flags through pointers because they came from a FlagSet; rebinding the
	// same names to the option struct's fields keeps all six hundred lines
	// byte-identical, instead of rewriting twenty-five dereferences by hand in
	// a function whose every exit status is chosen against a defect it once
	// got wrong. A migration of the flag SPELLING has no business re-deciding
	// any of them.
	list, jsonOut, state := &o.list, &o.jsonOut, &o.state
	rescan, retry := &o.rescan, &o.retry
	jobs := &o.jobs
	goTool, goosList, goarch := &o.goTool, &o.goosList, &o.goarch
	gvc, work := &o.gvc, &o.work
	keep := &o.keep
	timeout := &o.timeout
	self := &o.self

	if *self {
		return selftest(stdout)
	}
	if *jobs < 1 || *jobs > maxJobs {
		fmt.Fprintf(stderr, "-j %d: must be 1..%d -- each scan type-checks a whole module, on a host already loaded\n", *jobs, maxJobs)
		return 2
	}
	if err := preflight(*gvc); err != nil {
		fmt.Fprintf(stderr, "govulncheck: %v\n    go install golang.org/x/vuln/cmd/govulncheck@latest, or name one with -govulncheck\n", err)
		return 2
	}
	cfg := config{goTool: *goTool, goarch: *goarch, govulncheck: *gvc, keep: *keep, timeout: *timeout, atTag: o.atTag}
	for _, g := range strings.Split(*goosList, ",") {
		if g = strings.TrimSpace(g); g != "" {
			cfg.goos = append(cfg.goos, g)
		}
	}
	if len(cfg.goos) == 0 {
		fmt.Fprintln(stderr, "-goos names nothing")
		return 2
	}

	var in io.Reader = stdin
	if *list != "" {
		f, err := os.Open(*list)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		defer f.Close()
		in = f
	}
	repos, err := readList(in)
	if err != nil {
		fmt.Fprintln(stderr, "list:", err)
		return 2
	}
	if len(repos) == 0 {
		fmt.Fprintln(stderr, "the list names no repository")
		return 2
	}

	done := map[string]result{}
	if *state != "" {
		if done, err = loadState(*state); err != nil {
			fmt.Fprintln(stderr, "state:", err)
			return 2
		}
	}
	var todo []string
	for _, r := range repos {
		prev, ok := done[r]
		if ok && !*rescan && !(*retry && prev.Status == Unread) {
			continue
		}
		todo = append(todo, r)
	}

	if cfg.work == "" {
		if *work != "" {
			cfg.work = *work
		} else if cfg.work, err = os.MkdirTemp("", "vulnscan-"); err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
	}
	if err := os.MkdirAll(cfg.work, 0o755); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	fmt.Fprintf(stdout, "listed %d, already in state %d, to scan %d; GOTOOLCHAIN=%s GOOS=%s GOARCH=%s, -j %d, work %s\n",
		len(repos), len(repos)-len(todo), len(todo), cfg.goTool, strings.Join(cfg.goos, ","), cfg.goarch, *jobs, cfg.work)

	var stateFile *os.File
	if *state != "" {
		if stateFile, err = os.OpenFile(*state, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err != nil {
			fmt.Fprintln(stderr, "state:", err)
			return 2
		}
		defer stateFile.Close()
	}

	var (
		mu       sync.Mutex
		finished int
		wg       sync.WaitGroup
		queue    = make(chan int)
	)
	writeReport := func() {
		if *jsonOut == "" {
			return
		}
		if err := writeJSON(*jsonOut, buildReport(cfg, repos, done)); err != nil {
			fmt.Fprintln(stderr, "json:", err)
		}
	}
	for w := 0; w < *jobs; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range queue {
				res := scanRepo(context.Background(), exe, cfg, todo[i], filepath.Join(cfg.work, fmt.Sprint(i)))
				mu.Lock()
				finished++
				done[res.Repo] = res
				if stateFile != nil {
					b, _ := json.Marshal(res)
					stateFile.Write(append(b, '\n'))
				}
				fmt.Fprintf(stdout, "[%d/%d] %s\n", finished, len(todo), line(res))
				if finished%10 == 0 {
					writeReport()
				}
				mu.Unlock()
			}
		}()
	}
	for i := range todo {
		queue <- i
	}
	close(queue)
	wg.Wait()
	if !cfg.keep && *work == "" {
		os.RemoveAll(cfg.work)
	}

	rep := buildReport(cfg, repos, done)
	writeReport()
	return summary(stdout, rep)
}

// readList reads org/repo lines, skipping blanks and # comments, keeping the
// first occurrence of each.
func readList(r io.Reader) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		l := strings.TrimSpace(sc.Text())
		if i := strings.IndexByte(l, '#'); i >= 0 {
			l = strings.TrimSpace(l[:i])
		}
		if l == "" {
			continue
		}
		if strings.Count(l, "/") != 1 || strings.ContainsAny(l, " \t") {
			return nil, fmt.Errorf("%q is not org/repo", l)
		}
		if !seen[l] {
			seen[l] = true
			out = append(out, l)
		}
	}
	return out, sc.Err()
}

// loadState reads the -state file. A later line for a repository replaces an
// earlier one, which is what a rescan appends. A torn last line -- a sweep
// killed mid-write -- is ignored rather than fatal: that repository is simply
// scanned again.
func loadState(path string) (map[string]result, error) {
	out := map[string]result{}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		var r result
		if json.Unmarshal(sc.Bytes(), &r) == nil && r.Repo != "" && r.Status != "" {
			out[r.Repo] = r
		}
	}
	return out, sc.Err()
}

// scanRepo clones one repository, its siblings, scans every module under every
// GOOS, and removes the clone.
func scanRepo(ctx context.Context, exe runner, cfg config, repo, jobDir string) (res result) {
	start := time.Now()
	res = result{Repo: repo}
	defer func() {
		res.ScannedAt = start.UTC().Format(time.RFC3339)
		res.Seconds = float64(time.Since(start).Round(100*time.Millisecond)) / float64(time.Second)
		if !cfg.keep {
			os.RemoveAll(jobDir)
		}
	}()
	org, name, _ := strings.Cut(repo, "/")
	orgDir := filepath.Join(jobDir, org)
	repoDir := filepath.Join(orgDir, name)
	if err := os.MkdirAll(orgDir, 0o755); err != nil {
		res.Status, res.Err = Unread, err.Error()
		return res
	}
	// ⛔ WHICH TREE IS BEING ASKED ABOUT. Without --at-tag this scans the
	// default branch, which is what every pass before this did -- and which is
	// the tree nobody imports. With it, the question becomes the one a consumer
	// lives with: the published tag.
	ref := ""
	if cfg.atTag {
		tctx, tcancel := context.WithTimeout(ctx, cfg.timeout)
		tag, terr := latestTag(tctx, exe, repo)
		tcancel()
		if terr != nil {
			res.Status, res.Err = Unread, terr.Error()
			return res
		}
		if tag == "" {
			// Nothing is published, so there is nothing a consumer could be
			// exposed to. Not clean, not unread: measured as absent.
			res.Status = NoTag
			res.Notes = append(res.Notes, "no vX.Y.Z tag on the repository: nothing published for a consumer to resolve")
			return res
		}
		ref = tag
		res.Ref = tag
	}
	cctx, cancel := context.WithTimeout(ctx, cfg.timeout)
	refused, err := clone(cctx, exe, repo, repoDir, ref)
	cancel()
	// ⛔ SAY THAT THE CLONE WAS REFUSED AND RETRIED, whichever way it ended. A
	// pass that took minutes longer than usual, or one that read a repository
	// only on the third try, is a pass somebody should be able to explain
	// without reading a runner log.
	if refused > 0 {
		res.Notes = append(res.Notes,
			fmt.Sprintf("clone refused %d time(s) for pace and retried", refused))
	}
	if err != nil {
		res.Status, res.Err = Unread, err.Error()
		return res
	}
	res.CIGo = ciGo(repoDir)
	mods, err := modules(repoDir)
	if err != nil {
		res.Status, res.Err = Unread, "listing modules: "+err.Error()
		return res
	}
	// ⛔ BUILDABILITY BELONGS TO THE PAIR (MODULE, GOOS), NOT TO THE MODULE.
	// A module whose files are all constrained to another GOOS has nothing for
	// THIS scan to compile, and one answer for the whole module would either
	// scan it anyway -- UNREAD, for a reason that is the sweep's and not the
	// repository's -- or skip it under every GOOS, including the one that can
	// build it.
	scanOS := map[string][]string{}
	var withCode []string
	for _, m := range mods {
		var oses []string
		for _, goos := range cfg.goos {
			if hasGoCode(filepath.Join(repoDir, m), goos, cfg.goarch) {
				oses = append(oses, goos)
			} else {
				res.Notes = append(res.Notes,
					fmt.Sprintf("%s (%s): go.mod without Go code this scan can build, not scanned", m, goos))
			}
		}
		if len(oses) == 0 {
			continue
		}
		withCode = append(withCode, m)
		scanOS[m] = oses
	}
	mods = withCode
	if len(mods) == 0 {
		res.Status = NoGo
		return res
	}
	cctx, cancel = context.WithTimeout(ctx, cfg.timeout)
	var problems []string
	res.Siblings, problems = siblings(cctx, exe, jobDir, repo, repoDir, mods)
	res.Notes = append(res.Notes, problems...)
	cancel()

	wantGo := cfg.goTool
	if strings.ContainsAny(wantGo, "+") || wantGo == "local" || wantGo == "auto" {
		wantGo = "" // the toolchain is chosen per module; nothing to hold the config to
	}
	for _, m := range mods {
		for _, goos := range scanOS[m] {
			env := []string{"GOOS=" + goos, "GOARCH=" + cfg.goarch, "GOTOOLCHAIN=" + cfg.goTool}
			cctx, cancel := context.WithTimeout(ctx, cfg.timeout)
			out, errOut, err := exe(cctx, filepath.Join(repoDir, m), env, cfg.govulncheck, "-format", "json", "./...")
			cancel()
			s := judge(out, errOut, err, wantGo)
			// The scratch path is the same for every file and says nothing; on
			// macOS go prints it with /private in front. It ate most of the
			// first real reason this printed.
			s.Err = strings.NewReplacer("/private"+jobDir+"/", "", jobDir+"/", "").Replace(s.Err)
			res.Modules = append(res.Modules, moduleResult{Dir: m, GOOS: goos, scan: s})
		}
	}
	return aggregate(res)
}

// aggregate folds the module scans into the repository's answer.
//
// CALLED wins: a reachable advisory is the finding, whatever else could not be
// read -- but the unread modules are still named in the error, so a partial
// scan never reads as a whole one. Otherwise any UNREAD module makes the
// repository UNREAD: one module read clean says nothing about the other.
func aggregate(res result) result {
	called := map[[2]string]*Finding{}
	imported, required := map[string]bool{}, map[string]bool{}
	var unread []string
	for _, m := range res.Modules {
		where := m.Dir
		if len(res.Modules) > 0 && m.GOOS != "linux" {
			where += "@" + m.GOOS
		}
		if m.Status == Unread {
			unread = append(unread, fmt.Sprintf("%s (%s): %s", m.Dir, m.GOOS, m.Err))
			continue
		}
		for _, f := range m.Called {
			k := [2]string{f.ID, f.Module}
			if called[k] == nil {
				c := f
				c.In = nil
				called[k] = &c
			}
			if !contains(called[k].In, where) {
				called[k].In = append(called[k].In, where)
			}
		}
		for _, k := range m.importedKeys {
			imported[k] = true
		}
		for _, k := range m.requiredKeys {
			required[k] = true
		}
	}
	res.Called = nil
	for k, f := range called {
		res.Called = append(res.Called, *f)
		delete(imported, k[0]+" "+k[1])
		delete(required, k[0]+" "+k[1])
	}
	for k := range imported {
		delete(required, k)
	}
	sortFindings(res.Called)
	res.Imported, res.Required = len(imported), len(required)
	switch {
	case len(res.Called) > 0:
		res.Status = Called
		if len(unread) > 0 {
			res.Err = fmt.Sprintf("%d of %d module scans UNREAD besides: %s", len(unread), len(res.Modules), strings.Join(unread, "; "))
		}
	case len(unread) > 0:
		res.Status = Unread
		res.Err = fmt.Sprintf("%d of %d module scans UNREAD: %s", len(unread), len(res.Modules), strings.Join(unread, "; "))
	default:
		res.Status = Clean
	}
	return res
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

// line is the one-line form of a result. An UNREAD line never carries a
// count: there is no zero to print, only a reason.
func line(r result) string {
	switch r.Status {
	case Called:
		var ids []string
		for _, f := range r.Called {
			ids = append(ids, f.ID+"("+shortModule(f.Module)+"→"+f.Fixed+")")
		}
		s := fmt.Sprintf("%-6s %-50s %d: %s", r.Status, r.Repo, len(r.Called), strings.Join(ids, " "))
		if r.Err != "" {
			s += "  [PARTIAL: " + firstLine(r.Err) + "]"
		}
		return s
	case Clean:
		return fmt.Sprintf("%-6s %-50s 0 called (%d imported only, %d required only)", r.Status, r.Repo, r.Imported, r.Required)
	case NoGo:
		if len(r.Notes) > 0 {
			return fmt.Sprintf("%-6s %-50s no Go code (%s)", r.Status, r.Repo, strings.Join(r.Notes, "; "))
		}
		return fmt.Sprintf("%-6s %-50s no go.mod", r.Status, r.Repo)
	// ⛔ NOT "could not scan". Nothing failed here: the repository publishes
	// nothing, so there was no consumer's tree to ask about. Falling through to
	// the error case below printed `could not scan: ` with an EMPTY reason --
	// found by running the flag for real against two untagged repositories,
	// which the tests did not catch because they asserted the summary and the
	// note and never this line.
	case NoTag:
		if len(r.Notes) > 0 {
			return fmt.Sprintf("%-6s %-50s %s", r.Status, r.Repo, strings.Join(r.Notes, "; "))
		}
		return fmt.Sprintf("%-6s %-50s nothing published to scan", r.Status, r.Repo)
	}
	return fmt.Sprintf("%-6s %-50s could not scan: %s", r.Status, r.Repo, firstLine(r.Err))
}

func shortModule(m string) string {
	return strings.TrimPrefix(m, "golang.org/")
}

// firstLine bounds a reason to one readable line. It cuts the MIDDLE: the start
// names the module and the end says why.
func firstLine(s string) string {
	if len(s) > 600 {
		s = strings.ToValidUTF8(s[:150]+" ... "+s[len(s)-445:], "")
	}
	return s
}

func buildReport(cfg config, listed []string, done map[string]result) report {
	rep := report{
		Generated: time.Now().UTC().Format(time.RFC3339), Go: cfg.goTool, GOOS: cfg.goos, GOARCH: cfg.goarch,
		Govulncheck: cfg.govulncheck, Listed: len(listed),
		Totals: map[string]int{Called: 0, Clean: 0, NoGo: 0, Unread: 0, NoTag: 0},
	}
	for _, r := range listed {
		res, ok := done[r]
		if !ok {
			rep.Pending++
			continue
		}
		rep.Totals[res.Status]++
		rep.Repos = append(rep.Repos, res)
	}
	sort.Slice(rep.Repos, func(i, j int) bool { return rep.Repos[i].Repo < rep.Repos[j].Repo })
	return rep
}

// writeJSON replaces path atomically, so a reader never sees half a report.
func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// summary prints the totals and returns the exit status.
func summary(w io.Writer, rep report) int {
	t := rep.Totals
	// ⛔ EVERY STATE IS IN THE TOTAL. A repository counted in none of these
	// would make "N listed, M scanned" disagree with itself, which is how a
	// sweep hides the ones it did not answer about.
	scanned := t[Called] + t[Clean] + t[NoGo] + t[Unread] + t[NoTag]
	fmt.Fprintf(w, "\n%d listed, %d scanned: CALLED %d, CLEAN %d, NO-GO %d, UNREAD %d",
		rep.Listed, scanned, t[Called], t[Clean], t[NoGo], t[Unread])
	if t[NoTag] > 0 {
		fmt.Fprintf(w, ", NO-TAG %d", t[NoTag])
	}
	if rep.Pending > 0 {
		fmt.Fprintf(w, ", NOT YET SCANNED %d", rep.Pending)
	}
	fmt.Fprintln(w)
	byKey := map[string][]string{}
	for _, r := range rep.Repos {
		for _, f := range r.Called {
			k := fmt.Sprintf("%s %s (fixed in %s)", f.ID, f.Module, f.Fixed)
			byKey[k] = append(byKey[k], r.Repo)
		}
	}
	var keys []string
	for k := range byKey {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(w, "  %-60s %d repositories\n", k, len(byKey[k]))
	}
	if t[Unread] > 0 || rep.Pending > 0 {
		fmt.Fprintf(w, "INCOMPLETE: %d repositories could not be read and %d were not scanned; this pass says nothing about them.\n", t[Unread], rep.Pending)
		return 2
	}
	if t[Called] > 0 {
		return 1
	}
	return 0
}
