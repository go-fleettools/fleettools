package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"go.yaml.in/yaml/v4"
	"golang.org/x/mod/modfile"
	"golang.org/x/mod/semver"
)

// The fixer for go-run-version and go-install-version. One repository: the
// pinned tools move into a side module under tools/<name> (a `tool` directive
// per tool, go.mod and go.sum committed) and each step reads them from there,
// so the step no longer asks sum.golang.org about the module's NEWEST release.
//
// The pins are the workflow's own: one side module per distinct version, so two
// steps that pin two versions of one module keep both (go-fleettools/.github
// ci.yml pins linkcheck v0.88.0 while its vulns lane pins vulngate v0.123.0).
//
// The step is rewritten in place, with the side module named by
// ${{ github.workspace }} so a step with a working-directory still finds it:
//
//	go run pkg@v1 a b   ->  "$(go -C <ws>/tools/n tool -n pkg)" a b
//	go install pkg@v1   ->  go -C <ws>/tools/n install pkg
//
// `go -C DIR` makes the side module the main module, which `-modfile` cannot
// do (it needs a go.mod in the working directory, and a repository with no
// root module has none). `go tool -n pkg` builds the tool and prints its path,
// so the arguments of the original `go run` keep the caller's directory. Both
// read go.mod and go.sum of the side module only; the proven witness is
// tools/vuln/offline_test.go in go-fleettools/.github#24 (GOPROXY=off: the old
// form fails on "loading deprecation", the new one passes).

// goRunner runs one go command in a directory; the tests replace it.
type goRunner func(dir string, args ...string) error

func execGo(dir string, args ...string) error {
	c := exec.Command("go", args...)
	c.Dir = dir
	// the side module is its own; a go.work above the repository must not adopt it
	c.Env = append(os.Environ(), "GOWORK=off")
	var out bytes.Buffer
	c.Stdout, c.Stderr = &out, &out
	if err := c.Run(); err != nil {
		return fmt.Errorf("go %s: %w\n%s", strings.Join(args, " "), err, strings.TrimSpace(out.String()))
	}
	return nil
}

// pin is one pinned argument at a place in a workflow file.
type pin struct {
	file       string // path of the workflow file
	verb       string
	pkg, ver   string // pkg@ver split at the first @
	start, end int    // 0-based file lines of the command
	refuse     string // why the step cannot be rewritten; empty when it can
	dropped    string // output-only go run flags the rewrite drops
	raw        string // the version as written after the @ (a variable name, when ver was resolved from env)
}

// text is the pin's argument as the workflow spells it.
func (p pin) text() string { return p.pkg + "@" + p.raw }

// treeRefusal says why ${{ github.workspace }}/tools/<name> may not exist when
// step si runs, or "" when it provably does. The side module is committed on the
// triggering commit, so the step may use it only if every checkout before it
// puts that commit at the workspace root and nothing moves the tree off it.
// Refusing is the default: a rewritten path that does not exist breaks only the
// jobs a pull request does not run (go-vcs/docs, a deploy job whose checkout had
// `path:` and then switched to gh-pages).
//
// A treeScan is built once per job and reads each step once: the state before
// step i (the first refusal, the checkouts seen) is kept, so asking about a
// pin costs the pin's own step only.
type treeScan struct {
	steps     []*yaml.Node
	why       []string // first refusal among the steps before i
	checkouts []int    // checkouts among the steps before i
	gitAt     map[gitKey]int
	moves     map[*yaml.Node]bool // gitMoves of a run scalar, once per node: aliases share it
}

// gitKey names a script: its yaml node (aliased steps share one), or, when the
// step has none, its index.
type gitKey struct {
	n  *yaml.Node
	si int
}

