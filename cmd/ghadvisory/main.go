// Command ghadvisory creates, lists and publishes a repository's GitHub
// security advisories (GHSA).
//
// It exists because the fleet rule is that every GitHub write goes through a
// fleet program and none did this one: `gh api repos/O/R/security-advisories`
// was the spelling left, and the body of an advisory is PROSE, which does not
// belong on a command line (see ghissue). Same transport as ghissue: the token
// comes from a 0600 file and travels only in the Authorization header, over
// https, redirects refused.
//
// References (read 2026-11-19):
//
//	https://docs.github.com/en/rest/security-advisories/repository-advisories
//	  POST  /repos/{owner}/{repo}/security-advisories  summary, description,
//	        vulnerabilities[] {package{ecosystem,name}, vulnerable_version_range,
//	        patched_versions, vulnerable_functions} are required; cve_id, cwe_ids,
//	        credits[] {login,type}, severity (critical|high|medium|low) or
//	        cvss_vector_string (not both) are optional; 201 with ghsa_id, html_url, state
//	  PATCH /repos/{owner}/{repo}/security-advisories/{ghsa_id}  "state" is
//	        published|closed|draft; 200
//	  GET   /repos/{owner}/{repo}/security-advisories  200, an array
//	  POST  /repos/{owner}/{repo}/security-advisories/{ghsa_id}/forks  temporary
//	        private fork; 202 (async, up to 5 minutes), a repository object with
//	        full_name and clone_url; 400, 403, 404, 422 (read 2026-12-03)
//	  PATCH vulnerabilities[] {package, vulnerable_version_range, patched_versions,
//	        vulnerable_functions}: the docs say nothing on array replacement, only
//	        "send the whole array" for credits, so the whole array is sent back
//	https://docs.github.com/en/code-security/security-advisories/working-with-repository-security-advisories/collaborating-in-a-temporary-private-fork-to-resolve-a-repository-security-vulnerability
//	https://docs.github.com/en/rest/git/refs  GET /repos/{owner}/{repo}/git/ref/tags/{tag}: 200, or 404 when absent
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/go-fleettools/fleettools/internal/cli"
	"github.com/go-fleettools/fleettools/internal/fleet"
	"github.com/go-fleettools/fleettools/internal/ghtoken"
	"github.com/go-fleettools/fleettools/internal/paritytext"
	"github.com/go-fleettools/fleettools/internal/privgate"
	"github.com/spf13/cobra"
)

const (
	maxBody     = 64 << 10
	maxResponse = 4 << 20
	maxSummary  = 1024
	timeout     = 30 * time.Second
	apiBase     = "https://api.github.com"
)

const longHelp = `Creates, lists and publishes a repository's security advisories.

  ghadvisory <owner/repo> --new --summary S --body-file F --severity low|medium|high|critical
             --cwe CWE-NNN --package go:MODULE --affected "< v0.3.4" --patched v0.3.4
             [--cve-id CVE-...] [--credit login[:type]]...
  ghadvisory <owner/repo> publish GHSA-xxxx-xxxx-xxxx
  ghadvisory <owner/repo> edit GHSA-xxxx-xxxx-xxxx [--body-file F] [--patched V | --clear-patched]
             [--affected RANGE] [--package ecosystem:name] [--dry-run]
  ghadvisory <owner/repo> fork GHSA-xxxx-xxxx-xxxx
  ghadvisory <owner/repo> list [--state draft|published|closed|triage]

edit REPLACES the description of a DRAFT with the file's text (private-path and
bit-parity gates as --new), after printing the advisory and a line diff of old
against new. A published advisory is refused. --patched / --affected /
--clear-patched change the patched version, the affected range, or set the
patched version to null (no fix yet) on a draft: the advisory is READ, only
those fields of the selected vulnerability change, the whole vulnerabilities
array goes back (package, range, functions untouched), and the reply is checked
to report exactly what was sent. With several vulnerabilities, --package
ecosystem:name selects one.

fork creates the advisory's TEMPORARY PRIVATE FORK (POST .../security-advisories/
GHSA/forks; repository admin, org owner, security manager or advisory
collaborator; token scope repo or repository_advisories:write) and prints two
lines on stdout: full_name, then clone_url. GitHub forks asynchronously (202,
up to 5 minutes before it is accessible). Exit 3: advisory or repository absent;
4: not allowed; 2: refused (422) or failed.

--new creates a DRAFT (REST POST /repos/{owner}/{repo}/security-advisories):
nothing is public until publish, which is a separate act, because publishing
cannot be undone — a published advisory is indexed, mirrored and notified.

publish prints the advisory first, refuses unless it is a draft, and refuses
unless every patched version it names is a released TAG of that repository
(read from the API, not from memory): an advisory that says "fixed in v0.3.4"
before v0.3.4 exists sends every reader to a version they cannot install.

Versions are sent to GitHub without a leading "v" (its Go advisories read
"< 0.3.4"); the tag check puts it back. --package is ecosystem:name.
--credit takes login or login:type (default reporter; types are analyst, finder,
reporter, coordinator, remediation_developer, remediation_reviewer,
remediation_verifier, tool, sponsor, other).

The body (the advisory's "description") comes from a FILE only, passes the
private-path gate and the bit-parity gate as ghissue's does (--allow-private-path,
--parity-waiver: a reason, stamped into the published text), and the token is
read only from a file (default ~/.github-token, 0600).

Exit status: 0 done, 2 refused or failed.`

