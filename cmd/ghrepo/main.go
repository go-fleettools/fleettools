// Command ghrepo does the repository-level GitHub writes sessions used to type
// with `gh`: fork, edit settings (description, homepage, topics), rename,
// archive, delete, change visibility, sync a fork with its upstream, and set
// an Actions secret.
// Creating a repository stays with ghnew.
//
// Every verb shows the repository first (full name, archived, fork and parent,
// default branch, URL) and reports the state the API returns afterwards, not
// the one asked for. The destructive verbs (archive, delete, rename,
// visibility public|private) need
// --confirm repeating owner/repo exactly; there is no default.
//
// The token is read from a 0600 file and sent only in the Authorization header,
// over https, with redirects refused. A secret's value comes only from a 0600
// file or stdin, is sealed with the repository's Actions public key and is
// never printed.
//
// References (read 2026-11-08):
//
//	https://docs.github.com/en/rest/repos/forks            POST /repos/{o}/{r}/forks, body organization, name; 202, asynchronous
//	https://docs.github.com/en/rest/repos/repos            PATCH /repos/{o}/{r} (name, description, homepage, archived; 200, 307);
//	                                                       DELETE /repos/{o}/{r} (204, needs delete_repo scope; 403/409/307);
//	                                                       PUT /repos/{o}/{r}/topics, names array REPLACES the set (200)
//	https://docs.github.com/en/rest/branches/branches      POST /repos/{o}/{r}/merge-upstream, body branch; 200 merge_type, 409 conflict, 422
//	https://docs.github.com/en/rest/actions/secrets        GET .../actions/secrets/public-key (key_id, key);
//	                                                       PUT .../actions/secrets/{name}, encrypted_value + key_id; 201 created, 204 updated
//	https://docs.github.com/en/rest/repos/repos#enable-private-vulnerability-reporting-for-a-repository
//	                                                       PUT|DELETE|GET /repos/{o}/{r}/private-vulnerability-reporting;
//	                                                       204 for the writes (admin access), GET 200 {"enabled": bool}; 422
//
// environments (read 2026-12-21):
//
//	https://docs.github.com/en/rest/deployments/environments
//	                                                       PUT|GET /repos/{o}/{r}/environments/{name}; PUT body deployment_branch_policy
//	                                                       {protected_branches, custom_branch_policies} (must be opposites), 200, 422
//	https://docs.github.com/en/rest/deployments/branch-policies
//	                                                       GET|POST .../environments/{name}/deployment-branch-policies (name, type; 200, 303 exists, 404);
//	                                                       DELETE .../deployment-branch-policies/{id}, 204
//	https://docs.github.com/en/rest/actions/secrets        GET|PUT|DELETE .../environments/{name}/secrets[/public-key|/{secret}];
//	                                                       DELETE /repos/{o}/{r}/actions/secrets/{secret}, 204
//
// transfer (read 2026-11-20):
//
//	https://docs.github.com/en/rest/repos/repos#transfer-a-repository
//	                                                       POST /repos/{o}/{r}/transfer, body new_owner, new_name?; 202, asynchronous
package main

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/go-fleettools/fleettools/internal/reponame"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/go-fleettools/fleettools/internal/cli"
	"github.com/go-fleettools/fleettools/internal/fleet"
	"github.com/go-fleettools/fleettools/internal/ghtoken"
	"github.com/spf13/cobra"
	"golang.org/x/crypto/nacl/box"
)

const (
	maxDesc     = 64 << 10
	maxResponse = 1 << 20
	maxSecret   = 48 << 10 // GitHub's limit on a secret's size
	timeout     = 30 * time.Second
	apiBase     = "https://api.github.com"
)

// Transfer polling; tests shorten them.
var (
	transferPollEvery = 2 * time.Second
	transferWait      = 2 * time.Minute
)

