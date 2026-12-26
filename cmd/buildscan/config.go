package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
)

// config is one build configuration: what GOOS, GOARCH and build tags some
// step of some workflow compiles under.
//
// A configuration is a PAIR plus tags, never three independent sets. A job
// that runs `go test ./...` on ubuntu and then `GOOS=js GOARCH=wasm go build`
// declares two configurations -- linux/amd64 and js/wasm -- and taking the
// union of the GOOS values and the union of the GOARCH values would invent
// linux/wasm, a configuration nobody compiles and the Go toolchain refuses.
// So each step is read on its own and contributes its own pair.
// A configuration also belongs to a PLACE. `go test ./...` at the root of a
// multi-module repository stops at every nested go.mod, so a lane that
// compiles the root for js/wasm says nothing about a submodule -- and the
// first version of this tool reported two such submodules as broken under
// js/wasm when nothing had ever asked them to build there. Two findings out of
// three were invented. So each configuration carries the directory its step
// runs in, and is compared only against the module that directory is in.
type config struct {
	goos, goarch string
	tags         []string   // sorted, from -tags
	cgo          cgoSetting // what the workflow says about CGO_ENABLED, if anything
	dir          string     // the step's working directory, relative; "." at the root
	where        string     // workflow file and job, for the report
	files        []string   // `go run x.go`: the files the step compiles, when it names them
	// tests: the command compiles test files (`go test`, `go vet`). A plain
	// `go build`/`install`/`run` does not, so vetting its tree WITH tests
	// reported a package that only a tagged test build needs (garm's
	// internal/testing) as broken under the untagged build.
	tests bool
	// pkgs: the packages the command names, "./..." when it names none.
	pkgs []string
	// native: the target is the runner's own platform, so a cgo-using build is
	// compiled with cgo ON there unless the step pins CGO_ENABLED. A
	// cross-compile has cgo off by default, as the Go toolchain does.
	native bool
	// external: the step compiles in a directory outside the checkout (`cd
	// /tmp/crossout && go build .`). It counts as a lane for coverage, falling
	// back to the root as before, but there is nothing of this tree to vet:
	// vetting "." at the root said "no Go files" on go-simd/highway.
	external bool
	// testOnly: the CI compiles this only through `go test`, whose built-in vet
	// runs a high-confidence subset (see testVetFlags), not the full `go vet`.
	testOnly bool
	// off: the flags of the default branch CI's whole-tree vet for the module
	// being vetted (wholeTreeFlags). Set by vetLanes, never read from a lane, so
	// not in key() either.
	off []string
	// goroot: the checkout is a Go toolchain fork; vet with its own bin/go
	// (gorootTool, the validated path, whose identity gorootFI re-checks before
	// every exec). Set by vetGoroot only, never read from a workflow, so none of
	// the three is in key().
	goroot     string
	gorootTool string
	gorootFI   os.FileInfo
	// onHost, when set, is turned true by vetModule if it vetted this
	// configuration as the host platform instead. An out-parameter, not part of
	// the configuration, so not in key().
	onHost *bool
}

// vetVerbRE finds a `go vet` command among a step's commands.
var vetVerbRE = regexp.MustCompile(`(?:^|[\s;&|(])go\s+vet\b`)

// goTestOnly reports whether the command compiles tests through `go test` and
// no `go vet` is run beside it.
func goTestOnly(run string, tests bool) bool {
	return tests && !vetVerbRE.MatchString(run)
}

// goVerbRE finds a go command that compiles, capturing its verb.
var goVerbRE = regexp.MustCompile(`^go\s+(test|build|vet|install|run)\b`)

// valueFlags are the go command flags whose next word is their value, so that
// `-o /dev/null` or `-tags testing` do not read as package arguments.
var valueFlags = map[string]bool{
	"-C": true, "-o": true, "-tags": true, "-mod": true, "-ldflags": true, "-gcflags": true,
	"-asmflags": true, "-timeout": true, "-run": true, "-parallel": true,
	"-count": true, "-p": true, "-coverprofile": true, "-covermode": true,
	"-coverpkg": true, "-bench": true, "-benchtime": true, "-cpu": true,
	"-vettool": true, "-modfile": true, "-overlay": true, "-pkgdir": true,
	"-buildvcs": false, "-exec": true, "-skip": true, "-shuffle": true,
	"-fuzz": true, "-fuzztime": true, "-gccgoflags": true, "-toolexec": true,
	"-trimpath": false,
}

// shellFields splits a command into words, keeping quoted text together and
// dropping the quotes. It is not a shell: it reads what a go command line says.
func shellFields(s string) []string {
	var out []string
	var cur strings.Builder
	var quote rune
	has := false
	for _, r := range s {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote, has = r, true
		case r == ' ' || r == '\t' || r == '\n' || r == '\r':
			if has || cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
				has = false
			}
		default:
			cur.WriteRune(r)
		}
	}
	if has || cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