var newClient = func() *http.Client {
	return &http.Client{
		Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

var readToken = ghtoken.Read

func main() {
	fleet.WarnIfStale(os.Stderr)
	cli.Run(RootCmd())
}

type opts struct {
	base, tokFile, bodyFile, summary, severity string
	pkg, affected, patched, cveID, state       string
	cwes, credits                              []string
	doNew, dryRun, clearPatched                bool
	privWaiver, parityWaiver                   string
}

// RootCmd builds the command; tests drive it with SetArgs/SetOut/SetErr.
func RootCmd() *cobra.Command {
	var o opts
	cmd := &cobra.Command{
		Use:          "ghadvisory <owner/repo> --new ... | <owner/repo> publish GHSA | <owner/repo> list",
		Short:        "Create (draft), list and publish a repository's security advisories",
		Long:         longHelp,
		Args:         cobra.RangeArgs(1, 3),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			owner, repo, err := splitRepo(args[0])
			if err != nil {
				return err
			}
			if err := checkBase(o.base); err != nil {
				return err
			}
			if o.doNew {
				if len(args) != 1 {
					return errors.New("--new takes <owner/repo> only: GitHub gives the GHSA id")
				}
				return runNew(cmd, owner, repo, o)
			}
			if len(args) < 2 {
				return errors.New("want <owner/repo> publish GHSA-..., <owner/repo> list, or --new")
			}
			switch args[1] {
			case "publish":
				if len(args) != 3 {
					return errors.New("publish wants a GHSA id: ghadvisory <owner/repo> publish GHSA-xxxx-xxxx-xxxx")
				}
				return runPublish(cmd, owner, repo, args[2], o)
			case "edit":
				if len(args) != 3 {
					return errors.New("edit wants a GHSA id: ghadvisory <owner/repo> edit GHSA-... --body-file F")
				}
				return runEdit(cmd, owner, repo, args[2], o)
			case "fork":
				if len(args) != 3 {
					return errors.New("fork wants a GHSA id: ghadvisory <owner/repo> fork GHSA-xxxx-xxxx-xxxx")
				}
				return runFork(cmd, owner, repo, args[2], o)
			case "list":
				if len(args) != 2 {
					return errors.New("list takes no argument")
				}
				return runList(cmd, owner, repo, o)
			}
			return fmt.Errorf("verb %q: want publish or list (or --new)", args[1])
		},
	}
	f := cmd.Flags()
	f.StringVar(&o.base, "base", apiBase, "API base URL (https; the host must be api.github.com or in --allow-host)")
	f.StringArrayVar(&allowHosts, "allow-host", nil, "a GitHub Enterprise Server host the token may be sent to (repeatable)")
	f.StringVar(&o.tokFile, "token-file", "", "file holding the token (default ~/.github-token)")
	f.BoolVar(&o.doNew, "new", false, "create a DRAFT advisory")
	f.BoolVar(&o.dryRun, "dry-run", false, "print what would be sent and send nothing that writes")
	f.StringVar(&o.summary, "summary", "", "one-line summary (--new)")
	f.StringVar(&o.bodyFile, "body-file", "", "file holding the advisory description (--new)")
	f.StringVar(&o.severity, "severity", "", "low, medium, high or critical (--new)")
	f.StringArrayVar(&o.cwes, "cwe", nil, "CWE-NNN (--new; repeatable)")
	f.StringVar(&o.pkg, "package", "", "ecosystem:name, e.g. go:github.com/go-authn/krb5 (--new)")
	f.StringVar(&o.affected, "affected", "", `affected range, e.g. "< v0.3.4" (--new, edit)`)
	f.StringVar(&o.patched, "patched", "", "first patched version, e.g. v0.3.4 (--new, edit)")
	f.BoolVar(&o.clearPatched, "clear-patched", false, "edit: set patched_versions to null (no fix yet)")
	f.StringVar(&o.cveID, "cve-id", "", "an existing CVE id (--new)")
	f.StringArrayVar(&o.credits, "credit", nil, "login or login:type (--new; repeatable)")
	f.StringVar(&o.state, "state", "", "list: only this state")
	f.StringVar(&o.privWaiver, "allow-private-path", "", "why this text must name a private file system; STAMPED into the text")
	f.StringVar(&o.parityWaiver, "parity-waiver", "", "why this text may defer a performance change because it breaks bit identity (STAMPED)")
	return cmd
}

var (
	cweRe  = regexp.MustCompile(`^CWE-[0-9]{1,5}$`)
	cveRe  = regexp.MustCompile(`^CVE-[0-9]{4}-[0-9]{4,}$`)
	ghsaRe = regexp.MustCompile(`^GHSA(-[23456789cfghjmpqrvwx]{4}){3}$`)
	logRe  = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`)
)

var severities = map[string]bool{"low": true, "medium": true, "high": true, "critical": true}

var creditTypes = map[string]bool{
	"analyst": true, "finder": true, "reporter": true, "coordinator": true,
	"remediation_developer": true, "remediation_reviewer": true,
	"remediation_verifier": true, "tool": true, "sponsor": true, "other": true,
}

var ecosystems = map[string]bool{
	"rubygems": true, "npm": true, "pip": true, "maven": true, "nuget": true,
	"composer": true, "go": true, "rust": true, "erlang": true, "actions": true,
	"pub": true, "other": true, "swift": true,
}

type credit struct {
	Login string `json:"login"`
	Type  string `json:"type"`
}

type vulnPackage struct {
	Ecosystem string `json:"ecosystem"`
	Name      string `json:"name"`
}

type vuln struct {
	Package                vulnPackage `json:"package"`
	VulnerableVersionRange string      `json:"vulnerable_version_range"`
	PatchedVersions        string      `json:"patched_versions"`
}

type request struct {
	Summary         string   `json:"summary"`
	Description     string   `json:"description"`
	CVEID           string   `json:"cve_id,omitempty"`
	CWEIDs          []string `json:"cwe_ids,omitempty"`
	Severity        string   `json:"severity"`
	Vulnerabilities []vuln   `json:"vulnerabilities"`
	Credits         []credit `json:"credits,omitempty"`
}

// build validates every flag locally, so that nothing refusable costs a request.
func build(o opts) (request, error) {
	var r request
	summary := strings.TrimSpace(o.summary)
	switch {
	case summary == "":
		return r, errors.New("--new needs --summary")
	case strings.ContainsAny(summary, "\r\n"):
		return r, errors.New("--summary: one line; the rest belongs in --body-file")
	case len([]rune(summary)) > maxSummary:
		return r, fmt.Errorf("--summary: over %d characters", maxSummary)
	}
	if err := privgate.Title(summary, o.privWaiver); err != nil {
		return r, err
	}
	if err := paritytext.GateTitle(summary, "--parity-waiver"); err != nil {
		return r, err
	}
	if o.bodyFile == "" {
		return r, errors.New("--new needs --body-file: an advisory says what, who is affected and what to do")
	}
	body, err := readBody(o.bodyFile, o.privWaiver, o.parityWaiver)
	if err != nil {
		return r, err
	}
	if !severities[o.severity] {
		return r, fmt.Errorf("--severity %q: want low, medium, high or critical", o.severity)
	}
	for _, c := range o.cwes {
		if !cweRe.MatchString(c) {
			return r, fmt.Errorf("--cwe %q: want CWE-NNN", c)
		}
	}
	if o.cveID != "" && !cveRe.MatchString(o.cveID) {
		return r, fmt.Errorf("--cve-id %q: want CVE-YYYY-NNNN", o.cveID)
	}
	eco, name, ok := strings.Cut(o.pkg, ":")
	if !ok || name == "" || !ecosystems[eco] {
		return r, fmt.Errorf("--package %q: want ecosystem:name, e.g. go:github.com/go-authn/krb5", o.pkg)
	}
	if strings.TrimSpace(o.affected) == "" || strings.TrimSpace(o.patched) == "" {
		return r, errors.New("--new needs --affected and --patched: an advisory with no fixed version tells nobody what to do")
	}
	for _, c := range o.credits {
		login, typ, _ := strings.Cut(c, ":")
		if typ == "" {
			typ = "reporter"
		}
		if !logRe.MatchString(login) || !creditTypes[typ] {
			return r, fmt.Errorf("--credit %q: want login or login:type", c)
		}
		r.Credits = append(r.Credits, credit{Login: login, Type: typ})
	}
	r.Summary, r.Description, r.Severity = summary, body, o.severity
	r.CVEID, r.CWEIDs = o.cveID, o.cwes
	r.Vulnerabilities = []vuln{{
		Package:                vulnPackage{Ecosystem: eco, Name: name},
		VulnerableVersionRange: noV(o.affected),
		PatchedVersions:        noV(o.patched),
	}}
	return r, nil
}

var vBeforeDigit = regexp.MustCompile(`\bv([0-9])`)

// noV drops the "v" before a version number: GitHub writes Go ranges without it.
func noV(s string) string { return vBeforeDigit.ReplaceAllString(strings.TrimSpace(s), "$1") }

func runNew(cmd *cobra.Command, owner, repo string, o opts) error {
	out := cmd.OutOrStdout()
	req, err := build(o)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return err
	}
	if o.dryRun {
		fmt.Fprintf(out, "-- new DRAFT advisory on %s/%s, NOT sent --\n%s\n", owner, repo, payload)
		return nil
	}
	tok, err := readToken(o.tokFile)
	if err != nil {
		return err
	}
	c := newClient()
	b, _, err := do(c, http.MethodPost, advURL(o.base, owner, repo, ""), tok, payload, 201)
	if err != nil {
		return err
	}
	var a advisory
	if err := json.Unmarshal(b, &a); err != nil {
		return fmt.Errorf("new advisory: %w", err)
	}
	if a.GHSAID == "" || a.HTMLURL == "" {
		return errors.New("new advisory: accepted with no id or URL, so nothing proves it landed")
	}
	fmt.Fprintf(out, "created: %s [%s] %s\n", a.GHSAID, a.State, a.HTMLURL)
	if a.State != "draft" {
		return fmt.Errorf("the API reports state %q, not draft", a.State)
	}
	return nil
}

type advisory struct {
	GHSAID          string `json:"ghsa_id"`
	HTMLURL         string `json:"html_url"`
	State           string `json:"state"`
	Summary         string `json:"summary"`
	Description     string `json:"description"`
	Severity        string `json:"severity"`
	CVEID           string `json:"cve_id"`
	Vulnerabilities []struct {
		Package struct {
			Ecosystem string `json:"ecosystem"`
			Name      string `json:"name"`
		} `json:"package"`
		VulnerableVersionRange string `json:"vulnerable_version_range"`
		PatchedVersions        string `json:"patched_versions"`
	} `json:"vulnerabilities"`
}

func (a advisory) show(w io.Writer) {
	fmt.Fprintf(w, "%s [%s] %s severity=%s %s\n  %s\n", a.GHSAID, a.State, a.Summary, a.Severity, a.CVEID, a.HTMLURL)
	for _, v := range a.Vulnerabilities {
		fmt.Fprintf(w, "  %s:%s affected %q patched %q\n", v.Package.Ecosystem, v.Package.Name, v.VulnerableVersionRange, v.PatchedVersions)
	}
}

func runList(cmd *cobra.Command, owner, repo string, o opts) error {
	out := cmd.OutOrStdout()
	q := ""
	if o.state != "" {
		switch o.state {
		case "draft", "published", "closed", "triage":
		default:
			return fmt.Errorf("--state %q: want draft, published, closed or triage", o.state)
		}
		q = "?state=" + o.state
	}
	tok, err := readToken(o.tokFile)
	if err != nil {
		return err
	}
	b, _, err := do(newClient(), http.MethodGet, advURL(o.base, owner, repo, "")+q, tok, nil, 200)
	if err != nil {
		return err
	}
	var as []advisory
	if err := json.Unmarshal(b, &as); err != nil {
		return fmt.Errorf("advisories: %w", err)
	}
	if len(as) == 0 {
		fmt.Fprintf(out, "%s/%s: no advisories\n", owner, repo)
	}
	for _, a := range as {
		a.show(out)
	}
	return nil
}

// runEdit replaces the description of a DRAFT advisory. A published advisory is
// refused: it is public, mirrored and notified, and an edit there is a
// correction of something already read.
func runEdit(cmd *cobra.Command, owner, repo, id string, o opts) error {
	out := cmd.OutOrStdout()
	if !validGHSA(id) {
		return fmt.Errorf("%q: want GHSA-xxxx-xxxx-xxxx", id)
	}
	versions := strings.TrimSpace(o.patched) != "" || strings.TrimSpace(o.affected) != "" || o.clearPatched
	if o.clearPatched && strings.TrimSpace(o.patched) != "" {
		return errors.New("--patched and --clear-patched are exclusive")
	}
	if o.bodyFile == "" && !versions {
		return errors.New("edit needs --body-file (the NEW description) and/or --patched, --affected or --clear-patched")
	}
	var body string
	if o.bodyFile != "" {
		var err error
		if body, err = readBody(o.bodyFile, o.privWaiver, o.parityWaiver); err != nil {
			return err
		}
	}
	tok, err := readToken(o.tokFile)
	if err != nil {
		return err
	}
	c := newClient()
	b, _, err := do(c, http.MethodGet, advURL(o.base, owner, repo, id), tok, nil, 200)
	if err != nil {
		return err
	}
	var a advisory
	if err := json.Unmarshal(b, &a); err != nil {
		return fmt.Errorf("advisory: %w", err)
	}
	if a.GHSAID != id {
		return fmt.Errorf("advisory: asked for %s, the reply is %q", id, a.GHSAID)
	}
	a.show(out)
	if a.State != "draft" {
		return fmt.Errorf("refused: %s is %s; only a draft is edited", id, a.State)
	}
	req := map[string]any{}
	idx := 0
	if o.bodyFile != "" {
		fmt.Fprintf(out, "\n-- description diff (- old, + new) --\n%s", lineDiff(a.Description, body))
		req["description"] = body
	}
	if versions {
		var raw struct {
			Vulnerabilities json.RawMessage `json:"vulnerabilities"`
		}
		_ = json.Unmarshal(b, &raw) // the same bytes parsed as an advisory above; a RawMessage cannot fail on them
		vs, i, err := versionsPayload(raw.Vulnerabilities, o)
		if err != nil {
			return err
		}
		idx = i
		req["vulnerabilities"] = vs
		fmt.Fprintf(out, "\n-- versions of %s: patched %q -> %q, affected %q -> %q --\n", vs[idx].pkgKey(),
			a.Vulnerabilities[idx].PatchedVersions, vs[idx].str("patched_versions"),
			a.Vulnerabilities[idx].VulnerableVersionRange, vs[idx].str("vulnerable_version_range"))
	}
	if o.dryRun {
		fmt.Fprintln(out, "NOT sent (--dry-run)")
		return nil
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return err
	}
	b, _, err = do(c, http.MethodPatch, advURL(o.base, owner, repo, id), tok, payload, 200)
	if err != nil {
		return err
	}
	var got advisory
	if err := json.Unmarshal(b, &got); err != nil {
		return fmt.Errorf("edit: %w", err)
	}
	if o.bodyFile != "" && strings.TrimSpace(got.Description) != strings.TrimSpace(body) {
		return errors.New("edit: accepted, but the description the API reports is not the one sent")
	}
	if versions {
		sent := req["vulnerabilities"].([]patchVuln)[idx]
		if len(got.Vulnerabilities) != len(a.Vulnerabilities) || idx >= len(got.Vulnerabilities) {
			return errors.New("edit: accepted, but the API reports a different number of vulnerabilities than before")
		}
		g := got.Vulnerabilities[idx]
		if g.PatchedVersions != sent.str("patched_versions") || g.VulnerableVersionRange != sent.str("vulnerable_version_range") {
			return fmt.Errorf("edit: accepted, but the API reports patched %q affected %q, not the %q and %q sent",
				g.PatchedVersions, g.VulnerableVersionRange, sent.str("patched_versions"), sent.str("vulnerable_version_range"))
		}
		for i, v := range got.Vulnerabilities {
			if i != idx && v != a.Vulnerabilities[i] {
				return fmt.Errorf("edit: accepted, but vulnerability %d, which was not edited, changed", i)
			}
		}
	}
	fmt.Fprintf(out, "edited: %s [%s]\n", got.GHSAID, got.State)
	if got.State != "draft" {
		return fmt.Errorf("the API reports state %q after the edit, not draft", got.State)
	}
	return nil
}

// validGHSA reports whether s has the shape of a GHSA id. The check runs before
// any request, and before the token file is read.
func validGHSA(s string) bool { return ghsaRe.MatchString(s) }

// runFork asks GitHub for the advisory's temporary private fork and prints its
// full_name and clone_url, one per line on stdout, nothing else there: a script
// reads the two lines. Notes go to stderr.
//
// The endpoint answers 202 and forks asynchronously ("may take up to 5
// minutes"); the docs do not say what a second call returns, so 200 is accepted
// too, and the answer is trusted only if it names the fork and its clone URL.
func runFork(cmd *cobra.Command, owner, repo, id string, o opts) error {
	if !validGHSA(id) {
		return fmt.Errorf("%q: want GHSA-xxxx-xxxx-xxxx", id)
	}
	tok, err := readToken(o.tokFile)
	if err != nil {
		return err
	}
	u := advURL(o.base, owner, repo, id) + "/forks"
	b, code, err := do(newClient(), http.MethodPost, u, tok, nil, 200, 202)
	if err != nil {
		return forkError(owner, repo, id, code, err)
	}
	var f struct {
		FullName string `json:"full_name"`
		CloneURL string `json:"clone_url"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		return fmt.Errorf("fork: %w", err)
	}
	if f.FullName == "" || f.CloneURL == "" {
		return errors.New("fork: accepted with no full_name or clone_url, so nothing proves the fork exists")
	}
	if code == 202 {
		fmt.Fprintln(cmd.ErrOrStderr(), "note: GitHub forks asynchronously; the fork may take up to 5 minutes to become accessible")
	}
	out := cmd.OutOrStdout()
	fmt.Fprintln(out, f.FullName)
	fmt.Fprintln(out, f.CloneURL)
	return nil
}