func newTreeScan(steps []*yaml.Node) *treeScan {
	ts := &treeScan{steps: steps, why: make([]string, len(steps)+1), checkouts: make([]int, len(steps)+1), gitAt: map[gitKey]int{}, moves: map[*yaml.Node]bool{}}
	for i, st := range steps {
		scanSteps.Add(1)
		ts.why[i+1], ts.checkouts[i+1] = ts.why[i], ts.checkouts[i]
		if ts.why[i] != "" {
			continue
		}
		_, uses := get(st, "uses")
		if uses != nil && strings.HasPrefix(uses.Value, "actions/checkout@") {
			ts.checkouts[i+1]++
			ts.why[i+1] = checkoutRefusal(st)
			continue
		}
		if ts.checkouts[i] == 0 {
			continue
		}
		if _, r := get(st, "run"); r != nil && r.Kind == yaml.ScalarNode && ts.movesOf(r) {
			ts.why[i+1] = "a step before it runs git checkout or git switch (or worktree, or reset --hard)"
		} else if _, sh := get(st, "shell"); sh != nil && !bashShell(sh.Value) && r != nil && r.Kind == yaml.ScalarNode {
			ts.why[i+1] = "a step before it, or the step itself, sets shell: " + sh.Value + ", and the rewritten command is bash-only"
		}
	}
	return ts
}

// refusal is the answer for the pin at line `line` (0-based) of step si's
// script run.
func (ts *treeScan) refusal(si int, run string, line int) string {
	scanSteps.Add(1)
	if ts.why[si] != "" {
		return ts.why[si]
	}
	st := ts.steps[si]
	checkouts := ts.checkouts[si]
	if _, uses := get(st, "uses"); uses != nil && strings.HasPrefix(uses.Value, "actions/checkout@") {
		checkouts++
		if why := checkoutRefusal(st); why != "" {
			return why
		}
	} else if checkouts > 0 {
		if ts.gitBefore(si, run, line) {
			return "a step before it runs git checkout or git switch (or worktree, or reset --hard)"
		}
		if _, sh := get(st, "shell"); sh != nil && !bashShell(sh.Value) {
			return "a step before it, or the step itself, sets shell: " + sh.Value + ", and the rewritten command is bash-only"
		}
	}
	if checkouts == 0 {
		return "its job has no actions/checkout, so tools/ is not in the workspace"
	}
	return ""
}

// gitBefore reports whether the first `line` lines of run move the tree. A
// script that does not move it anywhere does not in any prefix; otherwise the
// first line that does is found once, by bisection, and kept.
func (ts *treeScan) gitBefore(si int, run string, line int) bool {
	key := gitKey{si: si}
	if _, r := get(ts.steps[si], "run"); r != nil {
		key = gitKey{n: r}
	}
	at, ok := ts.gitAt[key]
	if !ok {
		lines := strings.Split(run, "\n")
		at = -1
		scanSteps.Add(int64(len(run)))
		if gitMoves(run) {
			lo, hi := 0, len(lines) // smallest n with gitMoves(first n lines)
			for lo < hi {
				scanSteps.Add(int64(len(run)))
				mid := (lo + hi) / 2
				if gitMoves(strings.Join(lines[:mid], "\n")) {
					hi = mid
				} else {
					lo = mid + 1
				}
			}
			at = lo
		}
		ts.gitAt[key] = at
	}
	return at >= 0 && at <= line
}

// movesOf is gitMoves of a run scalar, computed once per node.
func (ts *treeScan) movesOf(r *yaml.Node) bool {
	m, ok := ts.moves[r]
	if !ok {
		scanSteps.Add(int64(len(r.Value)))
		m = gitMoves(r.Value)
		ts.moves[r] = m
	}
	return m
}

// sideModule is the module that will hold one version's tools.
type sideModule struct {
	name string   // directory under tools/
	ver  string   // the pinned version every package takes
	pkgs []string // sorted, unique
}

// splitPin cuts `pkg@ver` at the first '@', as cmd/go does (modload/list.go);
// ok is false when either side is empty.
func splitPin(a string) (pkg, ver string, ok bool) {
	pkg, ver, found := strings.Cut(a, "@")
	if !found || pkg == "" || ver == "" {
		return "", "", false
	}
	return pkg, ver, true
}