var segmentRE = regexp.MustCompile(`&&|\|\||[;|\n]`)

// goCommandsOf reads what a command line compiles: whether any go command in
// it compiles test files, and the packages the commands name (sorted; "./..."
// for a command that names none). ⛔ Both matter. A `go build ./cmd/garm-cli`
// does not compile the rest of the module, and vetting ./... for it reported a
// cgo package the lane never builds; a `go build` has no test files, and vetting
// them reported a package only a tagged test build needs.
func goCommandsOf(run string) (tests bool, pkgs []string) {
	seen := map[string]bool{}
	for _, seg := range segmentRE.Split(run, -1) {
		seg = strings.TrimSpace(seg)
		// An assignment prefix (`GOOS=js go build`) is not part of the command.
		f := shellFields(seg)
		for len(f) > 0 && strings.Contains(f[0], "=") && !strings.HasPrefix(f[0], "-") {
			f = f[1:]
		}
		m := goVerbRE.FindStringSubmatch(strings.Join(f, " "))
		if m == nil {
			continue
		}
		if m[1] == "test" || m[1] == "vet" {
			tests = true
		}
		named, unreadable := false, false
		for i := 2; i < len(f); i++ {
			a := f[i]
			switch {
			case strings.HasPrefix(a, "-"):
				if valueFlags[a] {
					i++
				}
			case strings.ContainsAny(a, "$`"):
				// `./cmd/${bin}` names packages this tool cannot read: the whole
				// tree is the answer that drops nothing.
				if strings.HasPrefix(a, "./") || a == "." {
					unreadable = true
				}
			case a == "." || strings.HasPrefix(a, "./"):
				seen[a] = true
				named = true
			}
		}
		if !named || unreadable {
			seen["./..."] = true
		}
	}
	if seen["./..."] {
		// the whole tree contains every package another command names
		seen = map[string]bool{"./...": true}
	}
	for p := range seen {
		pkgs = append(pkgs, p)
	}
	sort.Strings(pkgs)
	if len(pkgs) == 0 {
		pkgs = []string{"./..."}
	}
	return tests, pkgs
}

// nativeOn reports whether goos/goarch is what one of the job's runners is.
func nativeOn(goos, goarch string, host []string) bool {
	for _, h := range host {
		if os_, arch, ok := hostPair(h); ok && os_ == goos && arch == goarch {
			return true
		}
	}
	return false
}

// runFilesOf returns the .go files a `go run` command names, in order, or nil
// when it is not a `go run` of files (a package, a directory, or another verb).
// ⛔ `go run -tags=examples examples/example.go` compiles ONE file; vetting
// ./... under its tags compiled the whole tree, where several files each
// declare main, and called the tree broken.
func runFilesOf(run string) []string {
	f := strings.Fields(run)
	for i := 0; i+1 < len(f); i++ {
		if f[i] != "go" || f[i+1] != "run" {
			continue
		}
		var out []string
		for _, a := range f[i+2:] {
			if strings.HasPrefix(a, "-") && len(out) == 0 {
				continue
			}
			if !strings.HasSuffix(a, ".go") {
				break
			}
			out = append(out, a)
		}
		return out
	}
	return nil
}

// generatorRun reports whether a command is a `go run` that invokes a generator
// rather than building the tree: it has its own module file (`-modfile`, which
// is what brings the generator's dependencies in, so vetting its file against
// the root go.mod cannot resolve them), or it names a file through a shell
// variable (`${g}_amd64_gen.go`), which this tool cannot read.
// ⛔ Reading such a step as a configuration reported go-simd/floats'
// "generated assembly is current" lanes as configurations the tree does not
// compile under, and refused every platform-specific push there. The step is
// not judged.
func generatorRun(run string) bool {
	f := shellFields(run)
	for i := 0; i+1 < len(f); i++ {
		if f[i] != "go" || f[i+1] != "run" {
			continue
		}
		for _, a := range f[i+2:] {
			if a == "-modfile" || strings.HasPrefix(a, "-modfile=") {
				return true
			}
			if strings.HasSuffix(a, ".go") && strings.ContainsAny(a, "$`") {
				return true
			}
		}
		return false
	}
	return false
}

// key identifies a configuration for deduplication, without its provenance:
// twenty jobs compiling linux/amd64 are one configuration, named once.
func (c config) key() string {
	return c.vetKey() + " p=" + strings.Join(c.pkgs, " ")
}