// forkError maps a refused fork to the fleet's statuses: 3 absent, 4 not
// allowed (the permission is named), 2 anything else.
func forkError(owner, repo, id string, code int, err error) error {
	switch code {
	case 404:
		return &cli.Exit{Code: 3, Err: fmt.Errorf("404: advisory %s or repository %s/%s absent (or hidden from this token): %w", id, owner, repo, err)}
	case 401, 403:
		return &cli.Exit{Code: 4, Err: fmt.Errorf("%d: not allowed to fork %s: needs repository admin, organization owner, security manager or advisory collaborator, and a token with the repo or repository_advisories:write scope: %w", code, id, err)}
	case 422:
		return &cli.Exit{Code: 2, Err: fmt.Errorf("422: GitHub refused the fork of %s (validation failed, or the endpoint was called too often; wait and retry): %w", id, err)}
	}
	return err
}

// patchVuln is one vulnerabilities[] entry as the API reports it, kept raw so
// that a PATCH sends back every field it did not change (package, range,
// vulnerable_functions) exactly as read.
type patchVuln map[string]json.RawMessage

func (v patchVuln) pkgKey() string {
	var p vulnPackage
	_ = json.Unmarshal(v["package"], &p)
	return p.Ecosystem + ":" + p.Name
}

func (v patchVuln) str(k string) string {
	var s *string
	_ = json.Unmarshal(v[k], &s)
	if s == nil {
		return ""
	}
	return *s
}