const longHelp = `Repository-level GitHub writes, each after showing the repository.

  ghrepo <owner/repo> fork [--org O] [--name N]
  ghrepo <owner/repo> edit [--description-file F | --description D] [--homepage U] [--topic T ...]
  ghrepo <owner/repo> rename <new-name> --confirm <owner/repo>
  ghrepo <owner/repo> archive --confirm <owner/repo>
  ghrepo <owner/repo> delete --confirm <owner/repo>
  ghrepo <owner/repo> transfer <new-owner> [--name N] --confirm <owner/repo>
  ghrepo <owner/repo> sync [--branch B]
  ghrepo <owner/repo> secret-set <NAME> (--value-file F | --value-stdin) [--env E]
  ghrepo <owner/repo> secret-delete <NAME> --confirm <owner/repo> [--env E]
  ghrepo <owner/repo> environment <NAME> --branch B [--branch B ...]
  ghrepo <owner/repo> pages <workflow|gh-pages>
  ghrepo <owner/repo> private-reporting <enable|disable|status>
  ghrepo <owner/repo> issues <enable|disable|status>
  ghrepo <owner/repo> actions <enable|status>
  ghrepo <owner/repo> visibility status
  ghrepo <owner/repo> visibility <public|private> --confirm <owner/repo>

issues switches the issues tab on or off (a fork starts with it off); the state
is read back. actions turns GitHub Actions on and enables the workflows a fork
left in "disabled_fork" (a fork's workflows stay off until someone enables
them); workflows disabled by hand are listed, never switched on.

visibility status reads it. visibility public|private shows the repository, its
current visibility, every branch (refused if they cannot all be listed) and what
GitHub's documentation says the change exposes or loses, then writes and reads
the state back. Publishing shows everyone the code, the git history, tags, issues,
pull requests and Actions logs. From public to private, stars and watchers are
erased and public forks are detached. If the reply to the write is lost, the
state is read back and reported as applied, not seen as applied, or UNKNOWN; the
write is never sent again. It needs --confirm owner/repo, also with --dry-run.

environment creates or updates a deployment environment restricted to the
given branch patterns (deployment_branch_policy: custom policies only), makes
its branch policies EXACTLY the --branch set (extra ones are deleted), and reads
the environment and its policies back, failing if they differ. Reviewers and
wait timers are not sent. secret-set --env seals with the ENVIRONMENT's public
key (the environment must exist). secret-delete removes a repository secret, or
an environment secret with --env, and reads the secrets list back to prove it
is gone.

transfer moves the repository to another user or organization, optionally
renaming it (--name). It is refused when <new-owner>/<name> already exists. The
API answers 202 and the move is asynchronous: ghrepo then polls the new address
until it answers (up to 2 minutes) and prints the new URL; GitHub redirects the
old URL. A transfer to a user (not an organization) must be accepted by that
user, so the wait may time out although the request stands.

private-reporting turns GitHub's private vulnerability reporting on or off, or
reads it; the state is read back after a write. It needs admin access.

pages workflow makes the Pages site publish what a workflow deploys (build type
"workflow"), creating the site when there is none. A repository named
<org>.github.io starts as "legacy", which publishes the repository's own files
from main; a site whose workflow builds its content needs this once. It is the
going back to "legacy" is refused.

pages gh-pages creates the Pages site of a documentation repository, served
from its gh-pages branch at the root (build type "legacy", source gh-pages).
It only CREATES: a repository with no Pages site gets one; one already serving
gh-pages is left alone; any other site is refused, never changed.

--topic REPLACES the whole topic set (GitHub's endpoint does); repeat it for
several, and run edit without it to leave topics alone.
archive, delete, rename, transfer and visibility public|private refuse without
--confirm repeating owner/repo exactly. A secret's value comes only from a file that only its owner may read,
or from stdin; one trailing newline is removed. It is sealed with the
repository's Actions public key (libsodium sealed box) and never printed.
--dry-run sends only reads. The token is read from a file (default
~/.github-token, mode 0600), sent only in the Authorization header.

Exit status: 0 done, 2 refused or failed.`

