package main

import (
	"bytes"
	"errors"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// ⛔ What may be INHERITED, and when it still may not.
//
// Only a finding that vet printed as `file:line:col: message`, under a `# package`
// header, is a statement about code. Anything else -- an exec error, "go: ..."
// load errors, a missing toolchain, a failed download, a finding printed with no
// header -- is the same on both sides by construction (or by forgery) and says
// nothing about either tree, so it is never inherited (security review of #566,
// S1, S7; opus D3).
//
// Two such findings are the same when package, file and message agree: the line
// and the column move whenever a diff inserts a line above (D4). They are compared
// as a MULTISET, so a second copy of an inherited message is one new finding.
//
// And vet prints a package's FIRST type error only and runs no analyser on a
// package that does not type-check, nor compiles a package that imports it, nor
// one that depends on a package that does not: a finding the diff adds anywhere
// downstream of a broken package would print the base's output. The importers of a
// broken package cannot be told from the import paths vet prints (a `replace`, a
// module-cache dependency, a dependency of an importer: opus D1, D2), so this is
// FAIL CLOSED: a finding stays inherited only while the diff changes nothing Go
// can read -- no code (comments and layout aside), no go.mod, go.sum, go.work,
// vendor, native, embedded or other file that is not documentation -- ANYWHERE in
// the repository, whatever its build constraints (S6). The complaint's file must
// also be a file of the module, in no nested module and under no line directive.

// complaint is one `file:line:col: message` line of vet's output, without the
// position and without the directory, with the package of the header above it.
type complaint struct{ pkg, file, msg string }

func (c complaint) key() string { return c.pkg + "\x00" + c.file + "\x00" + c.msg }

var complaintRE = regexp.MustCompile(`^(?:vet: )?(\S+\.go):\d+:\d+: (.+)$`)

// parseComplaints reads vet's raw output. ok is false when it holds anything but
// "# package" headers and complaints that follow one, or no complaint at all.
func parseComplaints(out, dir string) (cs []complaint, ok bool) {
	pkg := ""
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "":
		case strings.HasPrefix(line, "# "):
			pkg = line
		default:
			c, isComplaint := parseComplaintLine(line, dir)
			if !isComplaint || pkg == "" {
				return nil, false
			}
			c.pkg = pkg
			cs = append(cs, c)
		}
	}
	return cs, len(cs) > 0
}