// findPins reads the workflows of one repository and returns every pin with
// the text each was read from: the rewrite works on that same text, so a pin's
// lines lie inside its file by construction.
func findPins(files []string) ([]pin, map[string][]byte, error) {
	var out []pin
	srcs := map[string][]byte{}
	for _, f := range files {
		src, err := readBounded(f)
		if err != nil {
			return nil, nil, err
		}
		srcs[f] = src
		scanSteps.Add(int64(len(src)))             // split and parsed once per file
		flines := strings.Split(string(src), "\n") // once per file
		var doc yaml.Node
		if err := yaml.Unmarshal(src, &doc); err != nil {
			return nil, nil, fmt.Errorf("%s: %w", f, err)
		}
		if len(doc.Content) == 0 {
			continue
		}
		_, jobs := get(doc.Content[0], "jobs")
		if jobs == nil || jobs.Kind != yaml.MappingNode {
			continue
		}
		for i := 1; i < len(jobs.Content); i += 2 {
			jobWhy := jobRefusal(doc.Content[0], jobs.Content[i])
			_, steps := get(jobs.Content[i], "steps")
			if steps == nil || steps.Kind != yaml.SequenceNode {
				continue
			}
			var js *jobScan // built once per job, on the first variable pin
			var ts *treeScan
			pinned := map[*yaml.Node][]goPinned{} // aliased steps share a node: parse it once
			for si, st := range steps.Content {
				scanSteps.Add(1)
				_, run := get(st, "run")
				if run == nil || run.Kind != yaml.ScalarNode {
					continue
				}
				base := runBase(run) - 1 // 0-based
				ps, seen := pinned[run]
				if !seen {
					ps = goPinnedSteps(run.Value)
					pinned[run] = ps
				}
				for _, p := range ps {
					scanSteps.Add(1)
					why := jobWhy
					if why == "" {
						if ts == nil {
							ts = newTreeScan(steps.Content)
						}
						why = ts.refusal(si, run.Value, p.Start)
					}
					dropped := ""
					if why == "" && p.Verb == "run" {
						var d []string
						d, why = droppableFlags(p.Flags)
						dropped = strings.Join(d, " ")
					}
					if why == "" {
						if base+p.End >= len(flines) || base+p.Start < 0 {
							why = "the command lies outside the file"
						} else {
							block := strings.Join(flines[base+p.Start:base+p.End+1], "\n")
							why = spanRefusal(block, p.Verb, p.Args, strings.Fields(dropped))
						}
					}
					first := len(out)
					cmdWhy := ""
					for _, a := range p.Args {
						scanSteps.Add(1)
						pkg, ver, ok := splitPin(a)
						if !ok {
							continue
						}
						raw, pwhy := ver, why
						if dynamicVersion(ver) {
							pwhy = varLeftAlone
							if name, isVar := versionVar(ver); isVar {
								if js == nil {
									js = newJobScan(doc.Content[0], jobs.Content[i], steps.Content)
								}
								if lit, w := resolveVar(name, doc.Content[0], jobs.Content[i], st, js, si); w == "" {
									ver, pwhy = lit, why
								}
							}
						}
						if pwhy != "" && cmdWhy == "" {
							cmdWhy = pwhy
						}
						out = append(out, pin{f, p.Verb, pkg, ver, base + p.Start, base + p.End, pwhy, dropped, raw})
					}
					// One command is rewritten whole or not at all: a refused
					// pin leaves its sibling pins alone too.
					for k := first; k < len(out) && cmdWhy != ""; k++ {
						out[k].refuse = cmdWhy
					}
				}
			}
		}
	}
	return out, srcs, nil
}

// planModules groups the pins by version and names each side module. A command
// whose arguments span two versions cannot take one -modfile: its pins are
// returned in skipped and left alone.
func planModules(pins []pin) (mods []sideModule, use map[string]string, skipped []pin) {
	type cmdKey struct {
		file       string
		start, end int
	}
	vers := map[cmdKey]map[string]bool{}
	for _, p := range pins {
		k := cmdKey{p.file, p.start, p.end}
		if vers[k] == nil {
			vers[k] = map[string]bool{}
		}
		vers[k][p.ver] = true
	}
	byVer := map[string]map[string]bool{}
	for _, p := range pins {
		if len(vers[cmdKey{p.file, p.start, p.end}]) > 1 {
			skipped = append(skipped, p)
			continue
		}
		if byVer[p.ver] == nil {
			byVer[p.ver] = map[string]bool{}
		}
		byVer[p.ver][p.pkg] = true
	}
	var versions []string
	for v := range byVer {
		versions = append(versions, v)
	}
	sort.Strings(versions)
	taken := map[string]bool{}
	use = map[string]string{} // version -> side module name
	for _, v := range versions {
		var pkgs []string
		for p := range byVer[v] {
			pkgs = append(pkgs, p)
		}
		sort.Strings(pkgs)
		name := sanitizeName(path.Base(pkgs[0]))
		if taken[name] {
			base := name + "-" + sanitizeName(v)
			name = base
			for n := 2; taken[name]; n++ {
				name = fmt.Sprintf("%s-%d", base, n)
			}
		}
		taken[name] = true
		use[v] = name
		mods = append(mods, sideModule{name, v, pkgs})
	}
	return mods, use, skipped
}