// newClient is replaced by tests. Redirects are never followed: they would
// carry the token header wherever they point.
var newClient = func() *http.Client {
	return &http.Client{
		Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func main() {
	fleet.WarnIfStale(os.Stderr)
	cli.Run(RootCmd())
}

type opts struct {
	base, tokFile, confirm, org, name, desc, descFile, homepage, branch, valueFile string
	topics                                                                         []string
	dryRun, valueStdin                                                             bool
	descSet, homeSet, topicSet                                                     bool
	pagesMode                                                                      string // "workflow" or "gh-pages"
	branches                                                                       []string
	env                                                                            string
}

// RootCmd builds the command; tests drive it with SetArgs/SetOut/SetErr.
func RootCmd() *cobra.Command {
	var o opts
	cmd := &cobra.Command{
		Use:          "ghrepo <owner/repo> <fork|edit|rename|archive|delete|transfer|sync|secret-set|secret-delete|environment|pages|private-reporting|issues|actions|visibility> [arg]",
		Short:        "Fork, edit, rename, archive, delete, sync, publish or hide a GitHub repository, or set an Actions secret",
		Long:         longHelp,
		Args:         cobra.RangeArgs(2, 3),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			fl := cmd.Flags()
			o.descSet = fl.Changed("description")
			o.homeSet = fl.Changed("homepage")
			o.topicSet = fl.Changed("topic")
			if len(args) > 1 && args[1] != "environment" {
				if len(o.branches) > 1 {
					return errors.New("--branch is repeatable for environment only")
				}
				if len(o.branches) == 1 {
					o.branch = o.branches[0]
				}
			}
			return run(cmd, args, o)
		},
	}
	f := cmd.Flags()
	f.StringVar(&o.base, "base", apiBase, "API base URL (https; the host must be api.github.com or in --allow-host)")
	f.StringArrayVar(&allowHosts, "allow-host", nil, "a GitHub Enterprise Server host the token may be sent to (repeatable)")
	f.StringVar(&o.tokFile, "token-file", "", "file holding the token (default ~/.github-token)")
	f.BoolVar(&o.dryRun, "dry-run", false, "send only reads")
	f.StringVar(&o.confirm, "confirm", "", "owner/repo repeated exactly (archive, delete, rename, transfer, visibility)")
	f.StringVar(&o.org, "org", "", "fork into this organization")
	f.StringVar(&o.name, "name", "", "name of the fork, or the new name after a transfer")
	f.StringVar(&o.desc, "description", "", "new description")
	f.StringVar(&o.descFile, "description-file", "", "file holding the new description")
	f.StringVar(&o.homepage, "homepage", "", "new homepage URL (empty clears it)")
	f.StringArrayVar(&o.topics, "topic", nil, "topic; repeat; REPLACES the whole set")
	f.StringArrayVar(&o.branches, "branch", nil, "branch to sync (default: the default branch); for environment, a deployment branch pattern, repeatable")
	f.StringVar(&o.env, "env", "", "secret-set, secret-delete: act on this environment's secret instead of the repository's")
	f.StringVar(&o.valueFile, "value-file", "", "file (mode 0600) holding the secret value")
	f.BoolVar(&o.valueStdin, "value-stdin", false, "read the secret value from stdin")
	return cmd
}

type repoInfo struct {
	FullName      string   `json:"full_name"`
	HTMLURL       string   `json:"html_url"`
	Archived      bool     `json:"archived"`
	Fork          bool     `json:"fork"`
	DefaultBranch string   `json:"default_branch"`
	Description   string   `json:"description"`
	HasIssues     *bool    `json:"has_issues"`
	Visibility    string   `json:"visibility"`
	Homepage      string   `json:"homepage"`
	Topics        []string `json:"topics"`
	Parent        *struct {
		FullName string `json:"full_name"`
	} `json:"parent"`
}

func (r repoInfo) show() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s  %s\n", r.FullName, r.HTMLURL)
	fmt.Fprintf(&b, "  archived=%t fork=%t default_branch=%s", r.Archived, r.Fork, r.DefaultBranch)
	if r.Parent != nil {
		fmt.Fprintf(&b, " parent=%s", r.Parent.FullName)
	}
	b.WriteByte('\n')
	return b.String()
}

