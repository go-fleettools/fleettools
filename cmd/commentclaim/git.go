package main

import (
	"bytes"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

// A source is everything the check reads about one push. The git
// implementation is below; tests substitute a fake for the error paths.
type source interface {
	// Added maps each changed file to the set of its added lines (new-side,
	// 1-based).
	Added() (map[string]map[int]bool, error)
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

// git runs a git command in dir. A variable so a test can observe the calls.
var git = func(dir string, args ...string) ([]byte, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return out.Bytes(), fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(errb.String()))
	}
	return out.Bytes(), nil
}

type gitSource struct{ dir, base, head string }

var testPaths = []string{"*_test.go", "test_*.py", "*_test.py", "*.test.js", "*.test.ts", "*.spec.js", "*.spec.ts", "*.bats", "*_test.rs", "*_test.c", "*_test.sh"}

// declPatterns are the ways a test is DECLARED, one per language, with %s the
// name. A line that merely mentions the name (a TODO, a string) is not one: the
// pattern is anchored at the start of the line on the declaring keyword.
var declPatterns = []string{
	`^func[[:space:]]+([(][^)]*[)][[:space:]]*)?%s[(]`,                          // Go
	`^[[:space:]]*(async[[:space:]]+)?def[[:space:]]+%s[(]`,                     // Python
	`^[[:space:]]*(pub[[:space:]]+)?(async[[:space:]]+)?fn[[:space:]]+%s[(<]`,   // Rust
	`^[[:space:]]*(async[[:space:]]+)?function[[:space:]]+%s[[:space:]]*[(]`,    // JS, TS, shell
	`^[[:space:]]*(test|it)[(][[:space:]]*['"` + "`" + `]%s['"` + "`" + `]`,     // JS, TS
	`^@test[[:space:]]+['"]%s['"]`,                                              // bats
	`^[[:space:]]*(static[[:space:]]+)?(void|int)[[:space:]]+%s[[:space:]]*[(]`, // C
	`^[[:space:]]*%s[[:space:]]*[(][)]`,                                         // shell
}

var identRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func (g gitSource) Added() (map[string]map[int]bool, error) {
	out, err := git(g.dir, "-c", "core.quotepath=false", "diff", "--unified=0", "--no-color", "--no-ext-diff",
		"--text", "--no-textconv", "--no-renames", "--src-prefix=a/", "--dst-prefix=b/", g.base, g.head, "--")
	if err != nil {
		return nil, err
	}
	return parseDiff(out)
}

func (g gitSource) File(name string) ([]byte, error) {
	out, err := git(g.dir, "show", g.head+":"+name)
	if err == nil && len(out) > maxFile {
		err = fmt.Errorf("%s: %d bytes, over the %d-byte bound", name, len(out), maxFile)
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
	var res []*regexp.Regexp
	for _, p := range declPatterns {
		pat := fmt.Sprintf(p, name)
		args = append(args, "-e", pat)
		res = append(res, regexp.MustCompile(pat))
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
func declaredInAny(out []byte, prefix string, read func(string) ([]byte, error), res []*regexp.Regexp, name string) (bool, error) {
	for _, f := range strings.Split(string(out), "\x00") {
		if f == "" {
			continue
		}
		file, ok := strings.CutPrefix(f, prefix)
		if !ok {
			return false, fmt.Errorf("git grep named %q, which does not start with %q", f, prefix)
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
func declaredInCode(file string, data []byte, res []*regexp.Regexp, name string) bool {
	commented := map[int]bool{}
	for _, b := range blocksOf(kindOf(file), data) {
		for _, s := range b.segs {
			if strings.Contains(s.text, name) {
				commented[s.line] = true
			}
		}
	}
	inString := stringLines(kindOf(file), data)
	for n, l := range strings.Split(string(data), "\n") {
		if commented[n+1] || inString[n+1] {
			continue
		}
		for _, re := range res {
			if re.MatchString(l) {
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
func parseDiff(out []byte) (map[string]map[int]bool, error) {
	added := map[string]map[int]bool{}
	cur := ""
	oldN, newN, next := 0, 0, 0
	for _, l := range strings.Split(string(out), "\n") {
		if oldN > 0 || newN > 0 {
			switch {
			case strings.HasPrefix(l, "+"):
				if cur != "" {
					added[cur][next] = true
				}
				next++
				newN--
			case strings.HasPrefix(l, "-"):
				oldN--
			case strings.HasPrefix(l, " "):
				next++
				oldN--
				newN--
			}
			continue
		}
		switch {
		case strings.HasPrefix(l, "+++ "):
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
			if cur != "" && added[cur] == nil {
				added[cur] = map[int]bool{}
			}
		}
	}
	return added, nil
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