// versionsPayload reads the advisory's vulnerabilities from the raw reply and
// returns the whole array with only patched_versions and/or the range changed
// on the selected entry (nil patched string with clear = JSON null).
func versionsPayload(raw json.RawMessage, o opts) ([]patchVuln, int, error) {
	var vs []patchVuln
	if err := json.Unmarshal(raw, &vs); err != nil {
		return nil, 0, fmt.Errorf("vulnerabilities: %w", err)
	}
	if len(vs) == 0 {
		return nil, 0, errors.New("refused: the advisory names no vulnerability to change")
	}
	for _, v := range vs {
		for k := range v { // only the documented, writable fields go back
			switch k {
			case "package", "vulnerable_version_range", "patched_versions", "vulnerable_functions":
			default:
				delete(v, k)
			}
		}
	}
	idx := -1
	for i, v := range vs {
		if o.pkg == "" || v.pkgKey() == o.pkg {
			if idx >= 0 {
				return nil, 0, errors.New("refused: the advisory names several vulnerabilities; select one with --package ecosystem:name")
			}
			idx = i
		}
	}
	if idx < 0 {
		return nil, 0, fmt.Errorf("refused: no vulnerability for --package %q", o.pkg)
	}
	if o.clearPatched {
		vs[idx]["patched_versions"] = json.RawMessage("null")
	} else if strings.TrimSpace(o.patched) != "" {
		b, _ := json.Marshal(noV(o.patched))
		vs[idx]["patched_versions"] = b
	}
	if strings.TrimSpace(o.affected) != "" {
		b, _ := json.Marshal(noV(o.affected))
		vs[idx]["vulnerable_version_range"] = b
	}
	return vs, idx, nil
}