var secretName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func run(cmd *cobra.Command, args []string, o opts) error {
	out := cmd.OutOrStdout()
	owner, repo, err := splitRepo(args[0])
	if err != nil {
		return err
	}
	verb := args[1]
	var arg string
	if len(args) == 3 {
		arg = args[2]
	}
	if err := checkBase(o.base); err != nil {
		return err
	}

	// Everything refusable locally is refused before the token is read.
	var desc string
	switch verb {
	case "fork", "sync", "archive", "delete":
		if arg != "" {
			return fmt.Errorf("%s takes no argument, got %q", verb, arg)
		}
	case "transfer":
		if arg == "" || strings.ContainsAny(arg, "/ \t\r\n") {
			return errors.New("transfer: want one <new-owner> (no slash, no spaces)")
		}
	case "rename":
		if arg == "" || strings.ContainsAny(arg, "/ \t\r\n") {
			return errors.New("rename: want one <new-name> (no slash, no spaces)")
		}
	case "edit":
		if arg != "" {
			return fmt.Errorf("edit takes no argument, got %q", arg)
		}
		if o.descSet && o.descFile != "" {
			return errors.New("--description and --description-file are exclusive")
		}
		if o.descFile != "" {
			if desc, err = readText(o.descFile, maxDesc); err != nil {
				return fmt.Errorf("description file: %w", err)
			}
			desc = strings.TrimRight(desc, "\r\n")
			o.descSet = true
		} else {
			desc = o.desc
		}
		if !o.descSet && !o.homeSet && !o.topicSet {
			return errors.New("edit: nothing to change; give --description, --description-file, --homepage or --topic")
		}
		for _, t := range o.topics {
			if !topicOK(t) {
				return fmt.Errorf("--topic %q: lowercase letters, digits and hyphens, at most 50 characters", t)
			}
		}
	case "secret-set":
		if !secretName.MatchString(arg) || strings.HasPrefix(strings.ToUpper(arg), "GITHUB_") {
			return fmt.Errorf("secret name %q: letters, digits and underscores, not starting with a digit or GITHUB_", arg)
		}
	case "secret-delete":
		if !secretName.MatchString(arg) {
			return fmt.Errorf("secret name %q: letters, digits and underscores, not starting with a digit", arg)
		}
	case "environment":
		if err := checkEnvArgs(arg, o); err != nil {
			return err
		}
	case "pages":
		if arg != "workflow" && arg != "gh-pages" {
			return fmt.Errorf("pages: want \"workflow\" or \"gh-pages\", got %q", arg)
		}
		o.pagesMode = arg
	case "private-reporting", "issues":
		if arg != "enable" && arg != "disable" && arg != "status" {
			return fmt.Errorf("%s: want enable, disable or status, got %q", verb, arg)
		}
	case "actions":
		if arg != "enable" && arg != "status" {
			return fmt.Errorf("actions: want enable or status, got %q", arg)
		}
	case "visibility":
		if arg != "public" && arg != "private" && arg != "status" {
			return fmt.Errorf("visibility: want public, private or status, got %q", arg)
		}
	default:
		return fmt.Errorf("unknown verb %q: want fork, edit, rename, archive, delete, transfer, sync, secret-set, secret-delete, environment, pages, private-reporting, issues, actions or visibility", verb)
	}
	if o.env != "" {
		if verb != "secret-set" && verb != "secret-delete" {
			return errors.New("--env applies to secret-set and secret-delete only")
		}
		if !envNameOK(o.env) {
			return fmt.Errorf("--env %q: letters, digits, dots, hyphens, underscores", o.env)
		}
	}
	if len(o.branches) > 0 && verb != "environment" && verb != "sync" {
		return fmt.Errorf("--branch applies to sync and environment, not %s", verb)
	}
	if o.org != "" && verb != "fork" {
		return errors.New("--org applies to fork only")
	}
	if o.name != "" && verb != "fork" && verb != "transfer" {
		return errors.New("--name applies to fork and transfer only")
	}
	if (verb == "fork" || verb == "transfer") && o.name != "" && strings.ContainsAny(o.name, "/ \t\r\n") {
		return fmt.Errorf("--name %q: no slash, no spaces", o.name)
	}
	if verb == "archive" || verb == "delete" || verb == "rename" || verb == "transfer" || verb == "secret-delete" ||
		verb == "visibility" && arg != "status" {
		if o.confirm != args[0] {
			return fmt.Errorf("%s needs --confirm %s, repeated exactly", verb, args[0])
		}
	} else if o.confirm != "" {
		return fmt.Errorf("--confirm applies to archive, delete, secret-delete, visibility public|private, rename and transfer, not %s", verb)
	}
	var secret []byte
	if verb == "secret-set" {
		if (o.valueFile == "") == !o.valueStdin {
			return errors.New("secret-set: give exactly one of --value-file and --value-stdin")
		}
		if o.valueFile != "" {
			secret, err = readSecretFile(o.valueFile)
		} else {
			secret, err = readSecretReader(cmd.InOrStdin())
		}
		if err != nil {
			return err
		}
	}

	tok, err := readToken(o.tokFile)
	if err != nil {
		return err
	}
	c := newClient()
	r, err := getRepo(c, o.base, tok, owner, repo)
	if err != nil {
		return err
	}
	fmt.Fprint(out, r.show())

	repoURL := fmt.Sprintf("%s/repos/%s/%s", strings.TrimRight(o.base, "/"), owner, repo)
	switch verb {
	case "fork":
		return doFork(out, c, repoURL, tok, o)
	case "edit":
		return doEdit(out, c, repoURL, tok, r, o, desc)
	case "rename":
		return doRename(out, c, repoURL, tok, r, o, arg)
	case "archive":
		if r.Archived {
			return fmt.Errorf("%s is already archived", r.FullName)
		}
		if o.dryRun {
			fmt.Fprintln(out, "would archive it")
			return nil
		}
		got, err := patchRepo(c, repoURL, tok, map[string]any{"archived": true})
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "archived: %t  %s\n", got.Archived, got.FullName)
		return nil
	case "delete":
		return doDelete(out, c, repoURL, tok, r, o)
	case "transfer":
		return doTransfer(out, c, o.base, repoURL, tok, r, o, repo, arg)
	case "sync":
		return doSync(out, c, repoURL, tok, r, o)
	case "secret-delete":
		return doSecretDelete(out, c, repoURL, tok, r, o, arg)
	case "environment":
		return doEnvironment(out, c, repoURL, tok, r, o, arg)
	case "pages":
		return doPages(out, c, repoURL, tok, r, o)
	case "private-reporting":
		return doPrivateReporting(out, c, repoURL, tok, r, o, arg)
	case "issues":
		return doIssues(out, c, repoURL, tok, r, o, arg)
	case "actions":
		return doActions(out, c, repoURL, tok, r, o, arg)
	case "visibility":
		return doVisibility(out, c, repoURL, tok, r, o, arg)
	default:
		return doSecret(out, c, repoURL, tok, r, o, arg, secret)
	}
}

