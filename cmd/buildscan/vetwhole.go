package main

import (
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Flags the CI turns off for a vet of a whole tree:
//
//	working-directory: cmd/${{ matrix.mod }}
//	run: go vet -unsafeptr=false ./...
//
// cloud-boot/loader maps MMIO there, so unsafeptr reports every conversion it
// exists to make, and vetting with every check on left no way to record a pass
// (fleettools#408).
//
// ⛔ They are read from the DEFAULT BRANCH, never from the tree being pushed: a
// push must not be able to loosen its own vet. And any doubt means plain vet.

// wholeVetRE is the only vet line that grants flags.
var wholeVetRE = regexp.MustCompile(`^go vet((?:\s+-[A-Za-z]+=false)*)\s+\./\.\.\.$`)

var (
	// vetWordRE finds any other way of asking for a vet (`$GO vet`, `make vet`,
	// `go tool vet`, `go test -vet=all`), so that it is never overlooked.
	// `-vet=off` is the one value of `-vet` that is not one.
	vetWordRE = regexp.MustCompile(`(?:^|[\s"'])vet(?:$|[\s"';&|)])|-vet(?:=|\s+)["']?(?:[^o\s"']|o[^f]|of[^f]|off[^\s"';&|)])`)
	// commentRE is a whole-line comment. It goes before continued lines are
	// joined: a `\` at its end does not continue it.
	commentRE = regexp.MustCompile(`(?m)^[ \t]*#.*$`)
	// vetMovedRE finds a script that may vet somewhere else than its step's
	// directory.
	vetMovedRE = regexp.MustCompile(`\b(?:cd|pushd)\s|\s-C[\s=]`)
)

// buildFlags change what is compiled, not which checks run.
var buildFlags = []string{"-tags=false", "-race=false", "-msan=false", "-asan=false"}

type wholeWorkflow struct {
	Defaults wholeDefaults       `yaml:"defaults"`
	Jobs     map[string]wholeJob `yaml:"jobs"`
}

type wholeDefaults struct {
	Run struct {
		WorkingDirectory string `yaml:"working-directory"`
	} `yaml:"run"`
}

type wholeJob struct {
	If       yaml.Node     `yaml:"if"`
	Defaults wholeDefaults `yaml:"defaults"`
	Strategy struct {
		Matrix yaml.Node `yaml:"matrix"`
	} `yaml:"strategy"`
	Steps []struct {
		If               yaml.Node `yaml:"if"`
		Run              string    `yaml:"run"`
		WorkingDirectory string    `yaml:"working-directory"`
	} `yaml:"steps"`
}

// wholeVet is what the CI's vet lines say so far.
type wholeVet struct {
	flags    map[string][]string // by directory: the flags every strict line turns off
	doubtful []string            // directories with a line that is not understood
	module   func(string) bool   // whether a directory is a module of its own
}

// reaches reports whether a vet in one of two directories may cover packages of
// the other: one holds the other, and no module starts between them.
func (w *wholeVet) reaches(a, b string) bool {
	if b == "." || (a != "." && len(a) > len(b)) {
		a, b = b, a
	}
	if a != "." && a != b && !strings.HasPrefix(b, a+"/") {
		return false
	}
	for d := b; d != a && d != "."; d = path.Dir(d) {
		if w.module(d) {
			return false
		}
	}
	return true
}

// shared cuts off down to what every vet that may cover dir's packages turns
// off: a package is relaxed only when all of them relax it.
func (w *wholeVet) shared(dir string, off []string) []string {
	if slices.ContainsFunc(w.doubtful, func(d string) bool { return w.reaches(dir, d) }) {
		return nil
	}
	off = slices.Clone(off)
	for other, have := range w.flags {
		if w.reaches(dir, other) {
			off = slices.DeleteFunc(off, func(f string) bool { return !slices.Contains(have, f) })
		}
	}
	return off
}

// read adds one workflow. It reports false when the workflow cannot be read, or
// has a vet whose directory cannot be told: then nothing may be granted at all.
func (w *wholeVet) read(src []byte) bool {
	var wf wholeWorkflow
	if yaml.Unmarshal(src, &wf) != nil {
		return false
	}
	for _, j := range wf.Jobs {
		for _, m := range expand(j.Strategy.Matrix) {
			for _, st := range j.Steps {
				script := substText(strings.ReplaceAll(commentRE.ReplaceAllString(st.Run, ""), "\\\n", " "), m)
				var lines []string
				for _, line := range strings.Split(script, "\n") {
					line = strings.TrimSpace(line)
					if !strings.HasPrefix(line, "#") && vetWordRE.MatchString(line) {
						lines = append(lines, line)
					}
				}
				if len(lines) == 0 {
					continue
				}
				if vetMovedRE.MatchString(script) {
					return false
				}
				wd := st.WorkingDirectory
				if wd == "" {
					wd = j.Defaults.Run.WorkingDirectory
				}
				if wd == "" {
					wd = wf.Defaults.Run.WorkingDirectory
				}
				wd = substText(wd, m)
				if strings.ContainsAny(wd, "$~") {
					return false
				}
				dir := path.Clean(wd) // "" cleans to "."
				if path.IsAbs(dir) || dir == ".." || strings.HasPrefix(dir, "../") {
					return false
				}
				conditional := !j.If.IsZero() || !st.If.IsZero()
				for _, line := range lines {
					w.add(dir, line, conditional)
				}
			}
		}
	}
	return true
}

// add records one vet line of a directory.
func (w *wholeVet) add(dir, line string, conditional bool) {
	g := wholeVetRE.FindStringSubmatch(line)
	if g == nil || conditional {
		w.doubtful = append(w.doubtful, dir)
		return
	}
	off := strings.Fields(g[1])
	if slices.ContainsFunc(off, func(f string) bool { return slices.Contains(buildFlags, f) }) {
		w.doubtful = append(w.doubtful, dir)
		return
	}
	if have, seen := w.flags[dir]; seen {
		off = slices.DeleteFunc(off, func(f string) bool { return !slices.Contains(have, f) })
	}
	w.flags[dir] = off
}

// granted is the flags per directory once the doubts are taken out. A line that
// is not understood may name packages below its directory, so it covers them.
func (w *wholeVet) granted() map[string][]string {
	out := map[string][]string{}
	for dir, off := range w.flags {
		doubted := slices.ContainsFunc(w.doubtful, func(d string) bool {
			return d == "." || d == dir || strings.HasPrefix(dir, d+"/")
		})
		off = w.shared(dir, off)
		if len(off) > 0 && !doubted {
			out[dir] = off
		}
	}
	return out
}

// wholeTreeFlags returns, by module directory, the vet flags the default
// branch's CI turns off for that whole tree, and the ref they were read from.
// Nil whenever the CI cannot be read in full.
func wholeTreeFlags(dir string) (map[string][]string, string) {
	for _, ref := range []string{"origin/HEAD", "origin/main", "origin/master"} {
		if _, err := gitIn(dir, "rev-parse", "--verify", "--quiet", ref+"^{commit}"); err != nil {
			continue
		}
		// A go.work lets the root's `./...` reach into other modules, which
		// the directories here would not see.
		work, err := gitIn(dir, "ls-tree", "--name-only", ref, "--", "go.work")
		if err != nil || work != "" {
			return nil, ref
		}
		list, err := gitIn(dir, "ls-tree", "-z", "--name-only", ref, "--", ".github/workflows/")
		if err != nil {
			return nil, ref
		}
		w := &wholeVet{flags: map[string][]string{}}
		// A module of its own on the default branch AND in the tree being
		// vetted: a branch that folds one into its parent keeps its vet.
		w.module = func(d string) bool {
			if _, err := gitIn(dir, "cat-file", "-e", ref+":./"+d+"/go.mod"); err != nil {
				return false
			}
			_, err := os.Stat(filepath.Join(dir, d, "go.mod"))
			return err == nil
		}
		for _, name := range strings.Split(list, "\x00") {
			if ext := filepath.Ext(name); ext != ".yml" && ext != ".yaml" {
				continue
			}
			src, err := gitIn(dir, "show", ref+":./"+name)
			if err != nil || !w.read([]byte(src)) {
				return nil, ref
			}
		}
		return w.granted(), ref
	}
	return nil, ""
}

// announceWholeTreeFlags says which checks the vet will leave off, and on whose
// word.
func announceWholeTreeFlags(out io.Writer, dir string) {
	flags, ref := wholeTreeFlags(dir)
	dirs := make([]string, 0, len(flags))
	for d := range flags {
		dirs = append(dirs, d)
	}
	slices.Sort(dirs)
	for _, d := range dirs {
		fmt.Fprintf(out, "buildscan: vet: module %s is vetted with %s, as the CI on %s does\n", d, strings.Join(flags[d], " "), ref)
	}
}
