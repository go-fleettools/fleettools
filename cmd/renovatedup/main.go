// renovatedup finds repositories that apply their organisation's Renovate
// preset twice.
//
//	renovatedup                      # every organisation the account belongs to
//	renovatedup --orgs go-crdt,go-tex
//
// The defect (go-crdt/.github#45, measured with a debug run): an organisation's
// self-hosted config.js sets inheritConfig, inheritConfigRepoName and
// inheritConfigFileName, and Renovate then merges that inherited file into EVERY
// repository -- and also reads the repository's own renovate.json. A repository
// whose renovate.json says `extends: ["github>ORG/.github"]` therefore applies
// the same default.json a second time, and every customManager is registered
// twice (the dashboard showed `regex (4)` where it should say `(2)`).
//
// Cost: ONE GraphQL query per organisation page of 100 repositories, with each
// repository's candidate config files as `object(expression: "HEAD:<path>")`
// aliases and the .github repository's config.js beside them. GraphQL has its
// own budget, separate from the REST one other sessions exhaust. The query goes
// out with the fleet's token FILE (internal/ghclient), never through `gh`.
//
// Exit status: 0 no duplicate and everything read, 1 at least one duplicate,
// 2 something could not be read -- an organisation's query failed, a config is
// not strict JSON, no organisation at all. An unread is not a clean answer, so
// 2 outranks 1.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"

	"github.com/go-fleettools/fleettools/internal/cli"
	"github.com/go-fleettools/fleettools/internal/fleet"
	"github.com/go-fleettools/fleettools/internal/ghclient"
	"github.com/go-fleettools/fleettools/internal/ghtoken"
	"github.com/go-fleettools/fleettools/internal/renovatecfg"
	"github.com/spf13/cobra"
)

const longHelp = `Finds repositories that apply their organisation's Renovate preset twice.

When <org>/.github/config.js sets inheritConfig: true, Renovate merges the
inherited file (inheritConfigRepoName / inheritConfigFileName, default
{{parentOrg}}/renovate-config and org-inherited-config.json) into every
repository AND reads the repository's own config. An extends entry that names
the inherited file therefore applies it twice and registers every customManager
twice. Only an entry that IS the inherited repo and file is flagged:
github>ORG/.github or local>ORG/.github, optionally with :default, :default.json
or #ref; the organisation is compared case-insensitively.

Per hit: STUB (the file holds only that extends, and maybe $schema: the whole
file is removable) or MIXED (other keys or presets too: remove only the entry).
Archived repositories and forks are skipped.

Renovate's config files are read in its order on GitHub (renovate.json,
renovate.jsonc, renovate.json5, .github/renovate.json{,c,5}, .renovaterc,
.renovaterc.json{,c,5}; the .gitlab/ files are not read on GitHub); the first
one present is the one judged. The "renovate" key of package.json is NOT read. Files are parsed as
strict JSON: JSON5 features make a file UNREAD, with the reason.

Cost: one GraphQL query per 100 repositories of each organisation; no REST.
When GitHub answers HTTP 502 or 504 (its GraphQL time limit), the same page is
asked again with half as many repositories, down to one, and each halving is
printed; the smaller size is kept for the rest of that organisation.

Exit status: 0 no duplicate and everything read, 1 a duplicate found, 2 something
could not be read (a failed query, an unparsable config, no organisation) --
2 outranks 1, an unread is not a clean answer.`

func main() {
	fleet.WarnIfStale(os.Stderr)
	cli.Run(RootCmd())
}

type options struct {
	orgs string
}

// RootCmd builds the command. Tests drive it with SetArgs/SetOut/SetErr.
func RootCmd() *cobra.Command { return rootWith(fetchGraphQL, fleet.Orgs) }