// vetKey is the key without the packages: configurations that differ only in
// which packages a command names are compiled together, over the union.
func (c config) vetKey() string {
	return c.goos + "/" + c.goarch + " " + strings.Join(c.tags, ",") + " @" + c.dir + " " + strings.Join(c.files, " ") +
		fmt.Sprintf(" t=%v n=%v c=%d x=%v o=%v", c.tests, c.native, c.cgo, c.external, c.testOnly)
}

// mergeVet folds configurations that differ only in their packages into one,
// whose packages are the union ("./..." contains every other).
func mergeVet(cfgs []config) []config {
	var out []config
	at := map[string]int{}
	for _, c := range cfgs {
		i, ok := at[c.vetKey()]
		if !ok {
			at[c.vetKey()] = len(out)
			out = append(out, c)
			continue
		}
		seen := map[string]bool{}
		for _, p := range append(slices.Clone(out[i].pkgs), c.pkgs...) {
			seen[p] = true
		}
		var pkgs []string
		if seen["./..."] {
			pkgs = []string{"./..."}
		} else {
			for p := range seen {
				pkgs = append(pkgs, p)
			}
			sort.Strings(pkgs)
		}
		out[i].pkgs = pkgs
	}
	return out
}

func (c config) String() string {
	s := c.goos + "/" + c.goarch
	if len(c.tags) > 0 {
		s += " -tags=" + strings.Join(c.tags, ",")
	}
	if c.dir != "" && c.dir != "." {
		s += " in " + c.dir
	}
	return s
}

// unresolved is something a workflow does that cannot be read here: the
// configuration is real but its value is not in the file.
//
// Same rule as testscan and judgescan: what cannot be resolved is reported as
// unresolved, never guessed. A GOOS read from a variable this tool cannot see
// would otherwise be reported as the literal `${{ env.TARGET }}`, and a file
// that only that configuration compiles would be named as compiled by nobody.
type unresolved struct {
	where string
	what  string
}

// hostOS maps a runs-on label to the GOOS the runner has. The label names an
// image, not a target: windows-latest compiles windows/amd64 unless the step
// says otherwise.
var hostOS = map[string]string{
	"ubuntu":  "linux",
	"macos":   "darwin",
	"windows": "windows",
}

// hostArch is the GOARCH of a runner image. GitHub's arm runners carry it in
// the label (ubuntu-24.04-arm, macos-14-arm64); macos-14 and later are arm64
// whether they say so or not, which is why the default is not simply amd64.
func hostArch(label string) (string, bool) {
	l := strings.ToLower(label)
	switch {
	case strings.Contains(l, "arm64"), strings.HasSuffix(l, "-arm"):
		return "arm64", true
	case strings.HasPrefix(l, "macos"):
		// macos-13 is the last amd64 image; macos-14, macos-15 and
		// macos-latest are arm64.
		if strings.HasPrefix(l, "macos-12") || strings.HasPrefix(l, "macos-13") {
			return "amd64", true
		}
		return "arm64", true
	case strings.HasPrefix(l, "ubuntu"), strings.HasPrefix(l, "windows"):
		return "amd64", true
	}
	return "", false
}

// goCmdRE finds a step that compiles: the configuration of a `go test`,
// `go build`, `go vet`, `go install` or `go run` is what decides which files
// exist.
//
// ⛔ `go run` belongs here, and leaving it out cost a false finding on the
// first real run: go-crdt/collab's tools/ module was reported as compiled by
// nobody, and the lane that compiles it says `cd tools && go run ./covergate`.
// It compiles only the package it names rather than ./..., so counting it as
// cover for the module says slightly more than the lane does -- which is the
// direction this tool errs in deliberately, since the alternative was naming a
// module that is built.
//
// `go mod download` and `go generate` are deliberately not here: the first
// compiles nothing, and what the second runs is not in the file.
var goCmdRE = regexp.MustCompile(`\bgo\s+(?:test|build|vet|install|run)\b`)

// assignRE finds a shell assignment on the same command: `GOOS=js go build`,
// and also the `GOOS: js` of an env block.
func assignRE(name string) *regexp.Regexp {
	return regexp.MustCompile(`\b` + name + `\s*[:=]\s*["']?([A-Za-z0-9_.]+)["']?`)
}

// anyAssignRE matches an assignment to ANY value, readable or not.
//
// ⛔ The pair of regexps is the point. A strict one that does not match says
// nothing about whether the variable was set: `GOOS=$TARGET go build ./...`
// gave no value, fell through to the job's env, found nothing there either,
// and was reported as the RUNNER's configuration -- a step that compiles
// something nobody here can name, reported as linux/amd64. Caught by its own
// test before it ever ran on a repository, which is the only reason this
// comment is about a fixture and not about a false report.
func anyAssignRE(name string) *regexp.Regexp {
	return regexp.MustCompile(`\b` + name + `\s*[:=]\s*(\S+)`)
}

