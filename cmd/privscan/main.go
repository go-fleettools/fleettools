// Command privscan finds, and fixes, a person's own paths, account name and
// document names in text that is about to be published — or has been.
//
//	privscan [flags] FILE...                 before sending
//	privscan --fix FILE...                   rewrite them
//	privscan --repo owner/name               after sending
//	privscan --org go-tex                    the whole fleet
//
// ⛔⛔ WHY IT EXISTS. On 2026-11-09 three issues were filed whose bodies each
// carried `/Users/<account>/Documents/<project>/<file>.tex` — a home directory,
// an account name, a directory layout and the name of an unpublished document.
// Nobody noticed until the user asked "did you leak my name", and the rule they
// then set is the one this enforces: no leak of a name, nor of a path or file
// name, on a user's file system.
//
// ⛔ Editing a body afterwards does not undo it. GitHub keeps the original under
// "edited" for anyone who opens the history, which is why this command is meant
// to run BEFORE the send — as a gate inside the program that sends — and why
// --fix refuses to touch a forge body: the remedy there is to delete and
// re-create, not to rewrite.
//
// ⛔ It reads issue and pull-request COMMENTS, not only bodies. A code search
// does not index comments reliably, so the first sweep done by searching found
// one leak and could not have found a second in a comment. The repository-wide
// comment endpoints cost one paginated call each, which is cheaper than one call
// per issue and reads everything.
//
// The findings do not reprint what they found unless --show asks: a refusal is
// printed where the body was going, and that is sometimes a public CI log.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"

	"github.com/go-fleettools/fleettools/internal/cli"
	"github.com/go-fleettools/fleettools/internal/fleet"
	"github.com/go-fleettools/fleettools/internal/privpath"
	"github.com/spf13/cobra"
)

// maxForge bounds one forge answer held in memory by decodeItems.
var maxForge = 1 << 30

const longHelp = `Reports every place a text names a person's own file system: a home directory,
the account name inside it, and the project and document names along the path.
Each of the three is also hunted ON ITS OWN, away from the path that revealed
it, because a body can carry the path in one section and the bare name in a
session label further down.

    privscan body.md                       before you send it
    privscan --fix body.md                 rewrite it, in place
    privscan --repo go-tex/engine          what is already published
    privscan --org go-tex --org go-widgets a fleet sweep, comments included
    privscan --name bruno --repo o/r       hunt a name no path in the text shows

By default a finding prints its line, column and kind but NOT the text it
matched, because a refusal is printed where the body was going and that is
sometimes a public log. --show prints the match, for a local run.

--fix rewrites FILES only. A forge body cannot be fixed by rewriting: the edit
history keeps the original, so the remedy there is to delete and re-create.

Private: the account, a host and a share. Document and folder names are KEPT.
--fix removes only the private PREFIX of a path and keeps the rest, which is
public text: a toolchain under the module cache becomes $GOROOT/src/..., the
module cache $GOMODCACHE/..., a path in a local clone that clone's module path
(from go.mod, else the origin remote) plus the path inside it, anything else
under home ~/.... Path components are never hunted as bare words; the account
name is. A clone directory whose name differs from the public one is elided from
the prose only with --repo owner/name, and only if that public repository does
not contain the name. The original is kept under the user config dir
(fleettools/privscan/backups), never beside the file, so it cannot be committed;
an existing backup refuses the fix, and a file that would still leak after the
rewrite is not touched. A table of every replaced kind and its count is printed
before the verdict (the private text itself only with --show): "clean" certifies
privacy, NOT readability.

    privscan export SRC OUT     the only sanctioned way to make a file for readers
                                outside GitHub: rewrites SRC, re-scans the result
                                BEFORE it has the name OUT, writes nothing and
                                exits 1 if anything private is left, and records
                                OUT's sha256 under the user config dir
                                (fleettools/privscan/exports).

The account of the user running the command is hunted by default, so that a body
naming it with no path in it is still caught; --no-self turns that off.

Exit status: 0 nothing found, 1 something found (or, with --fix, fixed), 2 the
question could not be put — an unreadable file, a failed API call.`

