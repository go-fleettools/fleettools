package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"go/build/constraint"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// A source is everything the check reads about one push. The git
// implementation is below; tests substitute a fake for the error paths.
type source interface {
	// Added maps each changed file to the set of its added lines (new-side,
	// 1-based).
	Added() (map[string]lineSet, error)
	// File is the content of a file in the head tree.
	File(name string) ([]byte, error)
	// Trailers are the commit trailers of base..head, one string per commit.
	Trailers() ([]string, error)
	// HasTest reports whether a test of that name is defined in the head tree.
	HasTest(name string) (bool, error)
}

// maxFile bounds what is read of one file. A larger file is UNREAD, not
// skipped: a bound that skips is a way past the check.
var maxFile = 16 << 20

// maxGitOut bounds what one git command may print to this program: a larger
// output is refused (the command is killed), not read whole and judged after.
var maxGitOut = 64 << 20

// errOverBound is what a bounded read reports.
var errOverBound = errors.New("output over the bound")

// limitWriter keeps what is written to it up to max bytes and, at the first
// byte past, stops the command that writes: a command blocked on a pipe nobody
// reads would never exit.
type limitWriter struct {
	buf    bytes.Buffer
	max    int
	over   bool
	cancel context.CancelFunc
}

func (w *limitWriter) Write(p []byte) (int, error) {
	if w.buf.Len()+len(p) > w.max {
		w.over = true
		w.cancel()
		return 0, errOverBound
	}
	return w.buf.Write(p)
}

// maxGitErr bounds what is kept of a git command's stderr, which is only
// quoted in an error message.
var maxGitErr = 64 << 10

// capWriter keeps the first max bytes written and drops the rest, reporting
// the whole write as done so the command is not blocked or failed by it.
type capWriter struct {
	buf bytes.Buffer
	max int
}

func (w *capWriter) Write(p []byte) (int, error) {
	if room := w.max - w.buf.Len(); room > 0 {
		if len(p) < room {
			room = len(p)
		}
		w.buf.Write(p[:room])
	}
	return len(p), nil
}

func (w *capWriter) String() string { return w.buf.String() }

// gitLimit runs a git command in dir and refuses an output over max bytes.
func gitLimit(dir string, max int, args ...string) ([]byte, error) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	out := &limitWriter{max: max, cancel: cancel}
	errb := &capWriter{max: maxGitErr}
	cmd.Stdout, cmd.Stderr = out, errb
	err := cmd.Run()
	if out.over {
		return nil, fmt.Errorf("git %s: %w (%d bytes allowed)", strings.Join(args, " "), errOverBound, max)
	}
	if err != nil {
		return out.buf.Bytes(), fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(errb.String()))
	}
	return out.buf.Bytes(), nil
}

// git runs a git command in dir. A variable so a test can observe the calls.
var git = func(dir string, args ...string) ([]byte, error) {
	return gitLimit(dir, maxGitOut, args...)
}

type gitSource struct{ dir, base, head string }

var testPaths = []string{"*_test.go", "test_*.py", "*_test.py", "*.test.js", "*.test.ts", "*.spec.js", "*.spec.ts", "*.bats", "*_test.rs", "*_test.c", "*_test.sh"}

// isTestFile reports whether name is a test file by the patterns HasTest reads
// holders from, and not a fixture under a testdata directory.
func isTestFile(name string) bool {
	if inTestdata(name) {
		return false
	}
	base := path.Base(name)
	for _, g := range testPaths {
		if ok, _ := path.Match(g, base); ok {
			return true
		}
	}
	return false
}

// inTestdata reports whether a path has a testdata directory: the go tool
// ignores one, and its files are fixtures that no test run executes.
func inTestdata(name string) bool {
	for _, d := range strings.Split(name, "/") {
		if d == "testdata" {
			return true
		}
	}
	return false
}

// A declRe is a declaration pattern and the extensions of the files it reads.
type declRe struct {
	re   *regexp.Regexp
	exts []string // nil: any file
}

func (d declRe) reads(file string) bool {
	if d.exts == nil {
		return true
	}
	return slices.Contains(d.exts, path.Ext(file))
}