var (
	goosRE      = assignRE("GOOS")
	goarchRE    = assignRE("GOARCH")
	goosAnyRE   = anyAssignRE("GOOS")
	goarchAnyRE = anyAssignRE("GOARCH")
	// tagsRE: -tags=a,b or -tags a,b, the second being what gofmt-ed
	// workflows tend to carry.
	tagsRE = regexp.MustCompile(`-tags[= ]["']?([A-Za-z0-9_.,]+)["']?`)
	// exprRE marks a value this tool cannot resolve: a GitHub expression that
	// is not a matrix key already expanded, or a shell variable.
	exprRE = regexp.MustCompile(`\$\{\{|\$[A-Za-z_{(]`)
)

// workflow is as much of a workflow file as this tool reads.
type workflow struct {
	Name string            `yaml:"name"`
	Env  map[string]string `yaml:"env"`
	Jobs map[string]job    `yaml:"jobs"`
}

type job struct {
	Name     string            `yaml:"name"`
	RunsOn   yaml.Node         `yaml:"runs-on"`
	Env      map[string]string `yaml:"env"`
	Defaults struct {
		Run struct {
			WorkingDirectory string `yaml:"working-directory"`
		} `yaml:"run"`
	} `yaml:"defaults"`
	Strategy struct {
		Matrix yaml.Node `yaml:"matrix"`
	} `yaml:"strategy"`
	Steps []struct {
		Name             string            `yaml:"name"`
		Run              string            `yaml:"run"`
		Env              map[string]string `yaml:"env"`
		WorkingDirectory string            `yaml:"working-directory"`
	} `yaml:"steps"`
}

// configsOf reads every workflow in dir/.github/workflows and returns the
// configurations they compile under, deduplicated, plus what could not be
// resolved and the number of workflow files seen.
func configsOf(dir string) (cfgs []config, open []unresolved, files int, err error) {
	paths, err := filepath.Glob(filepath.Join(dir, ".github", "workflows", "*.y*ml"))
	if err != nil {
		return nil, nil, 0, err
	}
	seen := map[string]config{}
	for _, p := range paths {
		src, err := os.ReadFile(p)
		if err != nil {
			return nil, nil, 0, err
		}
		files++
		got, un := configsOfWorkflow(filepath.Base(p), src)
		for _, c := range got {
			if _, ok := seen[c.key()]; !ok {
				seen[c.key()] = c
			}
		}
		open = append(open, un...)
	}
	for _, c := range seen {
		cfgs = append(cfgs, c)
	}
	sort.Slice(cfgs, func(i, j int) bool { return cfgs[i].key() < cfgs[j].key() })
	return cfgs, open, files, nil
}

// configsOfWorkflow reads one workflow's text.
func configsOfWorkflow(name string, src []byte) (cfgs []config, open []unresolved) {
	var wf workflow
	if err := yaml.Unmarshal(src, &wf); err != nil {
		// A workflow this tool cannot parse is reported, not skipped: a file
		// read as empty would make every configuration in it invisible, and
		// "compiled by no lane" is then a statement about the parser.
		return nil, []unresolved{{where: name, what: fmt.Sprintf("could not be parsed: %v", err)}}
	}
	for jobID, j := range wf.Jobs {
		where := name + ": " + jobID
		if j.Name != "" && !strings.Contains(j.Name, "${{") {
			where = name + ": " + j.Name
		}
		for _, m := range expand(j.Strategy.Matrix) {
			got, un := configsOfJob(where, wf.Name, wf.Env, j, m)
			cfgs = append(cfgs, got...)
			open = append(open, un...)
		}
	}
	return cfgs, open
}