func doFork(out io.Writer, c *http.Client, repoURL, tok string, o opts) error {
	m := map[string]string{}
	if o.org != "" {
		m["organization"] = o.org
	}
	if o.name != "" {
		m["name"] = o.name
	}
	if o.dryRun {
		fmt.Fprintf(out, "would fork it (organization %q, name %q)\n", o.org, o.name)
		return nil
	}
	payload, _ := json.Marshal(m)
	_, b, err := do(c, http.MethodPost, repoURL+"/forks", tok, payload, http.StatusAccepted)
	if err != nil {
		return err
	}
	var got repoInfo
	if err := json.Unmarshal(b, &got); err != nil || got.FullName == "" {
		return errors.New("fork: accepted, but the reply carried no repository, so nothing proves it exists")
	}
	fmt.Fprintf(out, "forked (asynchronous: objects may take a moment): %s  %s\n", got.FullName, got.HTMLURL)
	return nil
}

func doEdit(out io.Writer, c *http.Client, repoURL, tok string, r repoInfo, o opts, desc string) error {
	m := map[string]any{}
	if o.descSet {
		m["description"] = desc
	}
	if o.homeSet {
		m["homepage"] = o.homepage
	}
	if o.dryRun {
		if len(m) > 0 {
			fmt.Fprintf(out, "would set %s\n", describeKeys(m))
		}
		if o.topicSet {
			fmt.Fprintf(out, "would REPLACE topics %v with %v\n", r.Topics, nonNil(o.topics))
		}
		return nil
	}
	if len(m) > 0 {
		got, err := patchRepo(c, repoURL, tok, m)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "description: %q\nhomepage: %q\n", got.Description, got.Homepage)
	}
	if o.topicSet {
		payload, _ := json.Marshal(map[string][]string{"names": nonNil(o.topics)})
		_, b, err := do(c, http.MethodPut, repoURL+"/topics", tok, payload, http.StatusOK)
		if err != nil {
			return err
		}
		var got struct {
			Names []string `json:"names"`
		}
		if err := json.Unmarshal(b, &got); err != nil {
			return fmt.Errorf("topics: %w", err)
		}
		fmt.Fprintf(out, "topics: %v\n", nonNil(got.Names))
	}
	return nil
}

func doRename(out io.Writer, c *http.Client, repoURL, tok string, r repoInfo, o opts, newName string) error {
	if o.dryRun {
		fmt.Fprintf(out, "would rename it to %q\n", newName)
		return nil
	}
	got, err := patchRepo(c, repoURL, tok, map[string]any{"name": newName})
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "renamed: %s  %s\n", got.FullName, got.HTMLURL)
	return nil
}

func doDelete(out io.Writer, c *http.Client, repoURL, tok string, r repoInfo, o opts) error {
	if o.dryRun {
		fmt.Fprintln(out, "would DELETE it, irreversibly")
		return nil
	}
	if _, _, err := do(c, http.MethodDelete, repoURL, tok, nil, http.StatusNoContent); err != nil {
		return err
	}
	// 204 is the API's word; ask again, and say what it answers.
	st, _, err := do(c, http.MethodGet, repoURL, tok, nil, http.StatusNotFound, http.StatusOK, http.StatusMovedPermanently)
	switch {
	case err != nil:
		fmt.Fprintf(out, "deleted (204); could not confirm: %v\n", err)
	case st == http.StatusNotFound:
		fmt.Fprintf(out, "deleted: %s (204, and the repository now answers 404)\n", r.FullName)
	default:
		fmt.Fprintf(out, "deleted (204) but the repository still answers %d: check it\n", st)
	}
	return nil
}

// doTransfer moves the repository to newOwner (optionally renaming it). The
// target must not exist; the API answers 202 and the move is asynchronous, so
// the new address is polled until it answers with the expected full name.
func doTransfer(out io.Writer, c *http.Client, base, repoURL, tok string, r repoInfo, o opts, repo, newOwner string) error {
	name := repo
	if o.name != "" {
		name = o.name
	}
	target := fmt.Sprintf("%s/repos/%s/%s", strings.TrimRight(base, "/"), newOwner, name)
	want := newOwner + "/" + name
	st, _, err := do(c, http.MethodGet, target, tok, nil, http.StatusNotFound, http.StatusOK)
	if err != nil {
		return err
	}
	if st == http.StatusOK {
		return fmt.Errorf("transfer: %s already exists; nothing sent", want)
	}
	if o.dryRun {
		fmt.Fprintf(out, "would transfer %s to %s\n", r.FullName, want)
		return nil
	}
	m := map[string]string{"new_owner": newOwner}
	if o.name != "" {
		m["new_name"] = o.name
	}
	payload, _ := json.Marshal(m)
	if _, _, err := do(c, http.MethodPost, repoURL+"/transfer", tok, payload, http.StatusAccepted); err != nil {
		return err
	}
	fmt.Fprintf(out, "transfer accepted (202, asynchronous); waiting for %s\n", want)
	deadline := time.Now().Add(transferWait)
	for {
		st, b, err := do(c, http.MethodGet, target, tok, nil, http.StatusOK, http.StatusNotFound)
		if err != nil {
			return err
		}
		if st == http.StatusOK {
			var got repoInfo
			if json.Unmarshal(b, &got) == nil && strings.EqualFold(got.FullName, want) {
				fmt.Fprintf(out, "transferred: %s  %s\nGitHub redirects the old URL (%s) to the new one.\n", got.FullName, got.HTMLURL, r.HTMLURL)
				return nil
			}
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("transfer: %s did not answer 200 within %s; the request was accepted, so check %s later (a transfer to a user must be accepted by that user)", want, transferWait, target)
		}
		time.Sleep(transferPollEvery)
	}
}