// declPatterns are the ways a test is DECLARED, one per language, with %s the
// name, and the extensions each applies to: a shell function pattern read in a
// Python file would take a call, test_foo(), for a declaration. A line that
// merely mentions the name (a TODO, a string) is not one: the pattern is
// anchored at the start of the line on the declaring keyword.
var declPatterns = []struct {
	pat  string
	exts []string
}{
	{`^func[[:space:]]+([(][^)]*[)][[:space:]]*)?%s[(]`, []string{".go"}},
	{`^[[:space:]]*(async[[:space:]]+)?def[[:space:]]+%s[(]`, []string{".py"}},
	{`^[[:space:]]*(pub[[:space:]]+)?(async[[:space:]]+)?fn[[:space:]]+%s[(<]`, []string{".rs"}},
	{`^[[:space:]]*(async[[:space:]]+)?function[[:space:]]+%s[[:space:]]*[(]`, []string{".js", ".ts", ".sh"}},
	{`^[[:space:]]*(test|it)[(][[:space:]]*['"` + "`" + `]%s['"` + "`" + `]`, []string{".js", ".ts"}},
	{`^@test[[:space:]]+['"]%s['"]`, []string{".bats"}},
	{`^[[:space:]]*(static[[:space:]]+)?(void|int)[[:space:]]+%s[[:space:]]*[(]`, []string{".c"}},
	{`^[[:space:]]*%s[[:space:]]*[(][)]`, []string{".sh", ".bats"}},
}

// maxCandidates bounds the files read for one holder name.
const maxCandidates = 4096

var identRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func (g gitSource) Added() (map[string]lineSet, error) {
	out, err := git(g.dir, "-c", "core.quotepath=false", "diff", "--unified=0", "--no-color", "--no-ext-diff",
		"--text", "--no-textconv", "--no-renames", "--src-prefix=a/", "--dst-prefix=b/", g.base, g.head, "--")
	if err != nil {
		return nil, err
	}
	return parseDiff(out)
}

func (g gitSource) File(name string) ([]byte, error) {
	out, err := gitLimit(g.dir, maxFile, "show", g.head+":"+name)
	if errors.Is(err, errOverBound) {
		err = fmt.Errorf("%s: over the %d-byte bound: %w", name, maxFile, err)
	}
	return out, err
}

func (g gitSource) Trailers() ([]string, error) {
	out, err := git(g.dir, "log", "--format=%(trailers:only,unfold)%x00", g.base+".."+g.head)
	if err != nil {
		return nil, err
	}
	return strings.Split(string(out), "\x00"), nil
}

func (g gitSource) HasTest(name string) (bool, error) {
	if !identRe.MatchString(name) {
		return false, nil
	}
	// git grep finds the candidate files; each is then read and its matching
	// lines are kept only when they are code, since a declaration inside a block
	// comment declares nothing.
	args := []string{"grep", "-l", "-z", "-E"}
	var res []declRe
	for _, p := range declPatterns {
		pat := fmt.Sprintf(p.pat, name)
		args = append(args, "-e", pat)
		res = append(res, declRe{regexp.MustCompile(pat), p.exts})
	}
	args = append(args, g.head, "--")
	out, err := git(g.dir, append(args, testPaths...)...)
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() == 1 && len(out) == 0 {
		return false, nil // git grep: exit 1 is "no match", not a failure
	}
	if err != nil {
		return false, err
	}
	return declaredInAny(out, g.head+":", g.File, res, name)
}

// declaredInAny reads the NUL-separated names that git grep -l -z printed, each
// starting with prefix, and reports whether one of the files read declares name
// in code. A name without the prefix is refused, not skipped.
func declaredInAny(out []byte, prefix string, read func(string) ([]byte, error), res []declRe, name string) (bool, error) {
	seen := 0
	for _, f := range strings.Split(string(out), "\x00") {
		if f == "" {
			continue
		}
		if seen++; seen > maxCandidates {
			return false, fmt.Errorf("more than %d files name %s: the search is refused, not cut short", maxCandidates, name)
		}
		file, ok := strings.CutPrefix(f, prefix)
		if !ok {
			return false, fmt.Errorf("git grep named %q, which does not start with %q", f, prefix)
		}
		if inTestdata(file) {
			continue
		}
		data, err := read(file)
		if err != nil {
			return false, err
		}
		if declaredInCode(file, data, res, name) {
			return true, nil
		}
	}
	return false, nil
}

