// Command commentclaim refuses a push whose added comments make a claim that
// nothing holds.
//
// The lesson (memory a-comment-that-promises-what-no-gate-holds) recurred four
// times on 2026-12-13: a comment said what the code holds, and no test or
// measurement stood behind it. This program reads the comment lines a diff adds
// or changes and asks each claim to name its holder.
package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/go-fleettools/fleettools/internal/fleet"
	cli "github.com/go-fleettools/fleettools/internal/hcli"
	"github.com/go-hamadryad/hamadryad/cobra"
)

const longHelp = `Refuses added comments that claim an absolute and name nothing that holds it.

  commentclaim [--repo DIR] BASE HEAD   judge the comment lines of BASE..HEAD
  commentclaim --hook                   read a pre-push stdin, judge each ref
  commentclaim --last N                 calibration: judge each of the last N commits

Languages: Go, C-family, JavaScript and TypeScript (JSX too), Rust, Java,
Swift and Kotlin (// and /* */, with each language's strings), HCL (#, // and
/* */), # (YAML, shell, Python, Ruby, TOML, Make), HTML and Hugo ({{/* */}}, <!-- -->).
Other files are not read, except Markdown for the dependency-count rule below.

A claim is a comment line ADDED by the diff (a changed line counts as added)
holding one of: always, impossible, no escape, guarantee,
by construction, without exception, "fails the build", "breaks the build",
"no way around". Never, cannot, "nobody can" and "no way to" are not claims:
they describe inputs and problems far more often than they promise. "Always"
is skipped when a neighbour makes it history or a hedge ("has always", "almost
always", "not always"); "the guard that always refuses" is a claim. A span in
double quotes or backticks is a mention (and its claim word is not read) only
when it opens before a non-space, closes on the same line within 60 bytes
after a non-space, and, for a double quote, neither opens after a word
character (3" board) nor closes before one; so a stray quote or an inch mark
hides nothing, and a long quotation is not a mention: reword it. Comments in
a test file (_test.go, test_*.py, *.test.ts, *.spec.js and the like, outside
testdata) are not judged for claims: the file is the test that holds them. The
weaker words
all, every, none, entire and exactly count only beside a word that says something
is enforced (enforce, prevent, forbid, ensure). A comment that states two or more
different counts ("of which three are external", "only two are") is a claim too:
a count is a promise about a list.

A second rule reads Markdown too: a line that states a package or dependency
count with its number ("214 packages", "12 dependencies", "205 are the standard
library") is refused unless its block also names GOOS, GOARCH and CGO_ENABLED,
because the count of go list -deps moves with the triplet (measured 214, 215
and 216). No holder rescues it.

A claim is held when its comment block, or a trailer of the pushed commits that
is bound to its file, has one of:

  held by TestName          the test must exist in the head tree: a function
                            DECLARED so in a test file, on a line the lexer
                            does not read as a comment (a mention in a comment
                            or a string is not one, nor is a declaration inside
                            a // or /* */ comment, a Go raw string or a Python
                            triple-quoted string; that the test fails without
                            the guard is for mutsweep, not for this program)
  Held-by: PATH TestName    the same, as a commit trailer, for the claims of the
  Held-by: PATH:LINE TestName   file PATH, or of the block holding its line LINE

A measured exit status is not a holder: nothing here runs the command, so it
would be an unverified exemption. A trailer that names no file holds nothing: one trailer must not clear every
claim of a push. The holder is read per comment block, not per claim. A named
test that does not exist is refused in its own right.

There is no flag, variable or marker that skips a comment. The only text not
read for claim words is a short quoted or backticked span (a mention, above)
and a test file; a claim that is false-positive is reworded or given its holder.

A file in Go, C-family, JavaScript or TypeScript, Rust, Java, Swift or Kotlin
that ends inside a comment, a string or a template literal (an unterminated /*,
a raw string, a """ or #""" string, a #/ regex, a backtick), and a Python file
that ends inside a triple-quoted string or holds a quoted string that does not
close on its line (a backslash at the end of the line continues it; a line that
opens an f-string is read as PEP 701 reads it, fields may span lines; a field
string that does not close, or an f-string that never closes, is refused), was not
understood by the lexer, and is refused as "could not lex FILE", exit 2, and
never read as having no claim. The # languages other than Python (shell, YAML,
Make, HCL, Ruby, TOML) have no such check. Swift extended delimiters (#"…"#, #"""…"""#,
#/…/# with any number of #) and JavaScript template literals with nested ${…}
are read; a Kotlin """ string has no escapes, a Java or Swift one has. Rust
strings that span lines, C++ R"delim(...)delim" raw strings, and strings that a
backslash continues across lines (C, JavaScript, Python) are read too; CRLF
line ends are read as LF.

Exit status: 0 nothing refused, 1 a claim is unheld, 2 it could not be read.
Under --hook a 2 is reported as 1, as every fleet hook does.`

// stdin is replaceable by a test.
var stdin io.Reader = os.Stdin