var nameBadRE = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

func sanitizeName(s string) string {
	s = strings.Trim(nameBadRE.ReplaceAllString(s, "-"), "-.")
	if s == "" {
		return "tools"
	}
	return s
}

// verbRE finds `go run` / `go install`, possibly split over a continuation.
var verbRE = regexp.MustCompile(`\bgo(\s|\\\n)+(run|install)\b`)

// rewriteLines rewrites the pinned commands of one file; it returns the new
// text and the number of pins rewritten.
func rewriteLines(src []byte, pins []pin, use map[string]string, skip map[pin]bool) ([]byte, int) {
	lines := strings.Split(string(src), "\n")
	n := 0
	done := map[[2]int]bool{} // a command with several pins is rewritten once
	for _, p := range pins {
		k := [2]int{p.start, p.end}
		if skip[p] || done[k] {
			continue
		}
		done[k] = true
		dir := `"${{ github.workspace }}/tools/` + use[p.ver] + `"`
		block := strings.Join(lines[p.start:p.end+1], "\n")
		at := strings.Index(block, p.text())
		if at < 0 {
			continue
		}
		loc := verbRE.FindAllStringIndex(block[:at], -1)
		if len(loc) == 0 {
			continue
		}
		v := loc[len(loc)-1]
		head, verb, tail := block[:v[0]], block[v[0]:v[1]], block[v[1]:]
		for _, q := range pins {
			if q.start == p.start && q.end == p.end && !skip[q] {
				tail = strings.Replace(tail, q.text(), q.pkg, 1)
			}
		}
		if p.verb == "install" {
			// go -C DIR install pkg: the side module is the main module.
			verb = "go -C " + dir + " install"
		} else {
			// "$(go -C DIR tool -n pkg)" is the built tool's path; the
			// arguments stay where they were, in the caller's directory.
			end := strings.Index(tail, p.pkg)
			if end < 0 {
				continue
			}
			end += len(p.pkg)
			if p.dropped == "" {
				tail = " tool -n" + tail[:end] + ")\"" + tail[end:]
			} else {
				tail = " tool -n " + p.pkg + ")\"" + tail[end:]
			}
			verb = `"$(`
			verb += `go -C ` + dir
			if strings.HasSuffix(strings.TrimRight(head, " \t"), ":") {
				// `run: "$(...)"` would open a YAML double-quoted scalar.
				verb = "env " + verb
			}
		}
		repl := strings.Split(head+verb+tail, "\n")
		lines = append(lines[:p.start], append(repl, lines[p.end+1:]...)...)
		n++
	}
	return []byte(strings.Join(lines, "\n")), n
}

// floating reports whether a version is a query (latest, master, v1) rather
// than a canonical release: `go get -tool pkg@latest` resolves it to whatever
// is newest today and go.mod keeps that.
func floating(ver string) bool {
	return semver.Canonical(ver) != ver
}

// resolvedVersion is the version go.mod requires for the module that holds pkg:
// the longest required module path that is pkg or a parent of it.
func resolvedVersion(gomod []byte, pkg string) (string, error) {
	f, err := modfile.ParseLax("go.mod", gomod, nil)
	if err != nil {
		return "", err
	}
	var reqs []*modfile.Require // nil-safe: a check removed above fails by value
	if f != nil {
		reqs = f.Require
	}
	best, ver := "", ""
	for _, r := range reqs {
		p := r.Mod.Path
		if (pkg == p || strings.HasPrefix(pkg, p+"/")) && len(p) > len(best) {
			best, ver = p, r.Mod.Version
		}
	}
	if best == "" {
		return "", fmt.Errorf("go.mod requires no module that holds %s", pkg)
	}
	return ver, nil
}