// parseComplaintLine reads one `[vet: ]file.go:L:C: message` line. A file that is
// not under dir (an absolute path, or one climbing out of it) is not the module's.
func parseComplaintLine(line, dir string) (complaint, bool) {
	m := complaintRE.FindStringSubmatch(line)
	if m == nil {
		return complaint{}, false
	}
	// Padded, so that a dropped refusal above reads empty groups (a wrong value
	// the tests assert) instead of indexing a nil match (a crash).
	g := append(m[:len(m):len(m)], "", "", "")
	file := path.Clean(filepath.ToSlash(strings.TrimPrefix(g[1], dir+"/")))
	if path.IsAbs(file) || file == ".." || strings.HasPrefix(file, "../") {
		return complaint{}, false
	}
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

// docExts are the files that no Go build reads (a file `//go:embed` names is not
// one of them in general, so only prose is exempt).
var docExts = map[string]bool{".md": true, ".txt": true, ".rst": true}

// touchedBy reports whether the diff base..HEAD changes anything that could hide a
// finding of v behind the inherited one, or whether a complaint is not one of the
// module's own files. It answers true whenever it cannot tell.
func touchedBy(dir, base string, v vetFailure, cs []complaint) bool {
	list, err := gitIn(dir, "diff", "--raw", "--no-renames", "-z", base, "HEAD")
	// A symlink lets an edit to one name change the code under another, so a
	// path-by-name judgement is worthless once either side tracks one.
	if err != nil || hasSymlink(dir, base) || hasSymlink(dir, "HEAD") {
		return true
	}
	for _, c := range cs {
		if !ownFile(filepath.Join(dir, v.module), c.file) {
			return true
		}
	}
	return recordsTouch(dir, base, list)
}

// recordsTouch judges the records of `git diff --raw -z --no-renames`: pairs of a
// metadata token ":<old mode> <new mode> <old sha> <new sha> <status>", then the
// path. They are read by that structure, never by a leading ':' (a path may begin
// with one). A list that does not pair up is touched.
func recordsTouch(dir, base, list string) bool {
	toks, paired := rawTokens(list)
	if !paired {
		return true
	}
	cgoDocs := mayIncludeDocs(dir, base) || mayIncludeDocs(dir, "HEAD")
	for i := 0; i+1 < len(toks); i += 2 {
		// Only a regular file (or an absent side) is judged by its name; a symlink
		// or a submodule is a path the name does not describe.
		f := strings.Fields(toks[i])
		if len(f) != 5 || f[0][0] != ':' || !regularMode(f[0][1:]) || !regularMode(f[1]) {
			return true
		}
		p := toks[i+1]
		switch ext := path.Ext(p); {
		case strings.Contains("/"+p, "/vendor/"):
			return true // whatever it is: a vendored tree is compiled in place of the module cache
		case ext == ".go":
			if goFileChanged(dir, base, p) {
				return true
			}
		case docExts[ext] && !cgoDocs:
		case strings.HasPrefix(p, ".github/workflows/") && (ext == ".yml" || ext == ".yaml"):
		default:
			return true // go.mod, go.sum, go.work, vendor, native, embedded, a cgo-includable file...
		}
	}
	return false
}

// rawTokens splits the output of `git diff --raw -z` into its tokens and reports
// whether they pair up, as every record is a metadata token then a path. An odd
// count is a record that is cut short: the caller must not read past it.
func rawTokens(list string) ([]string, bool) {
	toks := strings.Split(list, "\x00")
	if len(toks) > 0 && toks[len(toks)-1] == "" {
		toks = toks[:len(toks)-1]
	}
	return toks, len(toks)%2 == 0
}

// mayIncludeDocs reports whether a Go file of the tree at rev could make cgo read
// a file by its name (`#include`, `#cgo`), or the tree cannot be searched: then no
// file is documentation, whatever its extension.
func mayIncludeDocs(dir, rev string) bool {
	_, err := gitIn(dir, "grep", "-l", "-e", "#include", "-e", "#cgo", rev, "--", "*.go")
	// Only git grep's exit 1, "searched and found nothing", answers no: a match
	// (err == nil) and every other failure answer yes.
	var ee *exec.ExitError
	return !(errors.As(err, &ee) && ee.ExitCode() == 1)
}

// regularMode reports whether a git object mode is a regular file, or none.
func regularMode(m string) bool {
	return m == "100644" || m == "100755" || m == "000000"
}

// hasSymlink reports whether the tree at rev tracks a symlink (mode 120000), or
// cannot be listed.
func hasSymlink(dir, rev string) bool {
	out, err := gitIn(dir, "ls-tree", "-r", rev)
	if err != nil {
		return true
	}
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "120000 ") {
			return true
		}
	}
	return false
}

// ownFile reports whether rel, a path vet printed, is a file of the module at
// modDir and of no module nested in it.
func ownFile(modDir, rel string) bool {
	if fi, err := os.Stat(filepath.Join(modDir, rel)); err != nil || !fi.Mode().IsRegular() {
		return false
	}
	for d := path.Dir(rel); d != "."; d = path.Dir(d) {
		if _, err := os.Stat(filepath.Join(modDir, d, "go.mod")); err == nil {
			return false
		}
	}
	return true
}

// goFileChanged reports whether file p, as the diff leaves it, is not the same
// code as it was: whatever its build constraints (a constraint is itself a
// directive, and a file that is in no build today is in one tomorrow).
func goFileChanged(dir, base, p string) bool {
	oldSrc, oerr := gitIn(dir, "show", base+":"+p)
	newSrc, nerr := os.ReadFile(filepath.Join(dir, p))
	if oerr != nil || nerr != nil {
		return true // added or deleted
	}
	return !sameSemantics([]byte(oldSrc), newSrc)
}