func doSync(out io.Writer, c *http.Client, repoURL, tok string, r repoInfo, o opts) error {
	if !r.Fork {
		return fmt.Errorf("%s is not a fork: there is no upstream to sync with", r.FullName)
	}
	branch := o.branch
	if branch == "" {
		branch = r.DefaultBranch
	}
	if branch == "" {
		return errors.New("sync: no --branch and the repository reports no default branch")
	}
	if o.dryRun {
		fmt.Fprintf(out, "would sync branch %q with its upstream\n", branch)
		return nil
	}
	payload, _ := json.Marshal(map[string]string{"branch": branch})
	_, b, err := do(c, http.MethodPost, repoURL+"/merge-upstream", tok, payload, http.StatusOK)
	if err != nil {
		return err
	}
	var got struct {
		Message    string `json:"message"`
		MergeType  string `json:"merge_type"`
		BaseBranch string `json:"base_branch"`
	}
	if err := json.Unmarshal(b, &got); err != nil {
		return fmt.Errorf("sync: %w", err)
	}
	fmt.Fprintf(out, "synced: branch=%s merge_type=%s  %s\n", got.BaseBranch, got.MergeType, got.Message)
	return nil
}

func doSecret(out io.Writer, c *http.Client, repoURL, tok string, r repoInfo, o opts, name string, value []byte) error {
	base := secretsBase(repoURL, o.env)
	_, b, err := do(c, http.MethodGet, base+"/public-key", tok, nil, http.StatusOK)
	if err != nil {
		return err
	}
	var pk struct {
		KeyID string `json:"key_id"`
		Key   string `json:"key"`
	}
	if err := json.Unmarshal(b, &pk); err != nil || pk.KeyID == "" || pk.Key == "" {
		return errors.New("public key: the reply carried no key_id and key")
	}
	raw, err := base64.StdEncoding.DecodeString(pk.Key)
	if err != nil || len(raw) != 32 {
		return errors.New("public key: not a base64 32-byte Curve25519 key")
	}
	var pub [32]byte
	copy(pub[:], raw)
	sealed, err := box.SealAnonymous(nil, value, &pub, rand.Reader)
	if err != nil {
		return fmt.Errorf("sealing: %w", err)
	}
	if o.dryRun {
		fmt.Fprintf(out, "would set secret %s (%d bytes sealed with key %s)\n", name, len(value), pk.KeyID)
		return nil
	}
	payload, _ := json.Marshal(map[string]string{
		"encrypted_value": base64.StdEncoding.EncodeToString(sealed),
		"key_id":          pk.KeyID,
	})
	st, _, err := do(c, http.MethodPut, base+"/"+name, tok, payload, http.StatusCreated, http.StatusNoContent)
	if err != nil {
		return err
	}
	verb := "created"
	if st == http.StatusNoContent {
		verb = "updated"
	}
	where := r.FullName
	if o.env != "" {
		where += " environment " + o.env
	}
	fmt.Fprintf(out, "secret %s %s on %s (HTTP %d)\n", name, verb, where, st)
	return nil
}

// pagesBuildType reads the Pages site's build type; "" and found=false when the
// repository has no Pages site (404).
func pagesBuildType(c *http.Client, repoURL, tok string) (buildType string, found bool, err error) {
	st, b, err := do(c, http.MethodGet, repoURL+"/pages", tok, nil, http.StatusOK, http.StatusNotFound)
	if err != nil {
		return "", false, err
	}
	if st == http.StatusNotFound {
		return "", false, nil
	}
	var p struct {
		BuildType string `json:"build_type"`
	}
	if err := json.Unmarshal(b, &p); err != nil || p.BuildType == "" {
		return "", true, errors.New("pages: the reply carried no build_type, so nothing proves what it is")
	}
	return p.BuildType, true, nil
}