// ghAPI is the seam a test replaces.
var ghAPI = fleet.GH

func main() {
	fleet.WarnIfStale(os.Stderr)
	cli.Run(RootCmd())
}

// RootCmd builds the command. Tests drive it through run, below.
func RootCmd() *cobra.Command {
	var (
		o      options
		noSelf bool
	)
	c := cli.New("privscan [flags] FILE...",
		"Whether a text names a person's own paths, account or documents", longHelp)
	c.RunE = func(cmd *cobra.Command, args []string) error {
		o.self = !noSelf
		return cli.FromStatus(scan(cli.Out(cmd), cli.Err(cmd), o, args))
	}
	f := c.Flags()
	f.BoolVar(&o.fix, "fix", false, "rewrite the files with every finding replaced")
	f.BoolVar(&o.show, "show", false, "print the matched text (a local run, never a log)")
	f.BoolVar(&noSelf, "no-self", false, "do not hunt the running account's own name")
	f.StringArrayVar(&o.names, "name", nil, "also hunt this name, with no path needed to learn it")
	f.StringArrayVar(&o.repos, "repo", nil, "scan this repository's issues, pulls and comments")
	f.StringArrayVar(&o.orgs, "org", nil, "scan every repository of this organisation")
	f.BoolVar(&o.accounts, "accounts", false,
		"report WHOSE file systems were named, and whether this machine's account is among them")
	c.AddCommand(exportCmd())
	return c
}

func run(args []string, out, errOut io.Writer) int {
	return cli.Drive(RootCmd(), args, out, errOut)
}

type options struct {
	fix      bool
	show     bool
	self     bool
	accounts bool
	names    []string
	repos    []string
	orgs     []string
	// publicRepo is the repository a private clone directory name is checked
	// against, for --fix and export.
	publicRepo string
}

// roll collects, across every input, whose file systems were named.
//
// ⛔ It exists because a COUNT cannot answer the question a sweep is run to
// answer. The first sweep of this fleet printed 509 findings over 60
// repositories, and no reading of that list said whether one of them was the
// owner of the machine — which is the entire question. Grouping by account
// answered it in one line: of ten accounts, one was ours.
type roll struct {
	texts map[string][]string // account → the texts naming it
	order []string
}

func (r *roll) add(account, ref string) {
	if account == "" {
		return
	}
	if r.texts == nil {
		r.texts = map[string][]string{}
	}
	if _, ok := r.texts[account]; !ok {
		r.order = append(r.order, account)
	}
	for _, s := range r.texts[account] {
		if s == ref {
			return
		}
	}
	r.texts[account] = append(r.texts[account], ref)
}

// report prints the roll and says whether this machine's account is in it.
//
// ⛔ The verdict is a SENTENCE, not a number. "45 findings" is what a reader
// takes for an answer and is not one; "the running account is / is not named" is
// the answer, and it is the line this command exists to print.
func (r *roll) report(out io.Writer, self, absent string) bool {
	mine := false
	sort.Slice(r.order, func(i, j int) bool {
		if len(r.texts[r.order[i]]) != len(r.texts[r.order[j]]) {
			return len(r.texts[r.order[i]]) > len(r.texts[r.order[j]])
		}
		return r.order[i] < r.order[j]
	})
	fmt.Fprintf(out, "\n%d account(s) named:\n", len(r.order))
	for _, a := range r.order {
		tag := ""
		if a == self && self != "" {
			tag = "   ⛔ THIS MACHINE'S ACCOUNT"
			mine = true
		}
		fmt.Fprintf(out, "  %-24s %3d text(s)%s\n", a, len(r.texts[a]), tag)
		for i, ref := range r.texts[a] {
			if i == 4 {
				fmt.Fprintf(out, "      … and %d more\n", len(r.texts[a])-i)
				break
			}
			fmt.Fprintf(out, "      %s\n", ref)
		}
	}
	if mine {
		fmt.Fprintln(out, "\nVERDICT: this machine's account IS named. The texts above are the remediation list.")
		return true
	}
	// ⛔ `absent` is the caller's sentence for "not in the roll", and there are
	// four of them, not one. See selfVerdict: not checked, unreadable, generic,
	// or genuinely absent. Printing one sentence for all four is what CI caught.
	fmt.Fprintln(out, "\n"+absent)
	return false
}