// configsOfJob reads one job under one matrix combination.
//
// ⛔ ${GITHUB_WORKFLOW} is the workflow's `name:` and is read as such: jcmturner/gokrb5's
// v8 workflow is `name: v8` and runs `cd ${GITHUB_WORKFLOW} && go test ./...`, which
// named a directory that does not exist and left its module with no lane.
func configsOfJob(where, wfName string, wfEnv map[string]string, j job, m map[string]string) (cfgs []config, open []unresolved) {
	host := substAll(runsOnLabels(j.RunsOn), m)
	// The job's defaults: the workflow's env, then the job's, each substituted.
	base := merge(subst(wfEnv, m), subst(j.Env, m))

	for _, st := range j.Steps {
		block := substText(st.Run, m)
		if wfName != "" && !strings.ContainsAny(wfName, " \t$/\\\"'") {
			block = strings.NewReplacer("${GITHUB_WORKFLOW}", wfName, "$GITHUB_WORKFLOW", wfName).Replace(block)
		}
		if !goCmdRE.MatchString(block) {
			continue
		}
		env := merge(base, subst(st.Env, m))
		for _, run := range commandsOf(block) {
			if generatorRun(run) {
				continue
			}
			first := len(cfgs)
			goos := firstOf(goosRE, run, env["GOOS"])
			goarch := firstOf(goarchRE, run, env["GOARCH"])
			tags := tagsOf(run, env)
			cgo := cgoOf(run, env["CGO_ENABLED"])
			wd := workingDir(substText(st.WorkingDirectory, m), substText(j.Defaults.Run.WorkingDirectory, m), run)
			files := runFilesOf(run)

			what := st.Name
			if what == "" {
				what = firstLine(run)
			}
			if exprRE.MatchString(goos) || exprRE.MatchString(goarch) ||
				set(goosAnyRE, run, env["GOOS"]) != (goos != "") ||
				set(goarchAnyRE, run, env["GOARCH"]) != (goarch != "") {
				open = append(open, unresolved{where: where, what: "GOOS/GOARCH comes from a value not in the file: " + what})
				continue
			}
			if goos != "" && goarch == "" {
				// GOOS alone is a real configuration: the arch stays the host's.
				// js is the exception that matters, since js only has wasm.
				if goos == "js" {
					goarch = "wasm"
				}
			}
			switch {
			case goos != "" && goarch != "":
				cfgs = append(cfgs, config{goos: goos, goarch: goarch, tags: tags, cgo: cgo, dir: wd, where: where, files: files})
			case goos != "" || goarch != "":
				// One half given, the other the runner's: one configuration per
				// host this job runs on.
				for _, h := range host {
					os_, arch, ok := hostPair(h)
					if !ok {
						open = append(open, unresolved{where: where, what: "cannot tell what a " + h + " runner compiles"})
						continue
					}
					if goos != "" {
						os_ = goos
					}
					if goarch != "" {
						arch = goarch
					}
					cfgs = append(cfgs, config{goos: os_, goarch: arch, tags: tags, cgo: cgo, dir: wd, where: where, files: files})
				}
			default:
				for _, h := range host {
					os_, arch, ok := hostPair(h)
					if !ok {
						open = append(open, unresolved{where: where, what: "cannot tell what a " + h + " runner compiles"})
						continue
					}
					cfgs = append(cfgs, config{goos: os_, goarch: arch, tags: tags, cgo: cgo, dir: wd, where: where, files: files})
				}
			}
			tests, pkgs := goCommandsOf(run)
			for i := first; i < len(cfgs); i++ {
				cfgs[i].tests = tests
				cfgs[i].testOnly = goTestOnly(run, tests)
				cfgs[i].pkgs = pkgs
				cfgs[i].native = nativeOn(cfgs[i].goos, cfgs[i].goarch, host)
				cfgs[i].external = cfgs[i].dir == "." && cdLeavesTree(run)
			}
		}
	}
	return cfgs, open
}

// commandsOf splits a `run:` block into the commands that compile, so that a
// step holding two of them is read as two configurations.
//
// ⛔ ONE CONFIGURATION PER STEP WAS WRONG, and using this tool is what said
// so. go-agentsync/agentsync's lane was first written as
//
//	run: |
//	  GOOS=darwin GOARCH=arm64 go vet ./...
//	  GOOS=darwin GOARCH=amd64 go vet ./...
//
// and buildscan listed ONE of them: the regexps read the whole block and take
// their first match, so the second invocation was invisible. The workflow was
// rewritten as two steps to work around it, with a comment saying why -- which
// is a tool making its reader carry its limitation.
//
// Three things it has to keep right, and each is a test:
//
//   - a BACKSLASH continues a command onto the next line, and the packages
//     are routinely on that next line. Joined before splitting, which is the
//     lesson testscan learnt when `go test … \` + `./...` read as naming no
//     packages at all.
//   - `&&` stays INSIDE one command, because `cd tools && go run ./covergate`
//     is where the working directory comes from.
//   - an assignment on its OWN line applies to the commands after it:
//     `export GOOS=js` then `go test ./...` is one configuration, js/wasm,
//     and splitting naively would lose the GOOS the whole block had.
func commandsOf(block string) []string {
	joined := strings.ReplaceAll(block, "\\\n", " ")
	var out []string
	var carried []string // assignments seen on their own lines, in order
	var carriedDir string
	for _, line := range strings.Split(joined, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if goCmdRE.MatchString(line) {
			// Everything carried goes AFTER the line, so what the line itself
			// says still wins: firstOf and workingDir both take the first
			// match.
			parts := append([]string{line}, carried...)
			if carriedDir != "" {
				parts = append(parts, "cd "+carriedDir)
			}
			// ⛔ Joined with NEWLINES, not spaces. cdRE is anchored to the
			// start of a line, so a carried `cd tools` appended after the
			// command never matched -- the first version of this did join with
			// spaces and the test for it failed, naming the two directories it
			// had lost. The command's own text stays FIRST either way, and
			// every reader here takes its first match, so what the line says
			// still wins.
			out = append(out, strings.Join(parts, "\n"))
			continue
		}
		if bareAssignRE.MatchString(line) {
			carried = append(carried, strings.TrimPrefix(line, "export "))
			continue
		}
		// ⛔ A `cd` ON ITS OWN LINE applies to the commands under it, and
		// forgetting that is a regression this split introduced and an A/B
		// caught: reading the whole block, `cd tools` anywhere in it reached
		// workingDir, and reading line by line it stopped doing so. The
		// fleet-wide count of modules nobody compiles went from 38 to 40 on
		// the same 647 checkouts, which is what a mis-attributed module looks
		// like from the outside.
		//
		// The LAST one wins, since that is where the shell would be. A `cd ..`
		// leaves the checkout and clean() refuses it, so such a block falls
		// back to the root rather than guessing.
		if m := cdRE.FindStringSubmatch(line); m != nil && !strings.Contains(line, "&&") {
			carriedDir = m[1]
		}
	}
	if len(out) == 0 {
		// Nothing matched line by line -- a shape this split does not
		// understand. The whole block is the answer rather than silence.
		return []string{block}
	}
	return out
}