// doPages makes the Pages site's build type "workflow": the state is read back
// after the write, and a site that did not take it is an error.
func doPages(out io.Writer, c *http.Client, repoURL, tok string, r repoInfo, o opts) error {
	if o.pagesMode == "gh-pages" {
		return doPagesBranch(out, c, repoURL, tok, r, o)
	}
	before, found, err := pagesBuildType(c, repoURL, tok)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "pages: site=%t build_type=%q\n", found, before)
	if found && before == "workflow" {
		fmt.Fprintln(out, "already publishes what a workflow deploys; nothing to do")
		return nil
	}
	if o.dryRun {
		if found {
			fmt.Fprintln(out, "would change the build type to workflow")
		} else {
			fmt.Fprintln(out, "would create the Pages site with build type workflow")
		}
		return nil
	}
	payload, _ := json.Marshal(map[string]string{"build_type": "workflow"})
	if found {
		_, _, err = do(c, http.MethodPut, repoURL+"/pages", tok, payload, http.StatusNoContent)
	} else {
		_, _, err = do(c, http.MethodPost, repoURL+"/pages", tok, payload, http.StatusCreated)
	}
	if err != nil {
		return err
	}
	after, found, err := pagesBuildType(c, repoURL, tok)
	if err != nil {
		return err
	}
	if !found || after != "workflow" {
		return fmt.Errorf("pages: asked for workflow, the site says site=%t build_type=%q", found, after)
	}
	fmt.Fprintf(out, "pages: build_type=%q on %s\n", after, r.FullName)
	return nil
}

// doPagesBranch creates the Pages site of a documentation repository, served
// from its gh-pages branch. It only creates: a site already serving gh-pages is
// left alone, any other site is refused, and the state is read back after the
// write.
func doPagesBranch(out io.Writer, c *http.Client, repoURL, tok string, r repoInfo, o opts) error {
	read := func() (found bool, bt, branch string, err error) {
		st, b, err := do(c, http.MethodGet, repoURL+"/pages", tok, nil, http.StatusOK, http.StatusNotFound)
		if err != nil {
			return false, "", "", err
		}
		if st == http.StatusNotFound {
			return false, "", "", nil
		}
		var p struct {
			BuildType string `json:"build_type"`
			Source    struct {
				Branch string `json:"branch"`
				Path   string `json:"path"`
			} `json:"source"`
		}
		if err := json.Unmarshal(b, &p); err != nil || p.BuildType == "" {
			return true, "", "", errors.New("pages: the reply carried no build_type, so nothing proves what it is")
		}
		return true, p.BuildType, p.Source.Branch + p.Source.Path, nil
	}
	found, bt, src, err := read()
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "pages: site=%t build_type=%q source=%q\n", found, bt, src)
	if found {
		if bt == "legacy" && src == "gh-pages/" {
			fmt.Fprintln(out, "already serves the gh-pages branch; nothing to do")
			return nil
		}
		return fmt.Errorf("pages: %s already has a Pages site (build_type=%q source=%q); gh-pages only creates one, it never changes an existing site", r.FullName, bt, src)
	}
	if o.dryRun {
		fmt.Fprintln(out, "would create the Pages site served from the gh-pages branch")
		return nil
	}
	payload, _ := json.Marshal(map[string]any{"source": map[string]string{"branch": "gh-pages", "path": "/"}})
	if _, _, err := do(c, http.MethodPost, repoURL+"/pages", tok, payload, http.StatusCreated); err != nil {
		return err
	}
	found, bt, src, err = read()
	if err != nil {
		return err
	}
	if !found || bt != "legacy" || src != "gh-pages/" {
		return fmt.Errorf("pages: asked for gh-pages, the site says site=%t build_type=%q source=%q", found, bt, src)
	}
	fmt.Fprintf(out, "pages: serves gh-pages on %s\n", r.FullName)
	return nil
}

// pvrEnabled reads whether private vulnerability reporting is on.
func pvrEnabled(c *http.Client, repoURL, tok string) (bool, error) {
	_, b, err := do(c, http.MethodGet, repoURL+"/private-vulnerability-reporting", tok, nil, http.StatusOK)
	if err != nil {
		return false, err
	}
	var p struct {
		Enabled *bool `json:"enabled"`
	}
	if err := json.Unmarshal(b, &p); err != nil || p.Enabled == nil {
		return false, errors.New("private-reporting: the reply carried no \"enabled\", so nothing proves the state")
	}
	return *p.Enabled, nil
}