// selfVerdict says what this run can honestly conclude about this machine: the
// account to flag in the roll, and the sentence to print when it is not there.
//
// ⛔⛔ FOUR STATES, FOUR SENTENCES. The first version printed "could not be
// read" whenever privpath.SelfNames was empty, which on a CI runner was false —
// the account was read, and it is `runner`, which identifies nobody. It also
// computed a verdict about a name the run had been told to ignore with
// --no-self. An instrument whose outcomes print alike measures nothing, and a
// verdict about a check that did not run is worse than no verdict.
func selfVerdict(o options) (self, absent string) {
	name, generic := privpath.Self()
	return verdictFor(o.self, name, generic)
}

// verdictFor is selfVerdict's decision, separated from reading the machine.
//
// ⛔ It is a pure function so that EVERY state has a test, not only the one the
// test host happens to be in. The pair this replaced asserted whatever a
// personal workstation produces and was red on the first CI runner it met; a
// branch exercised on one kind of machine only is a branch with no control.
func verdictFor(checked bool, name string, generic bool) (self, absent string) {
	switch {
	case !checked:
		return "", "this machine's account was NOT checked (--no-self), so no verdict about it is offered."
	case name == "":
		return "", "this machine's home directory could not be read, so no verdict about it is offered."
	case generic:
		return "", fmt.Sprintf("this machine's account is %q, which identifies nobody — a CI image or a container — so it has nothing of its own to disclose.", name)
	}
	return name, "VERDICT: this machine's account is NOT among the accounts named."
}

// scan is the command's work.
func scan(out, errOut io.Writer, o options, files []string) int {
	if len(files) == 0 && len(o.repos) == 0 && len(o.orgs) == 0 {
		fmt.Fprintln(errOut, longHelp)
		return 2
	}
	// ⛔ --fix on a forge body is refused rather than attempted. Rewriting one
	// does not remove what it published: the original stays under "edited". A
	// tool that offered the fix would be telling the author the leak is undone.
	// With --fix, ONE --repo names the public repository a clone directory name
	// is checked against (see huntDir); it is not scanned.
	if o.fix && (len(o.orgs) > 0 || len(o.repos) > 1 || len(files) == 0) {
		fmt.Fprintln(errOut, "privscan: --fix rewrites files only. A published body keeps its original under \"edited\", so rewriting it does not undo the disclosure — delete and re-create it instead (ghissue --delete).")
		return 2
	}
	if o.fix && len(o.repos) == 1 {
		o.publicRepo, o.repos = o.repos[0], nil
	}
	if o.fix && !validRepo(errOut, o) {
		return 2
	}

	known := o.names
	if o.self {
		known = append(known, privpath.SelfNames()...)
	}

	status := 0
	found, inputs := 0, 0
	var r roll

	for _, p := range files {
		inputs++
		n, code := scanFile(out, errOut, o, known, p, &r)
		found += n
		status = worse(status, code)
	}

	repos := o.repos
	for _, org := range o.orgs {
		got, err := fleet.Repos(org)
		if err != nil {
			fmt.Fprintf(errOut, "privscan: listing %s: %v\n", org, err)
			status = worse(status, 2)
			continue
		}
		for _, r := range got {
			repos = append(repos, r.FullName)
		}
	}
	sort.Strings(repos)
	for _, name := range repos {
		inputs++
		n, code := scanRepo(out, errOut, o, known, name, &r)
		found += n
		status = worse(status, code)
	}

	// ⛔ The summary says how many inputs were READ, not only what was found. A
	// sweep that could not read its population and reported zero findings reads
	// exactly like a clean fleet, and this repository has that defect on record.
	fmt.Fprintf(out, "\nprivscan: %d finding(s) across %d input(s)\n", found, inputs)
	if o.accounts {
		self, absent := selfVerdict(o)
		r.report(out, self, absent)
	}
	if found > 0 {
		status = worse(status, 1)
	}
	return status
}

