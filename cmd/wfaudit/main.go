// wfaudit reports GitHub Actions workflows that let somebody else's pull
// request reach this repository's secrets or write token.
//
//	wfaudit DIR...        # each DIR a checkout, or a directory of checkouts
//	wfaudit -api DIR...   # also ask GitHub what a job with no permissions gets
//	wfaudit -fail DIR...  # exit 1 if anything at MEDIUM or above is found
//
// Five rules, after GitHub Security Lab's "Keeping your GitHub Actions and
// workflows secure" series and the audits of the same names in zizmor:
//
//   - dangerous-trigger: pull_request_target or workflow_run, which run with
//     the base repository's secrets and a write token for pull requests from
//     forks. HIGH when the workflow also checks out the pull request's code
//     (the "pwn request"), MEDIUM otherwise.
//   - excessive-permissions: write-all anywhere (HIGH), or write granted at
//     the workflow level, where every job inherits it (MEDIUM).
//   - artipacked: actions/checkout keeps its token in .git/config unless
//     persist-credentials is false, and a job that then uploads the whole
//     workspace as an artifact publishes that token (HIGH).
//   - secrets-under-privileged-trigger: a secret read in a workflow with a
//     privileged trigger (MEDIUM).
//   - go-run-version: a run: step executing `go run <pkg>@<version>`. It
//     checks the deprecation of the module's LATEST release against
//     sum.golang.org, so a fresh tag sumdb has not indexed (404) turns CI
//     red with every test green (MEDIUM). Fix: a `tool` directive in a side
//     module and `go tool X`. See go.dev/ref/mod#go-run-version and
//     go.dev/doc/modules/managing-dependencies#tools.
//   - go-install-version: the same for `go install <pkg>@<version>` (MEDIUM).
//     The fix is the same side module, installed with `go -C DIR install`.
//
// `wfaudit --fix DIR` rewrites ONE repository: it creates a tools/<name> side
// module per distinct pinned version (the workflow's own pins, each kept),
// commits nothing unless --commit is given, and rewrites each step. See fix.go.
//
// Template injection -- an untrusted ${{ github.event... }} expanded inside
// run: -- is NOT checked here: actionlint already reports it, and two tools
// checking one thing disagree the day one of them is fixed.
//
// Written 2026-10-10, after an audit of go-widgets' 33 workflows had been
// attempted with grep in zsh: an unquoted $W was not word-split, grep read all
// 33 paths as one file name, and every section of the report listed every
// workflow. A tool that parses YAML cannot fail that way, and its tests say
// what each rule must and must not match.
//
// It reads working trees; it makes no API call unless -api is given, and then
// one per repository.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/go-fleettools/fleettools/internal/cli"
	"github.com/go-fleettools/fleettools/internal/fleet"
	"github.com/spf13/cobra"
)

const longHelp = `Audits the workflows under each DIR and reports what a job can reach.

With --api it also asks GitHub each repository's default token permission, which
costs one call per repository from the hourly budget the fleet's Renovate
runners share.

Flags may come before or after the directories: wfaudit --fix DIR --commit and
wfaudit --commit --fix DIR are the same command. --trailer "Key: value" (repeat
it) is appended to the --commit message, for example a Co-Authored-By line; no
identity is added by default. A tool pinned at a floating version (pkg@latest)
is frozen at what it resolves to today: "pinned pkg@latest -> vX.Y.Z" is printed
and written into the commit body.

--fix leaves a step alone, naming file:line and why, when the repository tree
is not provably at ${{ github.workspace }} there: no actions/checkout in the
job, a checkout with path:, repository: or a ref: other than the triggering
commit, or an earlier git checkout/git switch. After merging, read the first
run on the default branch: pull requests skip deploy jobs.

Exit status: 0 nothing above INFO, or --fail was not given; 1 a MEDIUM or HIGH
finding with --fail; 2 a workflow could not be read, or no .github/workflows was
found at all — a scan that read nothing must not look like a clean bill.`

