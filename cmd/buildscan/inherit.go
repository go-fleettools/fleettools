package main

import (
	"bytes"
	"errors"
	"go/ast"
	"go/build"
	"go/parser"
	"go/printer"
	"go/token"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// ⛔ What may be INHERITED, and when it still may not.
//
// Only a finding that vet printed as `file:line:col: message`, under a `# package`
// header, is a statement about code. Anything else -- an exec error, "go: ..."
// load errors, a missing toolchain, a failed download -- is the same on both
// sides by construction and says nothing about either tree, so it is never
// inherited (security review of #566, S1; opus D3).
//
// Two such findings are the same when file and message agree: the line and the
// column move whenever a diff inserts a line above (D4). They are compared as a
// MULTISET, so a second copy of an inherited message is one new finding.
//
// And vet prints a package's FIRST type error only and runs no analyser on a
// package that does not type-check, nor compiles a package that imports it: a
// finding the diff adds to such a package, or to one importing it, would print
// the base's output. So an inherited finding stays inherited only while the diff
// changes no source (comments and layout aside) of its package or of a package
// that imports it (S3, D1, D2).

// complaint is one `file:line:col: message` line of vet's output, without the
// position and without the directory.
type complaint struct{ file, msg string }

func (c complaint) key() string { return c.file + "\x00" + c.msg }

var complaintRE = regexp.MustCompile(`^(?:vet: )?(\S+\.go):\d+:\d+: (.+)$`)

// parseComplaints reads vet's raw output. ok is false when it holds anything but
// "# package" headers and complaints that follow one, or no complaint at all.
func parseComplaints(out, dir string) (cs []complaint, ok bool) {
	grouped := false
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "":
		case strings.HasPrefix(line, "# "):
			grouped = true
		default:
			c, isComplaint := parseComplaintLine(line, dir)
			if !isComplaint || !grouped {
				return nil, false
			}
			cs = append(cs, c)
		}
	}
	return cs, len(cs) > 0
}

// parseComplaintLine reads one `[vet: ]file.go:L:C: message` line.
func parseComplaintLine(line, dir string) (complaint, bool) {
	m := complaintRE.FindStringSubmatch(line)
	if m == nil {
		return complaint{}, false
	}
	// Padded, so that a dropped refusal above reads empty groups (a wrong value
	// the tests assert) instead of indexing a nil match (a crash).
	g := append(m[:len(m):len(m)], "", "", "")
	file := path.Clean(filepath.ToSlash(strings.TrimPrefix(g[1], dir+"/")))
	return complaint{file: file, msg: strings.ReplaceAll(g[2], dir, "<dir>")}, true
}

// splitInherited separates the findings the base also has from those the diff
// adds: same configuration, same module, and every complaint present on the base
// in at least the same number.
func splitInherited(cur, base []vetFailure, curDir, baseDir string) (added, inherited []vetFailure) {
	have := map[string]map[string]int{}
	for _, b := range base {
		cs, ok := parseComplaints(b.out, baseDir)
		if !ok {
			continue
		}
		m := have[b.where()]
		if m == nil {
			m = map[string]int{}
			have[b.where()] = m
		}
		for _, c := range cs {
			m[c.key()]++
		}
	}
	for _, c := range cur {
		rest, vouched := takeAll(have[c.where()], c, curDir)
		if vouched {
			have[c.where()] = rest
			inherited = append(inherited, c)
		} else {
			added = append(added, c)
		}
	}
	return added, inherited
}

// takeAll uses up, from the base's complaints m, every complaint of v; it uses
// nothing unless it finds them all.
func takeAll(m map[string]int, v vetFailure, dir string) (rest map[string]int, vouched bool) {
	cs, ok := parseComplaints(v.out, dir)
	if !ok {
		return m, false
	}
	trial := map[string]int{}
	maps.Copy(trial, m)
	for _, c := range cs {
		if trial[c.key()] <= 0 {
			return m, false
		}
		trial[c.key()]--
	}
	return trial, true
}

// nativeExts are the files of a package that are not Go and still change what it
// compiles to.
var nativeExts = map[string]bool{".s": true, ".S": true, ".c": true, ".h": true, ".cc": true, ".cpp": true, ".cxx": true, ".m": true, ".syso": true, ".f": true}

// touchedBy reports whether the diff base..HEAD changes anything that could hide a
// finding of v behind the inherited one. It answers true whenever it cannot tell.
func touchedBy(dir, base string, v vetFailure, cs []complaint) bool {
	list, err := gitIn(dir, "diff", "--name-only", "--no-renames", "-z", base, "HEAD")
	if err != nil {
		return true
	}
	broken := map[string]bool{}
	for _, c := range cs {
		broken[path.Dir(c.file)] = true
	}
	var changed []string
	for _, p := range strings.Split(list, "\x00") {
		if p == "" {
			continue
		}
		rel := p
		if v.module != "." {
			r, ok := strings.CutPrefix(p, v.module+"/")
			if !ok {
				continue
			}
			rel = r
		}
		switch name := path.Base(rel); {
		case name == "go.mod" || name == "go.sum" || name == "go.work" || name == "go.work.sum":
			return true
		case nativeExts[path.Ext(name)]:
			return true
		case path.Ext(name) == ".go":
			if goFileChanged(dir, base, p, v.cfg) {
				changed = append(changed, path.Dir(rel))
			}
		}
	}
	if len(changed) == 0 {
		return false
	}
	reach, ok := importersOf(filepath.Join(dir, v.module), broken)
	if !ok {
		return true
	}
	for _, d := range changed {
		if reach[d] {
			return true
		}
	}
	return false
}