func rootWith(fetch fetchFunc, orgs func() ([]string, error)) *cobra.Command {
	var o options
	c := cli.New("renovatedup [--orgs ORG[,ORG...]]",
		"Find repositories applying their organisation's Renovate preset twice", longHelp)
	c.Flags().StringVar(&o.orgs, "orgs", "", "comma-separated organisations (default: every one the account belongs to)")
	c.RunE = func(cmd *cobra.Command, args []string) error {
		if len(args) > 0 {
			return cli.Unanswerable("usage: renovatedup [--orgs ORG[,ORG...]]")
		}
		list, err := orgList(o.orgs, orgs)
		if err != nil {
			return cli.Unanswerable("listing organisations: %v", err)
		}
		return cli.FromStatus(run(list, cli.Out(cmd), cli.Err(cmd), fetch))
	}
	return c
}

func orgList(flagValue string, all func() ([]string, error)) ([]string, error) {
	if flagValue == "" {
		return all()
	}
	var out []string
	for _, s := range strings.Split(flagValue, ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out, nil
}

// The scan lives in internal/renovatecfg, shared with renovatededup; these are
// its names as this command has always spelled them.
type (
	fetchFunc = renovatecfg.FetchFunc
	Inherited = renovatecfg.Inherited
	Kind      = renovatecfg.Kind
)

const (
	None  = renovatecfg.None
	Stub  = renovatecfg.Stub
	Mixed = renovatecfg.Mixed
)

var (
	candidates     = renovatecfg.Candidates
	Classify       = renovatecfg.Classify
	ParseOrgConfig = renovatecfg.ParseOrgConfig
	gatewayGaveUp  = renovatecfg.GatewayGaveUp
	fetchShrinking = renovatecfg.FetchShrinking
	decodePage     = renovatecfg.DecodePage
)

func buildQuery() string { return renovatecfg.BuildQuery(false) }

// graphQL is the transport seam; a test replaces it. The default sends the
// query with the token file, through one client for the whole run so that its
// budget guard sees every call.
var graphQL = func(query string, vars map[string]any) ([]byte, error) {
	c, err := defaultClient()
	if err != nil {
		return nil, err
	}
	return c.GraphQL(query, vars)
}

// readToken is the seam a test replaces: the real one reads the token file.
var readToken = ghtoken.Read

// defaultClient builds the one client of the run, once; a test replaces it.
var defaultClient = sync.OnceValues(newClient)

func newClient() (*ghclient.Client, error) {
	tok, err := readToken("")
	if err != nil {
		return nil, err
	}
	return ghclient.New(tok, fleet.DefaultReserve), nil
}

func fetchGraphQL(org, cursor string, first int) ([]byte, error) {
	// first is an Int!: it must travel as a JSON number, not a string.
	vars := map[string]any{"org": org, "first": first}
	if cursor != "" {
		vars["cursor"] = cursor
	}
	return graphQL(buildQuery(), vars)
}

type tally struct {
	orgsRead, orgsUnread, orgsInherit int
	repos, stub, mixed, unread        int
	noWorkflow                        int // STUB or MIXED with no workflow file: harmless, not counted above
}

func run(orgs []string, stdout, stderr io.Writer, fetch fetchFunc) int {
	if len(orgs) == 0 {
		fmt.Fprintln(stderr, "renovatedup: no organisation to look at")
		return 2
	}
	var t tally
	for _, org := range orgs {
		if err := scanOrg(org, stdout, &t, fetch); err != nil {
			t.orgsUnread++
			fmt.Fprintf(stderr, "renovatedup: %s: %v\n", org, err)
			fmt.Fprintf(stdout, "%s  UNREAD  %v\n", org, err)
			continue
		}
		t.orgsRead++
	}
	fmt.Fprintf(stdout, "\n%d org(s) read, %d unread, %d with inheritConfig, %d repo(s) read, %d STUB, %d MIXED, %d UNREAD, %d more STUB or MIXED with no workflow (harmless)\n",
		t.orgsRead, t.orgsUnread, t.orgsInherit, t.repos, t.stub, t.mixed, t.unread, t.noWorkflow)
	switch {
	case t.orgsUnread > 0 || t.unread > 0:
		return 2
	case t.stub+t.mixed > 0:
		return 1
	}
	return 0
}

// scanOrg reads one organisation. Counters of repositories are only added to
// the tally for an organisation that was read to the end: a half-read one is
// reported as unread, not as a smaller clean one.
func scanOrg(org string, stdout io.Writer, t *tally, fetch fetchFunc) error {
	var (
		local  tally
		lines  []string
		cursor string
		inh    Inherited
		on     bool
		size   = renovatecfg.PageSize
	)
	for first := true; ; first = false {
		raw, err := fetchShrinking(fetch, org, cursor, &size, stdout)
		if err != nil {
			return err
		}
		p, err := decodePage(raw)
		if err != nil {
			return err
		}
		o := p.Data.Organization
		if first {
			if p.NoGithub {
				fmt.Fprintf(stdout, "%s  no .github repository (nothing inherited, nothing to duplicate)\n", org)
				return nil
			}
			text := ""
			if o.Cfg != nil && o.Cfg.Object != nil && o.Cfg.Object.Text != nil {
				if o.Cfg.Object.IsTruncated {
					return errors.New(".github/config.js is truncated")
				}
				text = *o.Cfg.Object.Text
			}
			if on, inh, err = ParseOrgConfig(text, org); err != nil {
				return fmt.Errorf(".github/config.js: %w", err)
			}
			if !on {
				fmt.Fprintf(stdout, "%s  inheritConfig off (nothing inherited, nothing to duplicate)\n", org)
				return nil
			}
			local.orgsInherit++
			fmt.Fprintf(stdout, "%s  inheritConfig on, inherited preset %s %s\n", org, inh.Repo, inh.File)
		}
		for _, n := range o.Repositories.Nodes {
			scanRepo(org, n, inh, &local, &lines)
		}
		if !o.Repositories.PageInfo.HasNextPage {
			break
		}
		if o.Repositories.PageInfo.EndCursor == "" {
			return errors.New("GraphQL says another page exists but gave no cursor")
		}
		cursor = o.Repositories.PageInfo.EndCursor
	}
	for _, l := range lines {
		fmt.Fprintln(stdout, l)
	}
	t.orgsInherit += local.orgsInherit
	t.repos += local.repos
	t.stub += local.stub
	t.mixed += local.mixed
	t.noWorkflow += local.noWorkflow
	t.unread += local.unread
	return nil
}

// tag is the label of a finding. A repository with no workflow file keeps it
// but says so: the duplicate costs nothing there (no customManager has a file
// to match) and renovatededup skips it, so it is not actionable.
func tag(kind string, r renovatecfg.Repo) string {
	if r.NoWorkflow {
		return kind + " (no workflow)"
	}
	return kind
}

func scanRepo(org string, n map[string]json.RawMessage, in Inherited, t *tally, lines *[]string) {
	r := renovatecfg.ParseRepo(n, in)
	if r.Archived || r.Fork {
		return
	}
	full := org + "/" + r.Name
	switch {
	case r.Path == "":
		t.repos++ // no Renovate config file of its own: read, and clean
	case r.Truncated:
		t.unread++
		*lines = append(*lines, fmt.Sprintf("%s  UNREAD  %s: truncated or binary", full, r.Path))
	case r.Err != nil:
		t.unread++
		*lines = append(*lines, fmt.Sprintf("%s  UNREAD  %s: %v", full, r.Path, r.Err))
	default:
		t.repos++
		switch r.Kind {
		case Stub:
			if r.NoWorkflow {
				t.noWorkflow++
			} else {
				t.stub++
			}
			*lines = append(*lines, fmt.Sprintf("%s  %s  %s: extends %q duplicates the inherited %s -- remove the entry, keep the file (requireConfig)", full, tag("STUB", r), r.Path, r.Entry, in.File))
		case Mixed:
			if r.NoWorkflow {
				t.noWorkflow++
			} else {
				t.mixed++
			}
			*lines = append(*lines, fmt.Sprintf("%s  %s  %s: extends %q duplicates the inherited %s -- remove that entry only (by hand if a preset precedes it: precedence)", full, tag("MIXED", r), r.Path, r.Entry, in.File))
		}
	}
}