// directiveMarks are the words that can make a comment a directive to the
// compiler or the go tool. Where one may start (the start of a line, after a block
// comment, after code, inside a block comment) is the compiler's business and has
// moved before, so no position is assumed: a comment holding a mark is a directive.
var directiveMarks = []string{"go:", "+build", "export"}

// directives returns, in order, the text of every comment of f that holds a mark.
func directives(f *ast.File) []string {
	var out []string
	for _, cg := range f.Comments {
		for _, c := range cg.List {
			for _, m := range directiveMarks {
				if strings.Contains(c.Text, m) {
					out = append(out, c.Text)
					break
				}
			}
		}
	}
	return out
}

// importsC reports whether f imports "C", however the path is spelled.
func importsC(f *ast.File) bool {
	for _, s := range f.Imports {
		if p, err := strconv.Unquote(s.Path.Value); err == nil && p == "C" {
			return true
		}
	}
	return false
}

// lineDirective reports whether src holds the text of a line directive anywhere,
// whole-line or in the middle of one (`/*line x.go:1*/`): it rewrites the file
// name vet prints, so a source that holds one is never the same code as another.
func lineDirective(src []byte) bool {
	return bytes.Contains(src, []byte("//line")) || bytes.Contains(src, []byte("/*line"))
}

// sameSemantics reports whether two sources of a file are the same code: equal once
// comments and layout are left out, except the comments that can be a directive
// (directives, wherever they sit). A file that imports "C" is never the same code
// as another, its preamble being a comment cgo reads, nor is one that holds a line
// directive.
func sameSemantics(a, b []byte) bool {
	if bytes.Equal(a, b) {
		return true
	}
	if lineDirective(a) || lineDirective(b) {
		return false
	}
	// A build constraint counts only in the header, the bytes before the package
	// clause, and in spellings go/build accepts that no prefix list names
	// (`//+build`, a constraint in a block comment or below the clause, a blank
	// line removed after `// +build`): so the header is held byte for byte.
	ha, na, ok1 := normalized(a)
	hb, nb, ok2 := normalized(b)
	return ok1 && ok2 && bytes.Equal(ha, hb) && na == nb
}

// The call below cannot fail on input that parsed, so tests replace it to hold the
// refusal that follows it.
var printFile = func(w io.Writer, fset *token.FileSet, f *ast.File) error { return printer.Fprint(w, fset, f) }

// onlyDirectives drops from f every comment group that holds no directive mark,
// the groups the tree links to its nodes (Doc, Comment) as well as the file's list,
// so that the printer prints the directives where they sit, attached to what they
// sit against, and nothing else.
func onlyDirectives(f *ast.File) {
	var groups []*ast.CommentGroup
	for _, cg := range f.Comments {
		if len(directives(&ast.File{Comments: []*ast.CommentGroup{cg}})) > 0 {
			groups = append(groups, cg)
		}
	}
	// The printer prints the file's list by position, so a kept group needs no
	// link to its node; the links are cleared so that none prints a plain comment.
	f.Comments = groups
	f.Doc = nil
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.GenDecl:
			n.Doc = nil
		case *ast.FuncDecl:
			n.Doc = nil
		case *ast.ValueSpec:
			n.Doc, n.Comment = nil, nil
		case *ast.TypeSpec:
			n.Doc, n.Comment = nil, nil
		case *ast.ImportSpec:
			n.Doc, n.Comment = nil, nil
		case *ast.Field:
			n.Doc, n.Comment = nil, nil
		}
		return true
	})
}

// normalized returns the bytes of src before its package clause and the source
// printed without its layout or its comments, the comments that can be a directive
// excepted: they are printed with the node they sit against, so one moved to
// another declaration, or into a body, prints differently. It refuses a source that
// does not parse or that imports "C".
func normalized(src []byte) (hdr []byte, norm string, ok bool) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "x.go", src, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil || importsC(f) {
		return nil, "", false
	}
	onlyDirectives(f)
	var buf bytes.Buffer
	if err := printFile(&buf, fset, f); err != nil {
		return nil, "", false
	}
	return src[:fset.Position(f.Package).Offset], buf.String(), true
}