// buildModules creates (or completes) the side module of each of mods under
// dir/tools and returns the paths it wrote, relative to dir, and one "pinned
// pkg@query → version" line per tool asked for at a floating version.
func buildModules(out io.Writer, dir, module string, goRun goRunner, mods []sideModule) (changed, pinned []string, err error) {
	for _, m := range mods {
		rel := path.Join("tools", m.name)
		mdir := filepath.Join(dir, "tools", m.name)
		// check BEFORE creating anything (tools/ itself was checked above)
		if err := insideRepo(dir, mdir); err != nil {
			return nil, nil, err
		}
		if err := os.MkdirAll(mdir, 0o755); err != nil {
			return nil, nil, err
		}
		// a link, even to a place inside the repository, would run go on
		// another module (the root, for `..`): the directory must be real.
		for _, d := range []string{filepath.Join(dir, "tools"), mdir} {
			if fi, err := os.Lstat(d); err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
				return nil, nil, fmt.Errorf("refusing %s: it is a link or not a directory", d)
			}
		}
		if err := sideModuleFiles(mdir); err != nil {
			return nil, nil, err
		}
		if _, err := os.Stat(filepath.Join(mdir, "go.mod")); err != nil {
			if err := goRun(mdir, "mod", "init", module+"/"+rel); err != nil {
				return nil, nil, err
			}
			// tool directives need Go 1.24; `go get` raises it further if the
			// tool's own module asks for more.
			if err := goRun(mdir, "mod", "edit", "-go=1.24"); err != nil {
				return nil, nil, err
			}
		}
		for _, p := range m.pkgs {
			arg, err := goGetArg(p, m.ver)
			if err != nil {
				return nil, nil, err
			}
			if err := goRun(mdir, "get", "-tool", arg); err != nil {
				return nil, nil, err
			}
			if err := sideModuleFiles(mdir); err != nil {
				return nil, nil, err
			}
			if !floating(m.ver) {
				continue
			}
			gm, err := os.ReadFile(filepath.Join(mdir, "go.mod"))
			if err != nil {
				return nil, nil, err
			}
			v, err := resolvedVersion(gm, p)
			if err != nil {
				return nil, nil, err
			}
			line := fmt.Sprintf("pinned %s@%s → %s", p, m.ver, v)
			fmt.Fprintln(out, line)
			pinned = append(pinned, line)
		}
		// no sideModuleFiles here: every `go get` above is followed by one, and
		// nothing between the last of them and tidy touches the directory
		if err := goRun(mdir, "mod", "tidy"); err != nil {
			return nil, nil, err
		}
		changed = append(changed, path.Join(rel, "go.mod"), path.Join(rel, "go.sum"))
		fmt.Fprintf(out, "side module %s pins %s at %s\n", rel, strings.Join(m.pkgs, ", "), m.ver)
	}
	return changed, pinned, nil
}

// fixResult is what one --fix run did: the paths it wrote or changed (relative
// to dir), one "pinned pkg@query → version" line per tool frozen at a floating
// version, whether the go run/install pins were rewritten, and how many
// cover-total gates became `covblocks --max 0`.
type fixResult struct {
	changed, pinned []string
	pinsDone        bool
	gates           int
}

// fixRepo is fixRepoFull without the account of what kind of change it made.
func fixRepo(out io.Writer, dir, module string, goRun goRunner) (changed, pinned []string, err error) {
	r, err := fixRepoFull(out, dir, module, goRun)
	return r.changed, r.pinned, err
}

// fixRepoFull rewrites one repository in two passes: the go run/install
// pkg@version steps, then the rounded cover-total gates. The second reads the
// files the first wrote.
func fixRepoFull(out io.Writer, dir, module string, goRun goRunner) (fixResult, error) {
	var r fixResult
	changed, pinned, err := fixPins(out, dir, module, goRun)
	if err != nil {
		return fixResult{}, err
	}
	r.changed, r.pinned, r.pinsDone = changed, pinned, len(changed) > 0
	gc, gp, n, err := fixCoverGates(out, dir, module, goRun)
	if err != nil {
		return fixResult{}, err
	}
	r.changed = appendNew(r.changed, gc...)
	r.pinned = append(r.pinned, gp...)
	r.gates = n
	return r, nil
}