// newSource is replaceable by a test that wants a fake.
var newSource = func(dir, base, head string) source { return gitSource{dir, base, head} }

const zeroSHA = "0000000000000000000000000000000000000000"

func main() {
	fleet.WarnIfStale(os.Stderr)
	cli.Run(RootCmd())
}

// RootCmd builds the command.
func RootCmd() *cobra.Command {
	var hook bool
	var repo string
	var last int
	c := cli.New("commentclaim [flags] [BASE HEAD]", "Does every absolute claim in the added comments name its holder?", longHelp)
	c.RunE = func(cmd *cobra.Command, args []string) error {
		switch {
		case last > 0 && (hook || len(args) != 0):
			return cli.Unanswerable("usage: --last takes no BASE HEAD and no --hook")
		case last > 0:
			return sweep(cli.Out(cmd), repo, last)
		case hook && len(args) != 0:
			return cli.Unanswerable("usage: --hook takes no arguments")
		case hook:
			return runHook(cli.Err(cmd), repo)
		case len(args) != 2:
			return cli.Unanswerable("usage: commentclaim [--repo DIR] BASE HEAD")
		}
		return judgeRange(cli.Out(cmd), repo, args[0], args[1])
	}
	c.Flags().BoolVar(&hook, "hook", false, "read a pre-push stdin (local ref, local sha, remote ref, remote sha) and judge each ref")
	c.Flags().StringVar(&repo, "repo", ".", "the repository to read")
	c.Flags().IntVar(&last, "last", 0, "calibration: judge each of the last N commits against its parent")
	return c
}

// report prints the findings and returns the status: 1 when there are any.
func report(w io.Writer, fs []finding) error {
	for _, f := range fs {
		fmt.Fprintln(w, "refused", f)
	}
	if len(fs) == 0 {
		return nil
	}
	fmt.Fprintf(w, "%d claim(s) name no holder. Add `held by TestName` (the test must exist) to the comment.\n", len(fs))
	return cli.Found("%d unheld claim(s)", len(fs))
}

func judgeRange(w io.Writer, repo, base, head string) error {
	fs, err := analyze(newSource(repo, base, head))
	if err != nil {
		return cli.Unanswerable("commentclaim: %v", err)
	}
	return report(w, fs)
}

// runHook reads the pre-push protocol on stdin: one line per ref,
// "<local ref> <local sha> <remote ref> <remote sha>". A deletion has a zero
// local sha and nothing to judge; a new branch has a zero remote sha and is judged
// against its merge base with the remote default branch.
func runHook(w io.Writer, repo string) error {
	var all []finding
	sc := bufio.NewScanner(stdin)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) != 4 {
			return cli.Unanswerable("commentclaim: unreadable pre-push line %q", sc.Text())
		}
		local, remote := f[1], f[3]
		if local == zeroSHA {
			continue
		}
		base := remote
		if remote == zeroSHA {
			out, err := git(repo, "merge-base", local, "origin/HEAD")
			if err != nil {
				return cli.Unanswerable("commentclaim: no base for a new branch: %v", err)
			}
			base = strings.TrimSpace(string(out))
		}
		fs, err := analyze(newSource(repo, base, local))
		if err != nil {
			return cli.Unanswerable("commentclaim: %v", err)
		}
		all = append(all, fs...)
	}
	if err := sc.Err(); err != nil {
		return cli.Unanswerable("commentclaim: reading stdin: %v", err)
	}
	return report(w, all)
}

// sweep judges each of the last n non-merge commits against its parent and
// prints every finding, then a count per rule. It is how the claim vocabulary
// is calibrated: the findings are read by hand and sorted into true and false.
// It exits 0 unless a commit could not be read.
func sweep(w io.Writer, repo string, n int) error {
	out, err := git(repo, "rev-list", "--no-merges", "--parents", "-n", strconv.Itoa(n), "HEAD")
	if err != nil {
		return cli.Unanswerable("commentclaim: %v", err)
	}
	perRule := map[string]int{}
	commits, flagged, roots := 0, 0, 0
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		f := strings.Fields(l)
		if len(f) < 2 {
			roots++
			continue
		}
		commits++
		fs, err := analyze(newSource(repo, f[1], f[0]))
		if err != nil {
			return cli.Unanswerable("commentclaim: %s: %v", f[0], err)
		}
		if len(fs) > 0 {
			flagged++
		}
		for _, x := range fs {
			perRule[x.rule]++
			fmt.Fprintf(w, "%s %s\n", f[0][:min(8, len(f[0]))], x)
		}
	}
	rules := make([]string, 0, len(perRule))
	for r := range perRule {
		rules = append(rules, r)
	}
	sort.Strings(rules)
	fmt.Fprintf(w, "commits judged: %d (root commits skipped: %d); commits with a finding: %d\n", commits, roots, flagged)
	for _, r := range rules {
		fmt.Fprintf(w, "  %-16s %d\n", r, perRule[r])
	}
	return nil
}