// lineDiff is a line diff by longest common subsequence: "- " for a line only
// in old, "+ " for one only in new, "  " for a shared one.
func lineDiff(oldS, newS string) string {
	a := strings.Split(strings.TrimRight(oldS, "\n"), "\n")
	b := strings.Split(strings.TrimRight(newS, "\n"), "\n")
	l := make([][]int, len(a)+1)
	for i := range l {
		l[i] = make([]int, len(b)+1)
	}
	for i := len(a) - 1; i >= 0; i-- {
		for j := len(b) - 1; j >= 0; j-- {
			if a[i] == b[j] {
				l[i][j] = l[i+1][j+1] + 1
			} else {
				l[i][j] = max(l[i+1][j], l[i][j+1])
			}
		}
	}
	var sb strings.Builder
	i, j := 0, 0
	for i < len(a) || j < len(b) {
		switch {
		case i < len(a) && j < len(b) && a[i] == b[j]:
			sb.WriteString("  " + a[i] + "\n")
			i++
			j++
		case j < len(b) && (i == len(a) || l[i][j+1] > l[i+1][j]):
			sb.WriteString("+ " + b[j] + "\n")
			j++
		default:
			sb.WriteString("- " + a[i] + "\n")
			i++
		}
	}
	return sb.String()
}