// declaredInCode reports whether a line of data matches a declaration pattern
// and is not read as a comment: a line on which the lexer finds comment text
// that names the test is a comment line (or one that carries the name in a
// comment), and is not counted; nor is a line that begins inside a multi-line
// string (a Go raw string, a Python triple-quoted string), which is text.
func declaredInCode(file string, data []byte, res []declRe, name string) bool {
	if path.Ext(file) == ".go" && buildIgnored(data) {
		return false
	}
	// The blocks come in ascending line order, a line once (sameLine), so the
	// lines that name the test are runs, not a map entry each.
	var commented lineSet
	for _, b := range blocksOf(kindOf(file), data) {
		for _, s := range b.segs {
			if strings.Contains(s.text, name) {
				commented.add(s.line)
			}
		}
	}
	inString := stringLines(kindOf(file), data)
	for n, l := range linesOf(data) {
		if commented.has(n+1) || inString.has(n+1) {
			continue
		}
		for _, d := range res {
			if d.reads(file) && d.re.MatchString(l) {
				return true
			}
		}
	}
	return false
}

// buildIgnored reports whether a Go file's build constraint, read before the
// package clause, is false when every tag holds but "ignore": such a file is
// not compiled by the go tool (the convention for a file kept as a sample), so
// what it declares runs nowhere. Any other constraint (an operating system, an
// architecture) is read as satisfied, since the reader does not know the target.
func buildIgnored(data []byte) bool {
	for _, l := range linesOf(data) {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		if !strings.HasPrefix(l, "//") {
			return false
		}
		if constraint.IsGoBuild(l) || constraint.IsPlusBuild(l) {
			if x, err := constraint.Parse(l); err == nil && !x.Eval(func(tag string) bool { return tag != "ignore" }) {
				return true
			}
		}
	}
	return false
}

var hunkRe = regexp.MustCompile(`^@@ -\d+(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

// parseDiff reads the output of `git diff --unified=0` (git-diff(1), "Generating
// patch text"): per file a "+++ b/path" header, then hunks "@@ -a,b +c,d @@"
// whose body lines start with "+", "-", " " or "\". The hunk counts say how many
// lines belong to the body, so a body line that looks like a header is not
// mistaken for one.
//
// The diff is walked line by line without being split or copied (a split holds
// 16 bytes per line, and a diff of the bound is tens of millions of lines), and
// the added lines of a file are kept as runs, not one map entry each (lineSet).
func parseDiff(out []byte) (map[string]lineSet, error) {
	added := map[string]lineSet{}
	cur := ""
	var set lineSet
	have := false // a hunk of cur was seen
	flush := func() {
		if cur != "" && have {
			added[cur] = set
		}
		set, have = lineSet{}, false
	}
	oldN, newN, next := 0, 0, 0
	for rest := out; len(rest) > 0; {
		var raw []byte
		raw, rest, _ = bytes.Cut(rest, []byte("\n"))
		if oldN > 0 || newN > 0 {
			switch firstByte(raw) {
			case '+':
				if cur != "" && !set.add(next) {
					return nil, fmt.Errorf("%s: added line %d does not follow the lines before it", cur, next)
				}
				next++
				newN--
			case '-':
				oldN--
			case ' ':
				next++
				oldN--
				newN--
			}
			continue
		}
		l := string(raw)
		switch {
		case strings.HasPrefix(l, "+++ "):
			flush()
			cur = ""
			// git writes a TAB after the name when it holds a space, so that a
			// reader can find where the name ends (measured: "+++ b/d d/x.go\t");
			// a name with a TAB or another unusual byte is C-quoted instead, and a
			// real name never ends in a TAB.
			p := strings.TrimSuffix(strings.TrimPrefix(l, "+++ "), "\t")
			if p == "/dev/null" {
				break
			}
			if strings.HasPrefix(p, `"`) {
				u, err := strconv.Unquote(p)
				if err != nil {
					return nil, fmt.Errorf("diff header %q: %w", l, err)
				}
				p = u
			}
			// The diff is asked for with --dst-prefix=b/, so a name without it
			// is a header this parser does not understand, and a file it cannot
			// name is a file it cannot judge.
			if !strings.HasPrefix(p, "b/") {
				return nil, fmt.Errorf("diff header %q: the path does not start with b/", l)
			}
			cur = strings.TrimPrefix(p, "b/")
		case strings.HasPrefix(l, "Binary files "):
			// The diff is asked for as text, so this line should not occur;
			// when it does for a file the lexer reads, no hunk was shown and
			// the file would be judged clean.
			p := strings.TrimSuffix(strings.TrimPrefix(l, "Binary files "), " differ")
			if i := strings.LastIndex(p, " and "); i >= 0 {
				p = p[i+len(" and "):]
			}
			if strings.HasPrefix(p, `"`) {
				u, err := strconv.Unquote(p)
				if err != nil {
					return nil, fmt.Errorf("diff line %s: %w", l, err)
				}
				p = u
			}
			if p = strings.TrimPrefix(p, "b/"); p != "/dev/null" && kindOf(p) != "" {
				return nil, fmt.Errorf("%s: git shows no hunk (%s): its comments are unread", p, l)
			}
		case strings.HasPrefix(l, "@@ "):
			m := hunkRe.FindStringSubmatch(l)
			if m == nil {
				return nil, fmt.Errorf("unreadable hunk header: %s", l)
			}
			oldN = atoiOr1(group(m, 1))
			next, _ = strconv.Atoi(group(m, 2))
			newN = atoiOr1(group(m, 3))
			if next < 0 || next > maxLine || newN > maxLine-next {
				return nil, fmt.Errorf("hunk header out of range: %s", l)
			}
			have = true
		}
	}
	flush()
	return added, nil
}