// doPrivateReporting enables, disables or reads private vulnerability
// reporting; the state is read back after a write and must match.
func doPrivateReporting(out io.Writer, c *http.Client, repoURL, tok string, r repoInfo, o opts, action string) error {
	before, err := pvrEnabled(c, repoURL, tok)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "private-reporting: enabled=%t\n", before)
	if action == "status" {
		return nil
	}
	want := action == "enable"
	if before == want {
		fmt.Fprintln(out, "already so; nothing to do")
		return nil
	}
	if o.dryRun {
		fmt.Fprintf(out, "would %s private vulnerability reporting\n", action)
		return nil
	}
	method := http.MethodDelete
	if want {
		method = http.MethodPut
	}
	if _, _, err := do(c, method, repoURL+"/private-vulnerability-reporting", tok, nil, http.StatusNoContent); err != nil {
		return err
	}
	after, err := pvrEnabled(c, repoURL, tok)
	if err != nil {
		return err
	}
	if after != want {
		return fmt.Errorf("private-reporting: asked for enabled=%t, the repository says enabled=%t", want, after)
	}
	fmt.Fprintf(out, "private-reporting: enabled=%t on %s\n", after, r.FullName)
	return nil
}

func patchRepo(c *http.Client, repoURL, tok string, m map[string]any) (repoInfo, error) {
	var got repoInfo
	payload, err := json.Marshal(m)
	if err != nil {
		return got, err
	}
	_, b, err := do(c, http.MethodPatch, repoURL, tok, payload, http.StatusOK)
	if err != nil {
		return got, err
	}
	if err := json.Unmarshal(b, &got); err != nil || got.FullName == "" {
		return got, errors.New("update: accepted, but the reply carried no repository, so nothing proves what the state is")
	}
	return got, nil
}

func getRepo(c *http.Client, base, tok, owner, repo string) (repoInfo, error) {
	var r repoInfo
	url := fmt.Sprintf("%s/repos/%s/%s", strings.TrimRight(base, "/"), owner, repo)
	// A renamed or transferred repository answers 301; it is reported, not
	// followed, so the caller sees the new name before writing anything.
	_, b, err := do(c, http.MethodGet, url, tok, nil, http.StatusOK)
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return r, fmt.Errorf("repository: %w", err)
	}
	if r.FullName == "" {
		return r, errors.New("repository: the reply carried no name")
	}
	return r, nil
}

// splitRepo is the shared checked validator: owner and repo become URL path
// segments, so URL metacharacters must be refused.
var splitRepo = reponame.Split

func topicOK(t string) bool {
	if t == "" || len(t) > 50 || t[0] == '-' {
		return false
	}
	for _, c := range t {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func describeKeys(m map[string]any) string {
	var parts []string
	for _, k := range []string{"description", "homepage"} {
		if v, ok := m[k]; ok {
			parts = append(parts, fmt.Sprintf("%s=%q", k, v))
		}
	}
	return strings.Join(parts, " ")
}

func readText(path string, limit int) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil {
		return "", err
	}
	if len(b) > limit {
		return "", fmt.Errorf("over %d bytes", limit)
	}
	return string(b), nil
}

// readSecretFile insists on a regular file only its owner can read: a secret
// in a world-readable file is already spent.
func readSecretFile(path string) ([]byte, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("value file: %w", err)
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("value file %s: not a regular file", path)
	}
	if st.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("value file %s: mode %04o, want owner-only (0600)", path, st.Mode().Perm())
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("value file: %w", err)
	}
	defer f.Close()
	return readSecretReader(f)
}

func readSecretReader(r io.Reader) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, maxSecret+2))
	if err != nil {
		return nil, fmt.Errorf("value: %w", err)
	}
	b = bytes.TrimSuffix(b, []byte("\n"))
	b = bytes.TrimSuffix(b, []byte("\r"))
	if len(b) > maxSecret {
		return nil, fmt.Errorf("value: over %d bytes, GitHub's limit", maxSecret)
	}
	if len(b) == 0 {
		return nil, errors.New("value: empty")
	}
	return b, nil
}

// readToken is ghtoken.Read: the token from a file only its owner may read.
var readToken = ghtoken.Read

// do sends one request and insists on one of the statuses the caller expects,
// returning the status that came. A failure quotes the API; a redirect names
// where it points, since it is never followed.
func do(c *http.Client, method, url, tok string, payload []byte, want ...int) (int, []byte, error) {
	var rdr io.Reader
	if payload != nil {
		rdr = bytes.NewReader(payload)
	}
	req, err := http.NewRequest(method, url, rdr)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	for _, w := range want {
		if resp.StatusCode == w {
			return resp.StatusCode, b, nil
		}
	}
	msg := firstLine(string(b))
	if loc := resp.Header.Get("Location"); loc != "" && resp.StatusCode >= 300 && resp.StatusCode < 400 {
		msg += " (moved, not followed: " + loc + ")"
	}
	return resp.StatusCode, nil, fmt.Errorf("%s %s: %s: %s", method, url, resp.Status, msg)
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 300 {
		s = s[:300] + "…"
	}
	return strings.TrimSpace(s)
}