// appendNew appends the elements of add that dst does not hold yet.
func appendNew(dst []string, add ...string) []string {
	for _, a := range add {
		if !slices.Contains(dst, a) {
			dst = append(dst, a)
		}
	}
	return dst
}

// fixPins rewrites the go run/install pkg@version steps. It returns the paths
// it wrote or changed, relative to dir, and one "pinned pkg@query → version"
// line per tool that was asked for at a floating version and so was frozen at
// what that resolved to.
func fixPins(out io.Writer, dir, module string, goRun goRunner) (changed, pinned []string, err error) {
	wfs, _ := filepath.Glob(filepath.Join(dir, ".github", "workflows", "*.y*ml"))
	sort.Strings(wfs)
	if len(wfs) == 0 {
		return nil, nil, fmt.Errorf("no .github/workflows under %s", dir)
	}
	// A workflow or tools/ that is a symlink would be read and written outside
	// the repository, and `--commit` would stage the unchanged link.
	for _, f := range wfs {
		if err := insideRepo(dir, f); err != nil {
			return nil, nil, err
		}
	}
	if err := insideRepo(dir, filepath.Join(dir, "tools")); err != nil {
		return nil, nil, err
	}
	pins, srcs, err := findPins(wfs)
	if err != nil {
		return nil, nil, err
	}
	if len(pins) == 0 {
		fmt.Fprintln(out, "nothing to fix: no go run/go install pkg@version in a run: step")
		return nil, nil, nil
	}
	var ok []pin
	said := map[[2]int]bool{}
	for _, p := range pins {
		if p.refuse == "" {
			ok = append(ok, p)
			if p.dropped != "" {
				fmt.Fprintf(out, "dropping %s: %s:%d (output-only; go tool takes only -n) (%s@%s)\n", p.dropped, filepath.Base(p.file), p.start+1, p.pkg, p.ver)
			}
			continue
		}
		k := [2]int{p.start, p.end}
		if !said[k] {
			said[k] = true
			fmt.Fprintf(out, "left alone: %s:%d %s (%s@%s)\n", filepath.Base(p.file), p.start+1, p.refuse, p.pkg, p.ver)
		}
	}
	if len(ok) == 0 {
		fmt.Fprintln(out, "nothing fixed: every step was left alone")
		return nil, nil, nil
	}
	pins = ok
	// Rewrite in memory first and keep only the files whose rewrite parses, so
	// that a side module is made only for a pin some written file will use.
	var (
		mods    []sideModule
		use     map[string]string
		skipped []pin
		nexts   map[string][]byte
		counts  map[string]int
		order   []string
	)
	for {
		mods, use, skipped = planModules(pins)
		skip := map[pin]bool{}
		for _, p := range skipped {
			skip[p] = true
		}
		byFile := map[string][]pin{}
		order = nil
		for _, p := range pins {
			if byFile[p.file] == nil {
				order = append(order, p.file)
			}
			byFile[p.file] = append(byFile[p.file], p)
		}
		nexts, counts = map[string][]byte{}, map[string]int{}
		bad := map[string]bool{}
		for _, f := range order {
			ps := byFile[f]
			// Bottom-up, so a rewrite that changes the line count leaves the
			// positions of the pins above it valid.
			sort.SliceStable(ps, func(i, j int) bool { return ps[i].start > ps[j].start })
			next, n := rewriteLines(srcs[f], ps, use, skip)
			if n == 0 {
				continue
			}
			var chk yaml.Node
			if err := yaml.Unmarshal(next, &chk); err != nil {
				fmt.Fprintf(out, "left alone: %s the rewrite does not parse as YAML (%v)\n", filepath.Base(f), err)
				bad[f] = true
				continue
			}
			nexts[f], counts[f] = next, n
		}
		if len(bad) == 0 {
			break
		}
		var keep []pin
		for _, p := range pins {
			if !bad[p.file] {
				keep = append(keep, p)
			}
		}
		pins = keep
		if len(pins) == 0 {
			fmt.Fprintln(out, "nothing fixed: every step was left alone")
			return nil, nil, nil
		}
	}
	for _, p := range skipped {
		fmt.Fprintf(out, "left alone: %s:%d mixes versions in one command (%s@%s)\n", filepath.Base(p.file), p.start+1, p.pkg, p.ver)
	}
	changed, pinned, err = buildModules(out, dir, module, goRun, mods)
	if err != nil {
		return nil, nil, err
	}
	// `go get` ran for seconds: a workflow edited meanwhile must not be
	// overwritten from the old read. Check every file before writing any.
	for _, f := range order {
		if _, ok := nexts[f]; !ok {
			continue
		}
		if err := plainFile(f); err != nil {
			return nil, nil, err
		}
		if err := insideRepo(dir, f); err != nil {
			return nil, nil, err
		}
		cur, err := os.ReadFile(f)
		if err != nil {
			return nil, nil, err
		}
		if !bytes.Equal(cur, srcs[f]) {
			return nil, nil, fmt.Errorf("refusing to write %s: it changed while the side modules were built; run wfaudit --fix again", f)
		}
	}
	for _, f := range order {
		next, ok := nexts[f]
		if !ok {
			continue
		}
		n := counts[f]
		if err := writeAtomic(f, next); err != nil {
			return nil, nil, err
		}
		rel, _ := filepath.Rel(dir, f)
		changed = append(changed, filepath.ToSlash(rel))
		fmt.Fprintf(out, "rewrote %d step(s) in %s\n", n, rel)
	}
	return changed, pinned, nil
}