// bareAssignRE matches a line that is only an assignment, with or without
// `export`: the shape that sets a variable for the commands after it.
var bareAssignRE = regexp.MustCompile(`^(?:export\s+)?[A-Z_][A-Z0-9_]*=\S*$`)

// cdRE catches the other way a step changes where it compiles: `cd gitstore &&
// go test ./...`, which no YAML key records.
//
// ⛔ A LEADING `(` COUNTS, because a subshell is how a loop body changes
// directory without changing it for the next turn. go-asmgen/asmgen does
//
//	(cd examples/wasm/verify && go run . "$k" "/tmp/$k.wasm")
//
// inside a `for`, and an anchor of `^\s*cd` does not match `(cd`. Without the
// bracket, that module read as compiled by nobody.
//
// The old whole-block reading got the right answer there for the WRONG
// reason: it credited a `cd examples/wasm/verify` four lines above, which
// belongs to a `go mod download` -- a command that downloads and compiles
// nothing. Reading per command and matching the bracket agrees with it, and
// now for the reason that is true.
var cdRE = regexp.MustCompile(`(?m)^[\s({]*cd\s+["']?([^\s"'&;|)]+)`)

// workingDir is where a step runs: its own working-directory, the job's
// default, or a `cd` inside the command itself. "." when none of those says.
//
// A path that leaves the checkout (an absolute one, or one starting ..) is
// taken as unknown rather than followed: it is not a module of this
// repository, and treating it as the root would attribute its configuration
// to code it never compiles.
func workingDir(step, jobDefault, run string) string {
	base := baseDir(step, jobDefault, run)
	// ⛔ `go build -C dir` runs the command in dir, exactly like a `cd dir &&`
	// before it, relative to wherever the step already is.
	if m := goCRE.FindStringSubmatch(run); m != nil {
		if d := clean(m[1]); d != "" {
			return clean(filepath.Join(base, d))
		}
	}
	return base
}

// goCRE catches the go command's own -C flag (Go 1.20+), `go test -C ./dir -v`.
var goCRE = regexp.MustCompile(`\bgo\s+(?:test|build|vet|install|run)\s+-C[\s=]+["']?([^\s"']+)`)

// cdLeavesTree reports whether the command's directory comes from a `cd` that
// leaves the checkout. (The caller only asks when the directory fell back to
// the root, so a step or job directory inside the tree has already answered.)
func cdLeavesTree(run string) bool {
	m := cdRE.FindStringSubmatch(run)
	if m == nil {
		return false
	}
	d := strings.TrimSpace(m[1])
	return d != "." && clean(d) == ""
}

func baseDir(step, jobDefault, run string) string {
	for _, cand := range []string{step, jobDefault} {
		if d := clean(cand); d != "" {
			return d
		}
	}
	if m := cdRE.FindStringSubmatch(run); m != nil {
		if d := clean(m[1]); d != "" {
			return d
		}
	}
	return "."
}

func clean(p string) string {
	p = strings.TrimSpace(p)
	if p == "" || p == "." || strings.HasPrefix(p, "/") || strings.HasPrefix(p, "~") {
		return ""
	}
	if exprRE.MatchString(p) {
		return ""
	}
	p = filepath.Clean(p)
	if p == "." || strings.HasPrefix(p, "..") {
		return ""
	}
	return p
}