func main() {
	fleet.WarnIfStale(os.Stderr)
	cli.Run(RootCmd())
}

// RootCmd builds the command with the real GitHub call behind --api.
func RootCmd() *cobra.Command { return command(defaultTokenPermission) }

// command is shared with run below, which injects a tokenPerm of its own: the
// tests must not reach GitHub, and that injection is the only reason run keeps
// a signature of its own.
func command(tokenPerm func(dir string) (string, error)) *cobra.Command {
	var api, failOn, fix, commit bool
	var trailers []string
	c := cli.New("wfaudit [flags] DIR...", "What a workflow job can reach", longHelp)
	c.Flags().SetInterspersed(true) // every operand is a directory: flags may follow it
	c.RunE = func(cmd *cobra.Command, args []string) error {
		if fix {
			return cli.FromStatus(runFix(cli.Out(cmd), cli.Err(cmd), fixOpts{commit, trailers}, args))
		}
		if commit || len(trailers) > 0 {
			return cli.FromStatus(usageError(cli.Err(cmd), "--commit and --trailer need --fix"))
		}
		return cli.FromStatus(audit(cli.Out(cmd), cli.Err(cmd), tokenPerm, api, failOn, args))
	}
	c.Flags().BoolVar(&fix, "fix", false,
		"rewrite ONE repository: move every go run/go install pkg@version of a run: step into a tools/<name> side module (tool directive) and read it with -modfile")
	c.Flags().BoolVar(&commit, "commit", false, "with --fix: commit the side modules and the rewritten workflows on the current branch")
	c.Flags().StringArrayVar(&trailers, "trailer", nil, "with --fix --commit: append \"Key: value\" to the commit message (repeatable), e.g. a Co-Authored-By line")
	f := c.Flags()
	f.BoolVar(&api, "api", false,
		"ask GitHub each repository's default token permission (one call per repository)")
	f.BoolVar(&failOn, "fail", false, "exit 1 when a MEDIUM or HIGH finding is reported")
	return c
}

// run keeps the signature this command's tests were written against.
func run(args []string, stdout, stderr io.Writer, tokenPerm func(dir string) (string, error)) int {
	return cli.Drive(command(tokenPerm), args, stdout, stderr)
}

func audit(stdout, stderr io.Writer, tokenPerm func(dir string) (string, error),
	api, failOn bool, dirs []string) int {
	if len(dirs) == 0 {
		fmt.Fprintln(stderr, "usage: wfaudit [--api] [--fail] DIR...")
		return 2
	}

	repos, err := findRepos(dirs)
	if err != nil {
		fmt.Fprintln(stderr, "wfaudit:", err)
		return 2
	}
	if len(repos) == 0 {
		// A scan that read nothing must not look like a clean bill.
		fmt.Fprintln(stderr, "wfaudit: no .github/workflows found under", strings.Join(dirs, " "))
		return 2
	}

	var all []Finding
	files, unreadable := 0, 0
	for _, repo := range repos {
		wfs, _ := filepath.Glob(filepath.Join(repo, ".github", "workflows", "*.y*ml"))
		sort.Strings(wfs)
		var repoFindings []Finding
		for _, wf := range wfs {
			src, err := os.ReadFile(wf)
			if err != nil {
				fmt.Fprintln(stderr, "wfaudit:", err)
				unreadable++
				continue
			}
			rel, _ := filepath.Rel(filepath.Dir(repo), wf)
			found, err := Audit(rel, src)
			if err != nil {
				fmt.Fprintln(stderr, "wfaudit:", err)
				unreadable++
				continue
			}
			files++
			repoFindings = append(repoFindings, found...)
		}
		if api {
			repoFindings = resolveDefaults(repo, repoFindings, tokenPerm, stderr)
		}
		all = append(all, repoFindings...)
	}

	counts := map[Severity]int{}
	for _, f := range all {
		fmt.Fprintln(stdout, f)
		counts[f.Severity]++
	}
	fmt.Fprintf(stdout, "\n%d repositories, %d workflows read, %d unreadable: %d HIGH, %d MEDIUM, %d INFO\n",
		len(repos), files, unreadable, counts[High], counts[Medium], counts[Info])
	if unreadable > 0 {
		return 2
	}
	if failOn && counts[High]+counts[Medium] > 0 {
		return 1
	}
	return 0
}