// maxWorkflowBytes bounds a workflow file the fixer reads: real ones are a few
// tens of KiB, and the scans cost time in proportion to the size.
const maxWorkflowBytes = 1 << 20

func readBounded(f string) ([]byte, error) {
	fh, err := os.Open(f)
	if err != nil {
		return nil, err
	}
	defer fh.Close()
	b, err := io.ReadAll(io.LimitReader(fh, maxWorkflowBytes+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxWorkflowBytes {
		return nil, fmt.Errorf("refusing %s: larger than %d bytes", f, maxWorkflowBytes)
	}
	return b, nil
}

// writeAtomic replaces the regular file f with data: a temporary file in the
// same directory, then a rename, which replaces a link rather than following
// it. A link found at f is refused first.
func writeAtomic(f string, data []byte) error {
	if err := plainFile(f); err != nil {
		return err
	}
	st, err := os.Stat(f)
	if err != nil {
		return err
	}
	if st.Mode().Perm()&0o200 == 0 {
		// a rename would replace it though the owner marked it read-only
		return fmt.Errorf("refusing %s: it is not writable", f)
	}
	tmp, err := os.CreateTemp(filepath.Dir(f), ".wfaudit-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	_, werr := tmp.Write(data)
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(name, st.Mode().Perm())
	}
	if werr == nil {
		werr = os.Rename(name, f)
	}
	if werr != nil {
		os.Remove(name)
	}
	return werr
}

// insideRepo refuses a path that exists and whose real location (symlinks
// resolved) is not under the real repository directory. A path that does not
// exist yet is fine: it will be created under dir.
func insideRepo(dir, p string) error {
	if _, err := os.Lstat(p); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(root, real)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("refusing %s: it resolves to %s, outside the repository", p, real)
	}
	return nil
}

// commitFiles stages the paths and commits them with msg on the current branch.
func commitFiles(dir string, paths []string, msg string) error {
	add := exec.Command("git", append([]string{"-C", dir, "add", "--"}, paths...)...)
	if b, err := add.CombinedOutput(); err != nil {
		return fmt.Errorf("git add: %w\n%s", err, b)
	}
	c := exec.Command("git", "-C", dir, "commit", "-q", "-F", "-")
	c.Stdin = strings.NewReader(msg)
	if b, err := c.CombinedOutput(); err != nil {
		return fmt.Errorf("git commit: %w\n%s", err, b)
	}
	return nil
}

// sideModulePath is the module path prefix of the side modules: the checkout's
// own github.com/owner/repo, or example.invalid when there is no origin.
func sideModulePath(dir string) string {
	if slug, err := originSlug(dir); err == nil {
		return "github.com/" + slug
	}
	return "example.invalid/" + sanitizeName(filepath.Base(dir))
}

func usageError(errw io.Writer, msg string) int {
	fmt.Fprintln(errw, "wfaudit:", msg)
	return 2
}

// runFix is the --fix mode: exactly one repository.
func runFix(out, errw io.Writer, opt fixOpts, dirs []string) int {
	return runFixWith(out, errw, opt, dirs, execGo)
}

// fixOpts are the flags of --fix.
type fixOpts struct {
	commit   bool
	trailers []string // "Key: value", appended to the commit message
}

// trailerRE is the shape git interpret-trailers reads: a token, a colon, a value.
var trailerRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*:[ \t]*[^\s][^\r\n]*$`)

func runFixWith(out, errw io.Writer, opt fixOpts, dirs []string, goRun goRunner) int {
	if len(dirs) != 1 {
		return usageError(errw, "--fix takes exactly one repository directory")
	}
	if len(opt.trailers) > 0 && !opt.commit {
		return usageError(errw, "--trailer needs --commit")
	}
	for _, t := range opt.trailers {
		if !trailerRE.MatchString(t) {
			return usageError(errw, fmt.Sprintf("--trailer %q is not \"Key: value\"", t))
		}
	}
	dir := dirs[0]
	res, err := fixRepoFull(out, dir, sideModulePath(dir), goRun)
	if err != nil {
		return usageError(errw, err.Error())
	}
	changed, pinned := res.changed, res.pinned
	if opt.commit && len(changed) > 0 {
		msg := commitMessage(res)
		if len(pinned) > 0 {
			msg += "\n" + strings.Join(pinned, "\n") + "\n"
		}
		if len(opt.trailers) > 0 {
			msg += "\n" + strings.Join(opt.trailers, "\n") + "\n"
		}
		if err := commitFiles(dir, changed, msg); err != nil {
			return usageError(errw, err.Error())
		}
		fmt.Fprintln(out, "committed", len(changed), "file(s)")
	}
	return 0
}

// commitMessage is the message --commit gives: the pin text when only pins were
// rewritten (unchanged), the cover-gate text when only gates were, both when
// both.
func commitMessage(res fixResult) string {
	const pinsBody = "`go run`/`go install pkg@version` also looks up the deprecation of the module's NEWEST\n" +
		"release against sum.golang.org, so a fresh tag turns CI red for ~30 minutes.\n"
	const gatesBody = "A coverage gate on the rounded total of `go tool cover -func` prints 99.95% as 100.0%,\n" +
		"so one uncovered statement passes; `covblocks --max 0` counts uncovered blocks.\n"
	const tail = "Written by wfaudit --fix (go-fleettools/fleettools).\n"
	switch {
	case res.gates > 0 && res.pinsDone:
		return "ci: read pinned tools from a tools/ side module; gate coverage with covblocks --max 0\n\n" + pinsBody + gatesBody + tail
	case res.gates > 0:
		return "ci: gate coverage with covblocks --max 0, not the rounded go tool cover -func total\n\n" + gatesBody + tail
	}
	return "ci: read pinned tools from a tools/ side module, not go run/install pkg@version\n\n" + pinsBody + tail
}

// plainFile refuses p when it is a symlink: go mod reads and writes go.mod and
// go.sum of a side module, and through a link it would write anywhere. A path
// that does not exist yet is fine.
func plainFile(p string) error {
	fi, err := os.Lstat(p)
	if err == nil {
		if fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing %s: it is a symlink", p)
		}
		return nil
	}
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// sideModuleFiles refuses a side module directory that is not a directory and
// a go.mod or go.sum that is a symlink.
func sideModuleFiles(mdir string) error {
	if fi, err := os.Stat(mdir); err != nil {
		return err
	} else if !fi.IsDir() {
		return fmt.Errorf("refusing %s: not a directory", mdir)
	}
	for _, n := range []string{"go.mod", "go.sum"} {
		if err := plainFile(filepath.Join(mdir, n)); err != nil {
			return err
		}
	}
	return nil
}