// hostPair is the GOOS/GOARCH a runner label compiles by default.
func hostPair(label string) (goos, goarch string, ok bool) {
	l := strings.ToLower(label)
	for prefix, os_ := range hostOS {
		if strings.HasPrefix(l, prefix) {
			arch, ok := hostArch(l)
			return os_, arch, ok
		}
	}
	// A self-hosted label says nothing about its platform. Reported, not
	// guessed: this fleet has arm64 self-hosted runners whose labels do not
	// say so.
	return "", "", false
}

// runsOnLabels reads runs-on, which is a string, a list, or a group object.
func runsOnLabels(n yaml.Node) []string {
	switch n.Kind {
	case yaml.ScalarNode:
		return []string{n.Value}
	case yaml.SequenceNode:
		var out []string
		for _, c := range n.Content {
			if c.Kind == yaml.ScalarNode {
				out = append(out, c.Value)
			}
		}
		return out
	case yaml.MappingNode:
		// { group: …, labels: [...] }
		for i := 0; i+1 < len(n.Content); i += 2 {
			if n.Content[i].Value == "labels" {
				return runsOnLabels(*n.Content[i+1])
			}
		}
	}
	return nil
}

// expand turns a strategy matrix into the combinations it runs, each a map
// from key to value. A job with no matrix yields one empty combination, so
// callers need no special case.
//
// It expands the cartesian product of the list-valued keys and appends each
// `include` entry, which is how a lane like "go 1.27 on windows only" is
// written. `exclude` is NOT applied: an over-broad set names configurations
// that are not compiled, and claiming a file is compiled when it is not is
// the error this tool exists to avoid -- so it errs towards the CI covering
// MORE, and under-reports rather than invents.
func expand(matrix yaml.Node) []map[string]string {
	if matrix.Kind != yaml.MappingNode {
		return []map[string]string{{}}
	}
	combos := []map[string]string{{}}
	var includes []map[string]string
	for i := 0; i+1 < len(matrix.Content); i += 2 {
		key, val := matrix.Content[i].Value, matrix.Content[i+1]
		switch key {
		case "include":
			for _, entry := range val.Content {
				includes = append(includes, flatten(entry))
			}
			continue
		case "exclude", "fail-fast", "max-parallel":
			continue
		}
		var values []string
		switch val.Kind {
		case yaml.ScalarNode:
			values = []string{val.Value}
		case yaml.SequenceNode:
			for _, c := range val.Content {
				if c.Kind == yaml.ScalarNode {
					values = append(values, c.Value)
				} else {
					// A list of objects: each object's fields are the
					// combination, as `include` entries are.
					includes = append(includes, flatten(c))
				}
			}
		}
		if len(values) == 0 {
			continue
		}
		next := make([]map[string]string, 0, len(combos)*len(values))
		for _, c := range combos {
			for _, v := range values {
				m := make(map[string]string, len(c)+1)
				for k, old := range c {
					m[k] = old
				}
				m[key] = v
				next = append(next, m)
			}
		}
		combos = next
		if len(combos) > maxCombos {
			// A matrix this large is a tool problem, not a repository one.
			// Stopping keeps the report honest about what was read.
			combos = combos[:maxCombos]
		}
	}
	// A matrix written as `include:` alone -- which is how a lane like
	// `{os: ubuntu-latest, label: amd64}` is spelt -- has no list keys, so the
	// product above is still the single empty combination. Keeping it would
	// leave one pass with nothing substituted, and `${{ matrix.os }}` would be
	// reported as a runner whose platform cannot be told. It was, for
	// go-crdt/collab's arch-native job, on this tool's first real run.
	if len(includes) > 0 {
		if len(combos) == 1 && len(combos[0]) == 0 {
			combos = includes
		} else {
			combos = append(combos, includes...)
		}
	}
	return combos
}

// maxCombos bounds the expansion. go-pkgx/packages has matrices in the
// hundreds; the product of six keys with five values each is 15 625, and every
// one of them would be scanned against every file.
const maxCombos = 512

// flatten reads a mapping node as a flat map of scalars.
func flatten(n *yaml.Node) map[string]string {
	m := map[string]string{}
	if n == nil || n.Kind != yaml.MappingNode {
		return m
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i+1].Kind == yaml.ScalarNode {
			m[n.Content[i].Value] = n.Content[i+1].Value
		}
	}
	return m
}

// substText replaces ${{ matrix.key }} with the combination's value.
func substText(s string, m map[string]string) string {
	if s == "" || len(m) == 0 {
		return s
	}
	for k, v := range m {
		for _, form := range []string{
			"${{ matrix." + k + " }}",
			"${{matrix." + k + "}}",
			"${{ matrix['" + k + "'] }}",
		} {
			s = strings.ReplaceAll(s, form, v)
		}
	}
	return s
}