// worse keeps the most serious status seen: 2 (could not answer) outranks 1
// (found), which outranks 0. A sweep that failed halfway must not report the
// status of its clean half.
func worse(a, b int) int {
	if a == 2 || b == 2 {
		return 2
	}
	if a == 1 || b == 1 {
		return 1
	}
	return 0
}

// selfAccount is what --self contributes, for this command's tests to read.
//
// ⛔ It delegates to privpath rather than calling os.UserHomeDir again: the gate
// inside ghissue hunts the same name, and two copies of "who am I" would let the
// scanner and the door disagree about whose machine is being protected.
func selfAccount() string {
	if n := privpath.SelfNames(); len(n) > 0 {
		return n[0]
	}
	return ""
}

func scanFile(out, errOut io.Writer, o options, known []string, file string, r *roll) (int, int) {
	b, err := readBounded(file)
	if err != nil {
		fmt.Fprintf(errOut, "privscan: %s\n", scrub(err))
		return 0, 2
	}
	// path is the NAME TO PRINT (home written as "~"); file is the one to open.
	path := tildeHome(file)
	text := string(b)
	found := privpath.ScanKnown(text, known)
	if o.fix {
		res := rewriteText(errOut, o, known, text)
		// ⛔ THE RESIDUAL SCAN ALWAYS RUNS, also when the fix replaced nothing: an
		// account inside a word ("Aliciana") is not something the fix can
		// replace, and answering "clean" there while the gate refuses the same
		// file was review 562 r5 S1.
		if rest := privpath.ScanKnown(res.Text, append(append([]string{}, known...), privpath.Identities(text)...)); len(rest) > 0 {
			fmt.Fprintf(errOut, "privscan: %s still holds %d finding(s) after the fix; the file was not rewritten\n", path, len(rest))
			return len(rest), 2
		}
		n := res.Total()
		if n == 0 {
			fmt.Fprintf(out, "%s: clean\n", path)
			return 0, 0
		}
		// ⛔ THE ORIGINAL IS NEVER LOST. The first --fix overwrote the report with
		// 301 elisions and kept nothing. The backup is written first, with
		// O_EXCL: an existing backup is refused, never overwritten, because it
		// may be the only copy of an earlier original.
		// The backup holds the private text: it lives under the user config dir,
		// where `git add .` cannot reach it.
		bak, err := backupPath(file)
		if err == nil {
			err = os.MkdirAll(filepath.Dir(bak), 0o700)
		}
		if err == nil {
			// MkdirAll leaves an existing directory as it is: one made 0755 by
			// another tool would list the base name of every fixed report.
			err = os.Chmod(filepath.Dir(bak), 0o700)
		}
		if err == nil {
			err = writeNew(bak, b, 0o600)
		}
		if err != nil {
			fmt.Fprintf(errOut, "privscan: not rewriting %s: cannot keep the original (%s)\n", tildeHome(path), scrub(err))
			return 0, 2
		}
		if err := replaceFile(file, []byte(res.Text)); err != nil {
			fmt.Fprintf(errOut, "privscan: %s (the original is untouched; backup at %s)\n", scrub(err), tildeHome(bak))
			return 0, 2
		}
		printTable(out, res, o.show)
		fmt.Fprintf(out, "%s: %d replacement(s); original kept as %s\n", path, res.Total(), tildeHome(bak))
		return res.Total(), 0
	}
	for _, f := range found {
		r.add(f.Account, file)
	}
	report(out, o, file, found)
	return len(found), 0
}