func runPublish(cmd *cobra.Command, owner, repo, id string, o opts) error {
	out := cmd.OutOrStdout()
	if !ghsaRe.MatchString(id) {
		return fmt.Errorf("%q: want GHSA-xxxx-xxxx-xxxx", id)
	}
	tok, err := readToken(o.tokFile)
	if err != nil {
		return err
	}
	c := newClient()
	b, _, err := do(c, http.MethodGet, advURL(o.base, owner, repo, id), tok, nil, 200)
	if err != nil {
		return err
	}
	var a advisory
	if err := json.Unmarshal(b, &a); err != nil {
		return fmt.Errorf("advisory: %w", err)
	}
	if a.GHSAID != id {
		return fmt.Errorf("advisory: asked for %s, the reply is %q", id, a.GHSAID)
	}
	a.show(out)
	if a.State != "draft" && a.State != "triage" {
		return fmt.Errorf("%s is %s: only a draft or triage advisory is published", id, a.State)
	}
	if len(a.Vulnerabilities) == 0 {
		return errors.New("refused: the advisory names no vulnerability, so no patched version can be checked")
	}
	for _, v := range a.Vulnerabilities {
		pv := strings.TrimSpace(v.PatchedVersions)
		if pv == "" {
			return fmt.Errorf("refused: %s has no patched version", v.Package.Name)
		}
		for _, p := range strings.Split(pv, ",") {
			tag, err := releasedTag(c, o.base, tok, owner, repo, strings.TrimSpace(p))
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "  patched %s is the released tag %s of %s/%s\n", p, tag, owner, repo)
		}
	}
	if o.dryRun {
		fmt.Fprintln(out, "would publish it (--dry-run)")
		return nil
	}
	payload := []byte(`{"state":"published"}`)
	b, _, err = do(c, http.MethodPatch, advURL(o.base, owner, repo, id), tok, payload, 200)
	if err != nil {
		return err
	}
	var got advisory
	if err := json.Unmarshal(b, &got); err != nil {
		return fmt.Errorf("publish: %w", err)
	}
	fmt.Fprintf(out, "state: %s\n", got.State)
	if got.State != "published" {
		return fmt.Errorf("the API reports state %q after the PATCH, not published", got.State)
	}
	return nil
}