func subst(env map[string]string, m map[string]string) map[string]string {
	if len(env) == 0 {
		return nil
	}
	out := make(map[string]string, len(env))
	for k, v := range env {
		out[k] = substText(v, m)
	}
	return out
}

func substAll(ss []string, m map[string]string) []string {
	out := make([]string, 0, len(ss))
	for _, s := range ss {
		out = append(out, substText(s, m))
	}
	return out
}

func merge(a, b map[string]string) map[string]string {
	out := make(map[string]string, len(a)+len(b))
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}

// firstOf prefers what the command itself says over the env it inherits: a
// step that writes `GOOS=js go build` in a job whose env sets GOOS=linux
// compiles js.
func firstOf(re *regexp.Regexp, run, fallback string) string {
	if m := re.FindStringSubmatch(run); m != nil {
		return m[1]
	}
	return fallback
}

// cgoRE reads CGO_ENABLED from a command or an env block.
var cgoRE = assignRE("CGO_ENABLED")

// cgoOf is what the step says about cgo: on, off, or NOT SAID.
//
// ⛔ "Not said" is a third answer, and collapsing it cost 42 invented findings
// on tannevaled/purego alone. Assuming cgo ON makes a `//go:build cgo` file
// read as compiled -- the forgiving direction -- and at the same instant makes
// every `!cgo` file read as compiled by nobody, which is the inventing one.
// The polarity flips with the file, so no single assumption is the cautious
// one. When the workflow does not say, a file counts as compiled if EITHER
// setting would compile it: a native lane has cgo on, a cross-compiling one
// has it off, and the workflow that pins it is the only one that settles it.
func cgoOf(run, env string) cgoSetting {
	val := env
	if m := cgoRE.FindStringSubmatch(run); m != nil {
		val = m[1]
	}
	switch val {
	case "1", "true":
		return cgoOn
	case "0", "false":
		return cgoOff
	}
	return cgoEither
}

type cgoSetting int

const (
	cgoEither cgoSetting = iota
	cgoOn
	cgoOff
)

// set says whether the variable was assigned at all, readably or not.
func set(re *regexp.Regexp, run, fallback string) bool {
	return re.MatchString(run) || fallback != ""
}

// instrumentTags are the build tags a FLAG sets rather than -tags.
//
// ⛔ `-race` sets the `race` tag, and missing it reported two repositories'
// `//go:build race` files as compiled by nobody when the lane that compiles
// them is `go test -race ./...`. The others are here for the same reason, not
// because this fleet uses them.
var instrumentTags = map[string]string{
	"-race": "race",
	"-msan": "msan",
	"-asan": "asan",
}

// goexpRE reads GOEXPERIMENT, whose values become `goexperiment.X` tags.
//
// ⛔ Without this the tool cannot see the case it was written for.
// go-compressions/blake3's `blake3_simd_arm64.go` is behind
// `//go:build goexperiment.simd && arm64`: the job that sets the experiment is
// amd64, and the only arm64 workflow says in its own header "no GOEXPERIMENT".
// Each half is covered, their conjunction never, so no compiler had ever seen
// the file -- and it does not build. Found on 2026-10-07 by running
// `GOEXPERIMENT=simd go test ./...` by hand on an arm64 machine.
var goexpRE = assignRE("GOEXPERIMENT")

// tagsOf reads the tags a step compiles with, from the command AND from the
// env it inherits: GOEXPERIMENT and GOFLAGS are routinely set in an `env:`
// block rather than written on the line.
func tagsOf(run string, env map[string]string) []string {
	if exp := env["GOEXPERIMENT"]; exp != "" {
		run += " GOEXPERIMENT=" + exp
	}
	if fl := env["GOFLAGS"]; fl != "" {
		run += " " + fl
	}
	var tags []string
	if m := tagsRE.FindStringSubmatch(run); m != nil {
		tags = append(tags, strings.Split(m[1], ",")...)
	}
	if m := goexpRE.FindStringSubmatch(run); m != nil {
		for _, exp := range strings.Split(m[1], ",") {
			exp = strings.TrimSpace(exp)
			// `none` turns them all off, and a `no` prefix turns one off:
			// neither names a tag that is then set.
			if exp == "" || exp == "none" || strings.HasPrefix(exp, "no") {
				continue
			}
			tags = append(tags, "goexperiment."+exp)
		}
	}
	for flag, tag := range instrumentTags {
		if strings.Contains(run, flag+" ") || strings.HasSuffix(run, flag) {
			tags = append(tags, tag)
		}
	}
	if len(tags) == 0 {
		return nil
	}
	sort.Strings(tags)
	return tags
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 60 {
		s = s[:57] + "…"
	}
	return s
}