// firstByte is the first byte of b, or 0 for an empty line; copy is total, so no
// bound is there to read past.
func firstByte(b []byte) byte {
	var z [1]byte
	copy(z[:], b)
	return z[0]
}

// maxLine is the largest line number a lineSet holds.
const maxLine = 1<<31 - 1

// lineRun is the lines lo up to hi, hi excluded.
type lineRun struct{ lo, hi int32 }

// lineSet is a set of 1-based line numbers, kept as the runs of consecutive
// lines in ascending order: a file of millions of added lines is one run (a map
// held an entry of 40 bytes or more for each, and ran a push of 16 M added lines
// out of memory by itself, round 15).
type lineSet struct{ runs []lineRun }

// lineSetOf is the set of the given lines, in ascending order.
func lineSetOf(lines ...int) lineSet {
	var s lineSet
	for _, n := range lines {
		s.add(n)
	}
	return s
}

// add puts n in the set. It reports false, and does nothing, when n is not above
// every line already in it: git writes the hunks of a file in ascending order,
// and a set that is searched by bisection must be built in it.
func (s *lineSet) add(n int) bool {
	k := len(s.runs) - 1
	switch {
	case k >= 0 && int(s.runs[k].hi) == n:
		s.runs[k].hi++
	case k >= 0 && int(s.runs[k].hi) > n:
		return false
	default:
		s.runs = append(s.runs, lineRun{int32(n), int32(n) + 1})
	}
	return true
}

// has reports whether line n is in the set.
func (s lineSet) has(n int) bool {
	lo, hi := 0, len(s.runs)
	for lo < hi { // the first run that ends after n
		m := int(uint(lo+hi) >> 1)
		if int(s.runs[m].hi) > n {
			hi = m
		} else {
			lo = m + 1
		}
	}
	return lo < len(s.runs) && int(s.runs[lo].lo) <= n
}

// count is the number of lines in the set.
func (s lineSet) count() int {
	n := 0
	for _, r := range s.runs {
		n += int(r.hi - r.lo)
	}
	return n
}

// group is submatch i, or "" when there is no match to read it from, so that a
// guard on the match is held by what the parser does and not by a panic.
func group(m []string, i int) string {
	// Padding makes the index total, so there is no bounds guard to delete.
	return append(m[:len(m):len(m)], "", "", "", "")[i]
}

// atoiOr1 is the hunk count, which git omits when it is 1.
func atoiOr1(s string) int {
	if s == "" {
		return 1
	}
	n, _ := strconv.Atoi(s)
	return n
}