// releasedTag looks for the tag a patched version names, with and without the
// "v" Go tags carry, and refuses when neither exists.
func releasedTag(c *http.Client, base, tok, owner, repo, ver string) (string, error) {
	ver = strings.TrimLeft(strings.TrimSpace(ver), "=> ")
	if ver == "" {
		return "", errors.New("refused: an empty patched version")
	}
	cands := []string{ver}
	if strings.HasPrefix(ver, "v") {
		cands = append(cands, strings.TrimPrefix(ver, "v"))
	} else {
		cands = []string{"v" + ver, ver}
	}
	for _, t := range cands {
		u := fmt.Sprintf("%s/repos/%s/%s/git/ref/tags/%s", strings.TrimRight(base, "/"), owner, repo, url.PathEscape(t))
		_, code, err := do(c, http.MethodGet, u, tok, nil, 200, 404)
		if err != nil {
			return "", err
		}
		if code == 200 {
			return t, nil
		}
	}
	return "", fmt.Errorf("refused: patched version %q is not a released tag of %s/%s (tried %s); publish after the release", ver, owner, repo, strings.Join(cands, ", "))
}

func advURL(base, owner, repo, id string) string {
	u := fmt.Sprintf("%s/repos/%s/%s/security-advisories", strings.TrimRight(base, "/"), owner, repo)
	if id != "" {
		u += "/" + id
	}
	return u
}