// goFileChanged reports whether file p, as the diff leaves it, compiles
// differently under c: it is in the build on either side and its code is not the
// same once comments and layout are set aside.
func goFileChanged(dir, base, p string, c config) bool {
	oldSrc, oerr := gitIn(dir, "show", base+":"+p)
	newSrc, nerr := os.ReadFile(filepath.Join(dir, p))
	oi := oerr == nil && inBuild(c, p, []byte(oldSrc))
	ni := nerr == nil && inBuild(c, p, newSrc)
	if !oi && !ni {
		return false
	}
	if oi != ni {
		return true
	}
	return !sameSemantics([]byte(oldSrc), newSrc)
}

// inBuild reports whether the file is part of a build under c, whether or not cgo
// is on (an over-approximation: more files count as in the build).
func inBuild(c config, name string, src []byte) bool {
	for _, cgo := range []bool{true, false} {
		ctx := build.Context{
			GOOS: c.goos, GOARCH: c.goarch, Compiler: "gc", CgoEnabled: cgo,
			BuildTags: c.tags, ReleaseTags: build.Default.ReleaseTags,
			OpenFile: func(string) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(src)), nil },
		}
		if ok, err := ctx.MatchFile("", path.Base(name)); err != nil || ok {
			return true
		}
	}
	return false
}

// directivePrefixes are the comments that are not comments to the compiler.
var directivePrefixes = []string{"//go:", "//line ", "/*line ", "// +build", "//export "}

func directives(src []byte) []string {
	var out []string
	for _, l := range strings.Split(string(src), "\n") {
		l = strings.TrimSpace(l)
		for _, p := range directivePrefixes {
			if strings.HasPrefix(l, p) {
				out = append(out, l)
				break
			}
		}
	}
	return out
}

// sameSemantics reports whether two sources of a file are the same code: equal once
// comments and layout are left out. A file that imports "C" is compared byte for
// byte, its preamble being a comment cgo reads.
func sameSemantics(a, b []byte) bool {
	if bytes.Equal(a, b) {
		return true
	}
	if bytes.Contains(a, []byte(`"C"`)) || bytes.Contains(b, []byte(`"C"`)) {
		return false
	}
	if !slices.Equal(directives(a), directives(b)) {
		return false
	}
	na, ok1 := normalized(a)
	nb, ok2 := normalized(b)
	return ok1 && ok2 && na == nb
}

// The three calls below cannot fail on input that parsed, so tests replace them to
// hold the refusal that follows each.
var (
	printFile = func(w io.Writer, fset *token.FileSet, f *ast.File) error { return printer.Fprint(w, fset, f) }
	relPath   = filepath.Rel
	unquote   = strconv.Unquote
)

func normalized(src []byte) (string, bool) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "x.go", src, parser.SkipObjectResolution)
	if err != nil {
		return "", false
	}
	var buf bytes.Buffer
	if err := printFile(&buf, fset, f); err != nil {
		return "", false
	}
	return buf.String(), true
}

// importersOf is the set of the module's package directories (relative to
// modDir) that are in from, or import one that is, directly or not. ok is false
// when the module's sources cannot be read.
func importersOf(modDir string, from map[string]bool) (map[string]bool, bool) {
	modPath, err := modulePath(modDir)
	if err != nil {
		return nil, false
	}
	imports := map[string][]string{}
	fset := token.NewFileSet()
	err = filepath.WalkDir(modDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p == modDir {
				return nil
			}
			if n := d.Name(); n == "vendor" || n == "testdata" || strings.HasPrefix(n, ".") || strings.HasPrefix(n, "_") {
				return filepath.SkipDir
			}
			if _, e := os.Stat(filepath.Join(p, "go.mod")); e == nil {
				return filepath.SkipDir // another module
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") {
			return nil
		}
		f, err := parser.ParseFile(fset, p, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		rel, err := relPath(modDir, filepath.Dir(p))
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		for _, im := range f.Imports {
			ip, err := unquote(im.Path.Value)
			if err != nil {
				return err
			}
			if ip == modPath {
				imports[rel] = append(imports[rel], ".")
			} else if r, ok := strings.CutPrefix(ip, modPath+"/"); ok {
				imports[rel] = append(imports[rel], r)
			}
		}
		return nil
	})
	if err != nil {
		return nil, false
	}
	reach := maps.Clone(from)
	for grew := true; grew; {
		grew = false
		for d, ims := range imports {
			if reach[d] {
				continue
			}
			for _, im := range ims {
				if reach[im] {
					reach[d] = true
					grew = true
					break
				}
			}
		}
	}
	return reach, true
}

var errNoModuleLine = errors.New("go.mod declares no module path")

// modulePath is the module path go.mod in dir declares. A go.mod that cannot be
// read answers that error (fs.ErrNotExist and so on); one with no module line
// answers errNoModuleLine.
func modulePath(dir string) (string, error) {
	b, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil {
		return "", err
	}
	for _, l := range strings.Split(string(b), "\n") {
		w := strings.Fields(l)
		if len(w) >= 2 && w[0] == "module" {
			return declared(w[1])
		}
	}
	return "", errNoModuleLine
}

// declared is the module path a `module` line names; an empty one is no path.
func declared(word string) (string, error) {
	if p := strings.Trim(word, `"`); p != "" {
		return p, nil
	}
	return "", errNoModuleLine
}