// resolveDefaults replaces the no-permissions INFO, which can only say "it
// depends", with what the repository's setting makes of it.
func resolveDefaults(repo string, fs []Finding, tokenPerm func(string) (string, error), stderr io.Writer) []Finding {
	has := false
	for _, f := range fs {
		if f.Rule == "no-permissions" {
			has = true
			break
		}
	}
	if !has {
		return fs
	}
	perm, err := tokenPerm(repo)
	if err != nil {
		fmt.Fprintf(stderr, "wfaudit: %s: default token permission unknown: %v\n", repo, err)
		return fs
	}
	out := fs[:0]
	for _, f := range fs {
		if f.Rule != "no-permissions" {
			out = append(out, f)
			continue
		}
		if perm == "write" {
			f.Severity = Medium
			f.Message = "jobs declare no permissions and the repository's default token is READ-WRITE: declare permissions: contents: read at the top, and grant more on the job that needs it"
			out = append(out, f)
		}
		// "read": the default is the narrow one, and the finding has nothing
		// left to say.
	}
	return out
}

// findRepos returns every directory, among args and their children, that has
// a .github/workflows directory.
func findRepos(args []string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	addIf := func(d string) bool {
		fi, err := os.Stat(filepath.Join(d, ".github", "workflows"))
		if err == nil && fi.IsDir() && !seen[d] {
			seen[d] = true
			out = append(out, d)
			return true
		}
		return false
	}
	for _, a := range args {
		fi, err := os.Stat(a)
		if err != nil {
			return nil, err
		}
		if !fi.IsDir() {
			return nil, fmt.Errorf("%s is not a directory", a)
		}
		if addIf(a) {
			continue
		}
		kids, err := os.ReadDir(a)
		if err != nil {
			return nil, err
		}
		for _, k := range kids {
			if k.IsDir() {
				addIf(filepath.Join(a, k.Name()))
			}
		}
	}
	return out, nil
}

// defaultTokenPermission asks GitHub what GITHUB_TOKEN gets in a job that
// declares nothing: "read" or "write".
func defaultTokenPermission(dir string) (string, error) {
	slug, err := originSlug(dir)
	if err != nil {
		return "", err
	}
	b, err := fleet.GH("api", "repos/"+slug+"/actions/permissions/workflow")
	if err != nil {
		return "", err
	}
	var v struct {
		Default string `json:"default_workflow_permissions"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return "", err
	}
	if v.Default != "read" && v.Default != "write" {
		return "", fmt.Errorf("unexpected answer %q", v.Default)
	}
	return v.Default, nil
}

// originSlug reads owner/repo from the checkout's origin remote.
func originSlug(dir string) (string, error) {
	b, err := exec.Command("git", "-C", dir, "remote", "get-url", "origin").Output()
	if err != nil {
		return "", fmt.Errorf("no origin remote: %w", err)
	}
	return slugFromURL(strings.TrimSpace(string(b)))
}

func slugFromURL(u string) (string, error) {
	u = strings.TrimSuffix(u, ".git")
	for _, p := range []string{"https://github.com/", "git@github.com:", "ssh://git@github.com/"} {
		if strings.HasPrefix(u, p) {
			s := strings.TrimPrefix(u, p)
			if strings.Count(s, "/") == 1 {
				return s, nil
			}
		}
	}
	// The URL itself is never printed: a remote can carry a credential
	// (https://x:TOKEN@github.com/...), and an error message is an output
	// stream like any other.
	return "", fmt.Errorf("origin is not a plain github.com URL")
}