func splitRepo(s string) (owner, repo string, err error) {
	owner, repo, ok := strings.Cut(strings.TrimSpace(s), "/")
	if !ok || owner == "" || repo == "" || strings.Contains(repo, "/") {
		return "", "", fmt.Errorf("repository %q: want owner/repo", s)
	}
	return owner, repo, nil
}

// readBody reads the description, refusing an empty one, a private path and a
// bit-parity deferral, through the same gates ghissue applies.
func readBody(path, priv, parity string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("body file: %w", err)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxBody+1))
	if err != nil {
		return "", fmt.Errorf("body file: %w", err)
	}
	if len(b) > maxBody {
		return "", fmt.Errorf("body file: over %d bytes", maxBody)
	}
	if strings.TrimSpace(string(b)) == "" {
		return "", errors.New("body file: empty")
	}
	s, err := privgate.Body(string(b), priv)
	if err != nil {
		return "", err
	}
	return paritytext.Gate(s, parity, "--parity-waiver")
}

// do sends one request and insists on one of the statuses the caller expects.
func do(c *http.Client, method, u, tok string, payload []byte, want ...int) ([]byte, int, error) {
	var rdr io.Reader
	if payload != nil {
		rdr = bytes.NewReader(payload)
	}
	req, err := http.NewRequest(method, u, rdr)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		return nil, 0, err
	}
	for _, w := range want {
		if resp.StatusCode == w {
			return b, w, nil
		}
	}
	return nil, resp.StatusCode, fmt.Errorf("%s %s: %s: %s", method, u, resp.Status, firstLine(string(b)))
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