// item is one piece of forge text.
type item struct {
	Ref  string
	Kind string
	Body string
}

func scanRepo(out, errOut io.Writer, o options, known []string, repo string, r *roll) (int, int) {
	items, err := forgeText(repo)
	if err != nil {
		fmt.Fprintf(errOut, "privscan: %s: %s\n", repo, scrub(err))
		return 0, 2
	}
	found := 0
	for _, it := range items {
		f := privpath.ScanKnown(it.Body, known)
		if len(f) == 0 {
			continue
		}
		found += len(f)
		ref := it.Ref + " (" + it.Kind + ")"
		for _, one := range f {
			r.add(one.Account, ref)
		}
		report(out, o, ref, f)
	}
	if found == 0 {
		fmt.Fprintf(out, "%s: clean (%d texts read)\n", repo, len(items))
	}
	return found, 0
}

// forgeText reads every body and comment of a repository.
//
// ⛔ Three paginated calls, not one per issue: the repository-wide comment
// endpoints return every comment at once. A sweep that reads only issue bodies
// is blind to exactly the place a long thread puts a path, and a code search
// does not index comments reliably — which is why the first sweep of this leak
// could not have found a second occurrence in a comment.
func forgeText(repo string) ([]item, error) {
	var out []item
	for _, src := range []struct{ path, kind string }{
		{"repos/" + repo + "/issues?state=all&per_page=100", "issue or pull body"},
		{"repos/" + repo + "/issues/comments?per_page=100", "comment"},
		{"repos/" + repo + "/pulls/comments?per_page=100", "review comment"},
	} {
		raw, err := ghAPI("api", "-X", "GET", src.path, "--paginate")
		if err != nil {
			return nil, fmt.Errorf("%s: %w", src.path, err)
		}
		got, err := decodeItems(raw, repo, src.kind)
		if err != nil {
			return nil, err
		}
		out = append(out, got...)
	}
	return out, nil
}

// decodeItems reads gh's --paginate output, which concatenates one JSON array
// per page rather than merging them.
func decodeItems(raw []byte, repo, kind string) ([]item, error) {
	if len(raw) > maxForge {
		return nil, fmt.Errorf("%s of %s: the answer is larger than %d bytes", kind, repo, maxForge)
	}
	var out []item
	dec := json.NewDecoder(bytes.NewReader(raw))
	// ⛔ The loop ends on ANY error by construction: no branch has to remember to
	// return, so a decoder that keeps failing cannot loop for ever.
	var err error
	for err == nil {
		var page []struct {
			Number int    `json:"number"`
			Title  string `json:"title"`
			Body   string `json:"body"`
			URL    string `json:"html_url"`
			Issue  string `json:"issue_url"`
			PR     string `json:"pull_request_url"`
		}
		err = dec.Decode(&page)
		for _, p := range page {
			ref := p.URL
			if p.Number != 0 {
				ref = fmt.Sprintf("%s#%d", repo, p.Number)
			}
			// A title is published text too, and the leak's own three issues
			// were caught in bodies only because nobody looked at the titles.
			if p.Title != "" {
				out = append(out, item{ref, kind + " title", p.Title})
			}
			out = append(out, item{ref, kind, p.Body})
		}
	}
	if err != io.EOF {
		return out, fmt.Errorf("%s %s: %w", repo, kind, err)
	}
	return out, nil
}

func report(out io.Writer, o options, name string, found []privpath.Finding) {
	if len(found) == 0 {
		fmt.Fprintf(out, "%s: clean\n", name)
		return
	}
	fmt.Fprintf(out, "%s: %d finding(s)\n", name, len(found))
	for _, f := range found {
		if o.show {
			fmt.Fprintf(out, "  %s\n", f.Reveal())
		} else {
			fmt.Fprintf(out, "  %s\n", f.String())
		}
	}
}
