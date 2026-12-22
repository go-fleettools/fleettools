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
	"github.com/go-fleettools/fleettools/internal/reponame"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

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
  ghadvisory <owner/repo> publish GHSA-xxxx-xxxx-xxxx --fix-commit <40 hex>
  ghadvisory <owner/repo> edit GHSA-xxxx-xxxx-xxxx [--body-file F]
             [--severity S | --cvss-vector CVSS:3.1/...] [--patched MODULE=VERSIONS]...
             [--vulnerable-range MODULE=RANGE]... [--add-package] [--dry-run]
  ghadvisory <owner/repo> fork GHSA-xxxx-xxxx-xxxx
  ghadvisory <owner/repo> request-cve GHSA-<id> [--dry-run]
  ghadvisory <owner/repo> list [--state draft|published|closed|triage]

request-cve asks GitHub (a CVE Numbering Authority) to reserve a CVE id for an
advisory (POST .../security-advisories/GHSA/cve, no body; 202). It reads the
repository and the advisory first, prints the advisory, and refuses, sending
nothing, when the repository is not public, when the advisory already has a CVE
id, when it is not a DRAFT (the documented request belongs to the draft
workflow) or names no affected version. --dry-run stops there. After the 202 the
advisory is READ AGAIN and only what it shows is reported: 202 means the request
was accepted, not that a CVE exists (GitHub usually reviews it within 72 hours;
it cannot assign one when another CNA covers the project). Needs repository
admin, security manager, or a role with publish plus view/manage advisories;
token scope repo or repository_advisories:write. Exit 3: advisory or repository
absent; 4: not allowed (401/403); 2: refused (including 422, 400, an answer
other than 202) or failed; 0: accepted, whatever the read-back shows.

edit REPLACES the description of a DRAFT with the file's text (private-path and
bit-parity gates as --new), after printing the advisory and a line diff of old
against new. A published advisory is refused. The advisory is READ and only the
named fields change: --severity, or --cvss-vector (a CVSS:3.1 or CVSS:4.0 base
vector, syntax checked locally, scored by GitHub; exclusive with --severity),
and per package --patched MODULE=VERSIONS (MODULE= alone sets null, no fix yet)
and --vulnerable-range MODULE=RANGE, both repeatable. vulnerabilities[] entries
are matched by package name; a package the advisory does not name is refused
unless --add-package (it then takes the ecosystem of the first vulnerability).
The whole array goes back (package, other range, functions as read) and the
reply is read back: any field whose stored value differs from what was sent, or
any vulnerability that was not named and changed, is refused.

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
It also needs --fix-commit, the full 40-hex SHA of the fix, and refuses unless
every patched tag CONTAINS it (GET repos/O/R/compare/FIX...TAG answers ahead or
identical). behind, diverged or a 404 is refused, naming the tag. While the fix
lives only in the advisory's temporary private fork no public tag contains it,
so publishing refuses by itself until the fix is merged and the release tagged.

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
	doNew, dryRun, addPkg                      bool
	cvss                                       string
	patches, ranges                            []string
	privWaiver, parityWaiver                   string
	fixCommit                                  string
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
				if o.cvss != "" || len(o.ranges) > 0 || o.addPkg {
					return errors.New("--cvss-vector, --vulnerable-range and --add-package belong to edit")
				}
				if len(o.patches) > 1 {
					return errors.New("--new takes one --patched version")
				}
				if len(o.patches) == 1 {
					o.patched = o.patches[0]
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
			case "request-cve":
				if len(args) != 3 {
					return errors.New("request-cve wants a GHSA id: ghadvisory <owner/repo> request-cve GHSA-<id>")
				}
				return runRequestCVE(cmd, owner, repo, args[2], o)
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
	f.StringVar(&o.severity, "severity", "", "low, medium, high or critical (--new, edit)")
	f.StringArrayVar(&o.cwes, "cwe", nil, "CWE-NNN (--new; repeatable)")
	f.StringVar(&o.pkg, "package", "", "ecosystem:name, e.g. go:github.com/go-authn/krb5 (--new)")
	f.StringVar(&o.affected, "affected", "", `affected range, e.g. "< v0.3.4" (--new; edit uses --vulnerable-range)`)
	f.StringArrayVar(&o.patches, "patched", nil, "--new: first patched version, e.g. v0.3.4; edit: MODULE=VERSIONS (repeatable; MODULE= with nothing after sets it to null, no fix yet)")
	f.StringArrayVar(&o.ranges, "vulnerable-range", nil, `edit: MODULE=RANGE, e.g. "github.com/x/y=< v0.3.4" (repeatable)`)
	f.StringVar(&o.cvss, "cvss-vector", "", "edit: CVSS:3.1/... or CVSS:4.0/... base vector, which GitHub scores itself (exclusive with --severity)")
	f.BoolVar(&o.addPkg, "add-package", false, "edit: let --patched/--vulnerable-range add a package the advisory does not name yet (same ecosystem as its first vulnerability)")
	f.StringVar(&o.cveID, "cve-id", "", "an existing CVE id (--new)")
	f.StringArrayVar(&o.credits, "credit", nil, "login or login:type (--new; repeatable)")
	f.StringVar(&o.fixCommit, "fix-commit", "", "publish: the full 40-hex SHA of the fix; every patched tag must contain it")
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
	GHSAID         string `json:"ghsa_id"`
	HTMLURL        string `json:"html_url"`
	State          string `json:"state"`
	Summary        string `json:"summary"`
	Description    string `json:"description"`
	Severity       string `json:"severity"`
	CVEID          string `json:"cve_id"`
	CVSSSeverities struct {
		V3 struct {
			VectorString string `json:"vector_string"`
		} `json:"cvss_v3"`
		V4 struct {
			VectorString string `json:"vector_string"`
		} `json:"cvss_v4"`
	} `json:"cvss_severities"`
	Vulnerabilities []advVuln `json:"vulnerabilities"`
}

// advVuln is one vulnerabilities[] entry with the four documented fields.
type advVuln struct {
	Package struct {
		Ecosystem string `json:"ecosystem"`
		Name      string `json:"name"`
	} `json:"package"`
	VulnerableVersionRange string   `json:"vulnerable_version_range"`
	PatchedVersions        string   `json:"patched_versions"`
	VulnerableFunctions    []string `json:"vulnerable_functions"`
}

func sameVuln(a, b advVuln) bool {
	return a.Package == b.Package && a.VulnerableVersionRange == b.VulnerableVersionRange &&
		a.PatchedVersions == b.PatchedVersions && slices.Equal(a.VulnerableFunctions, b.VulnerableFunctions)
}

// clean drops the control characters (C0, DEL, C1, and the Unicode line and
// paragraph separators) from text a server wrote, so that a summary cannot
// erase a line or draw a forged one on the operator's terminal.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == ' ' || r == ' ' {
			return -1
		}
		return r
	}, s)
}

func (a advisory) show(w io.Writer) {
	fmt.Fprintf(w, "%s [%s] %s severity=%s %s\n  %s\n", clean(a.GHSAID), clean(a.State), clean(a.Summary), clean(a.Severity), clean(a.CVEID), clean(a.HTMLURL))
	for _, v := range a.Vulnerabilities {
		fmt.Fprintf(w, "  %s:%s affected %q patched %q\n", clean(v.Package.Ecosystem), clean(v.Package.Name), v.VulnerableVersionRange, v.PatchedVersions)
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
	if o.affected != "" || o.pkg != "" {
		return errors.New("edit: --affected and --package belong to --new; use --vulnerable-range MODULE=RANGE")
	}
	if o.severity != "" && o.cvss != "" {
		return errors.New("--severity and --cvss-vector are exclusive: GitHub scores a vector itself")
	}
	if o.severity != "" && !severities[o.severity] {
		return fmt.Errorf("--severity %q: want low, medium, high or critical", o.severity)
	}
	if o.cvss != "" {
		if err := validCVSS(o.cvss); err != nil {
			return err
		}
	}
	edits, err := parseEdits(o.ranges, o.patches, o.addPkg)
	if err != nil {
		return err
	}
	versions := len(edits.order) > 0
	if o.addPkg && !versions {
		return errors.New("--add-package needs --patched or --vulnerable-range")
	}
	if o.bodyFile == "" && !versions && o.severity == "" && o.cvss == "" {
		return errors.New("edit needs something to change: --body-file, --severity, --cvss-vector, --patched or --vulnerable-range")
	}
	var body string
	if o.bodyFile != "" {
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
	var touched []int
	if o.severity != "" {
		req["severity"] = o.severity
		fmt.Fprintf(out, "\n-- severity %q -> %q --\n", a.Severity, o.severity)
	}
	if o.cvss != "" {
		req["cvss_vector_string"] = o.cvss
		fmt.Fprintf(out, "\n-- cvss vector -> %s (GitHub scores it) --\n", o.cvss)
	}
	if o.bodyFile != "" {
		fmt.Fprintf(out, "\n-- description diff (- old, + new) --\n%s", lineDiff(a.Description, body))
		req["description"] = body
	}
	if versions {
		var raw struct {
			Vulnerabilities json.RawMessage `json:"vulnerabilities"`
		}
		_ = json.Unmarshal(b, &raw) // the same bytes parsed as an advisory above; a RawMessage cannot fail on them
		vs, tch, err := versionsPayload(raw.Vulnerabilities, edits)
		if err != nil {
			return err
		}
		touched = tch
		req["vulnerabilities"] = vs
		for _, i := range touched {
			oldP, oldR := "", ""
			if i < len(a.Vulnerabilities) {
				oldP, oldR = a.Vulnerabilities[i].PatchedVersions, a.Vulnerabilities[i].VulnerableVersionRange
			}
			fmt.Fprintf(out, "\n-- %s: patched %q -> %q, affected %q -> %q --\n", vs[i].pkg().Name,
				oldP, vs[i].str("patched_versions"), oldR, vs[i].str("vulnerable_version_range"))
		}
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
	if got.GHSAID != id {
		return fmt.Errorf("edit: asked to edit %s, the reply is for %q", id, got.GHSAID)
	}
	if o.bodyFile != "" && strings.TrimSpace(got.Description) != strings.TrimSpace(body) {
		return errors.New("edit: accepted, but the description the API reports is not the one sent")
	}
	if versions {
		sentAll := req["vulnerabilities"].([]patchVuln)
		if len(got.Vulnerabilities) != len(sentAll) {
			return errors.New("edit: accepted, but the API reports a different number of vulnerabilities than were sent")
		}
		isTouched := map[int]bool{}
		for _, i := range touched {
			isTouched[i] = true
			sent, g := sentAll[i], got.Vulnerabilities[i]
			if g.Package.Name != sent.pkg().Name || g.Package.Ecosystem != sent.pkg().Ecosystem || g.PatchedVersions != sent.str("patched_versions") || g.VulnerableVersionRange != sent.str("vulnerable_version_range") {
				return fmt.Errorf("edit: accepted, but for %s the API reports patched %q affected %q, not the %q and %q sent",
					sent.pkg().Name, g.PatchedVersions, g.VulnerableVersionRange, sent.str("patched_versions"), sent.str("vulnerable_version_range"))
			}
			var fns []string
			_ = json.Unmarshal(sent["vulnerable_functions"], &fns)
			if !slices.Equal(g.VulnerableFunctions, fns) {
				return fmt.Errorf("edit: accepted, but for %s the API reports other vulnerable_functions than were sent", sent.pkg().Name)
			}
		}
		for i, v := range got.Vulnerabilities {
			if !isTouched[i] && !sameVuln(v, a.Vulnerabilities[i]) {
				return fmt.Errorf("edit: accepted, but vulnerability %d, which was not edited, changed", i)
			}
		}
	}
	if o.severity != "" && got.Severity != o.severity {
		return fmt.Errorf("edit: accepted, but the API reports severity %q, not the %q sent", got.Severity, o.severity)
	}
	if o.cvss != "" {
		v := got.CVSSSeverities.V3.VectorString
		if strings.HasPrefix(o.cvss, "CVSS:4.0/") {
			v = got.CVSSSeverities.V4.VectorString
		}
		if v != o.cvss {
			return fmt.Errorf("edit: accepted, but the API reports the vector %q, not the %q sent", v, o.cvss)
		}
	}
	fmt.Fprintf(out, "edited: %s [%s]\n", got.GHSAID, got.State)
	if got.State != "draft" {
		return fmt.Errorf("the API reports state %q after the edit, not draft", got.State)
	}
	return nil
}

// cvss31 lists the Base metrics of CVSS v3.1 and their values (FIRST, CVSS v3.1
// specification, section 6 and Table 15); v4.0 has its own list in order
// (CVSS v4.0 specification, vector string, Table 23).
var cvss31 = map[string]string{"AV": "NALP", "AC": "LH", "PR": "NLH", "UI": "NR", "S": "UC", "C": "HLN", "I": "HLN", "A": "HLN"}

var cvss40 = [][2]string{{"AV", "NALP"}, {"AC", "LH"}, {"AT", "NP"}, {"PR", "NLH"}, {"UI", "NPA"},
	{"VC", "HLN"}, {"VI", "HLN"}, {"VA", "HLN"}, {"SC", "HLN"}, {"SI", "HLN"}, {"SA", "HLN"}}

// validCVSS checks the syntax of a base vector, locally and before any request:
// v3.1 with its eight Base metrics once each in any order, or v4.0 with its
// eleven in the mandatory order. Temporal, environmental, threat and
// supplemental metrics are not accepted: GitHub scores the base vector.
func validCVSS(v string) error {
	bad := func(why string) error { return fmt.Errorf("--cvss-vector %q: %s", v, why) }
	parts := strings.Split(v, "/")
	switch parts[0] {
	case "CVSS:3.1":
		seen := map[string]bool{}
		for _, p := range parts[1:] {
			k, val, ok := strings.Cut(p, ":")
			allowed, known := cvss31[k]
			if !ok || !known || len(val) != 1 || !strings.Contains(allowed, val) {
				return bad("metric " + strconv.Quote(p) + " is not a CVSS 3.1 Base metric value")
			}
			if seen[k] {
				return bad("metric " + k + " twice")
			}
			seen[k] = true
		}
		if len(seen) != len(cvss31) {
			return bad("all eight Base metrics are mandatory")
		}
	case "CVSS:4.0":
		if len(parts)-1 != len(cvss40) {
			return bad("want exactly the eleven Base metrics, in order")
		}
		for i, m := range cvss40 {
			k, val, ok := strings.Cut(parts[i+1], ":")
			if !ok || k != m[0] || len(val) != 1 || !strings.Contains(m[1], val) {
				return bad("metric " + strconv.Quote(parts[i+1]) + " where " + m[0] + " is expected")
			}
		}
	default:
		return bad("want CVSS:3.1/... or CVSS:4.0/...")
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
	u := advURL(o.base, owner, repo, id) + "/forks"
	if o.dryRun {
		fmt.Fprintf(cmd.OutOrStdout(), "POST %s\nNOT sent (--dry-run)\n", u)
		return nil
	}
	tok, err := readToken(o.tokFile)
	if err != nil {
		return err
	}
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
	f.FullName, f.CloneURL = clean(f.FullName), clean(f.CloneURL)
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

// readError maps a refused READ (repository or advisory) to the fleet's
// statuses: 3 absent, 4 not allowed, 2 anything else.
func readError(what string, code int, err error) error {
	switch code {
	case 404:
		return &cli.Exit{Code: 3, Err: fmt.Errorf("404: %s absent (or hidden from this token): %w", what, err)}
	case 401, 403:
		return &cli.Exit{Code: 4, Err: fmt.Errorf("%d: not allowed to read %s: %w", code, what, err)}
	}
	return err
}

// requestCVEError maps a refused request to the fleet's statuses: 3 absent, 4
// not allowed (the permission is named), 2 anything else.
func requestCVEError(id string, code int, err error) error {
	switch code {
	case 404:
		return &cli.Exit{Code: 3, Err: fmt.Errorf("404: advisory %s or its repository absent (or hidden from this token): %w", id, err)}
	case 401, 403:
		return &cli.Exit{Code: 4, Err: fmt.Errorf("%d: not allowed to request a CVE for %s: needs repository admin, security manager, or a custom role with publish and view/manage advisories permissions, and a token with the repo or repository_advisories:write scope: %w", code, id, err)}
	case 422:
		return &cli.Exit{Code: 2, Err: fmt.Errorf("422: GitHub refused the CVE request for %s (validation failed, or the endpoint was called too often; wait and retry): %w", id, err)}
	}
	return err
}

// runRequestCVE asks GitHub, as a CVE Numbering Authority, to reserve a CVE
// identification number for a DRAFT advisory of a PUBLIC repository.
//
// Preconditions, as the documentation states them (read 2026-12-20):
//
//	https://docs.github.com/en/rest/security-advisories/repository-advisories
//	  POST /repos/{owner}/{repo}/security-advisories/{ghsa_id}/cve, no body;
//	  202; 400, 403, 404, 422 (validation failed, or spammed); public
//	  repositories only; repository admin, security manager, or a custom role
//	  with publish + view/manage advisories; repo or repository_advisories:write
//	https://docs.github.com/en/code-security/how-tos/report-and-fix-vulnerabilities/fix-reported-vulnerabilities/publishing-a-repository-security-advisory
//	  the request belongs to the DRAFT workflow (the Request CVE button takes the
//	  place of Publish advisory), after the affected versions are given; it does
//	  not say a published or closed advisory may be requested, so those are refused
//	https://docs.github.com/en/code-security/concepts/vulnerability-reporting-and-management/about-repository-security-advisories
//	  GitHub cannot assign a CVE when another CNA covers the project; it
//	  "usually reviews the request within 72 hours"; the request does not make
//	  the advisory public
//
// A 202 means the request was ACCEPTED, not that a CVE exists: the advisory is
// read again and only what it shows is reported.
func runRequestCVE(cmd *cobra.Command, owner, repo, id string, o opts) error {
	out := cmd.OutOrStdout()
	if !validGHSA(id) {
		return fmt.Errorf("%q: want a GHSA id (GHSA- and three groups of four)", id)
	}
	tok, err := readToken(o.tokFile)
	if err != nil {
		return err
	}
	c := newClient()
	rb, code, err := do(c, http.MethodGet, fmt.Sprintf("%s/repos/%s/%s", strings.TrimRight(o.base, "/"), owner, repo), tok, nil, 200)
	if err != nil {
		return readError("repository "+owner+"/"+repo, code, err)
	}
	var rp struct {
		Private    bool   `json:"private"`
		Visibility string `json:"visibility"`
	}
	if err := json.Unmarshal(rb, &rp); err != nil {
		return fmt.Errorf("repository: %w", err)
	}
	if rp.Private || (rp.Visibility != "" && rp.Visibility != "public") {
		return fmt.Errorf("refused: %s/%s is not public (visibility %q): GitHub requests a CVE for public repositories only", owner, repo, clean(rp.Visibility))
	}
	a, err := readAdvisory(c, o.base, tok, owner, repo, id)
	if err != nil {
		return err
	}
	a.show(out)
	if a.CVEID != "" {
		return fmt.Errorf("refused: %s already has the CVE id %s", id, clean(a.CVEID))
	}
	if a.State != "draft" {
		return fmt.Errorf("refused: %s is %s: the documented request is made on a draft advisory", id, clean(a.State))
	}
	if len(a.Vulnerabilities) == 0 {
		return errors.New("refused: the advisory names no affected version, which a CVE request needs")
	}
	u := advURL(o.base, owner, repo, id) + "/cve"
	if o.dryRun {
		fmt.Fprintf(out, "POST %s\nNOT sent (--dry-run)\n", u)
		return nil
	}
	_, code, err = do(c, http.MethodPost, u, tok, nil, 202)
	if err != nil {
		if code/100 == 2 {
			return fmt.Errorf("request-cve: GitHub answered %d, not the documented 202; the request may have been recorded, read the advisory before asking again: %w", code, err)
		}
		return requestCVEError(id, code, err)
	}
	got, err := readAdvisory(c, o.base, tok, owner, repo, id)
	if err != nil {
		return fmt.Errorf("the request was accepted (202) but the advisory could not be read back: %w", err)
	}
	got.show(out)
	if got.CVEID == "" {
		fmt.Fprintf(out, "request accepted (202); the advisory shows no CVE id yet: nothing is assigned until GitHub reviews it (usually within 72 hours, per its documentation)\n")
		return nil
	}
	fmt.Fprintf(out, "request accepted (202); the advisory now shows the CVE id %s\n", clean(got.CVEID))
	return nil
}

// readAdvisory reads one advisory and insists that it is the one asked for.
func readAdvisory(c *http.Client, base, tok, owner, repo, id string) (advisory, error) {
	var a advisory
	b, code, err := do(c, http.MethodGet, advURL(base, owner, repo, id), tok, nil, 200)
	if err != nil {
		return a, readError("advisory "+id, code, err)
	}
	if err := json.Unmarshal(b, &a); err != nil {
		return a, fmt.Errorf("advisory: %w", err)
	}
	if a.GHSAID != id {
		return a, fmt.Errorf("advisory: asked for %s, the reply is %q", id, clean(a.GHSAID))
	}
	return a, nil
}

// patchVuln is one vulnerabilities[] entry as the API reports it, kept raw so
// that a PATCH sends back every field it did not change (package, range,
// vulnerable_functions) exactly as read.
type patchVuln map[string]json.RawMessage

func (v patchVuln) pkg() vulnPackage {
	var p vulnPackage
	_ = json.Unmarshal(v["package"], &p)
	return p
}

// vulnEdit is what the flags ask for one package: nil leaves a field alone, a
// pointer to "" sets it to JSON null.
type vulnEdit struct{ rng, patched *string }

// vulnEdits is the parsed --vulnerable-range / --patched, in the order the
// packages were first named.
type vulnEdits struct {
	by    map[string]*vulnEdit
	order []string
	add   bool
}

// parseEdits reads MODULE=VALUE specs. A package named twice for the same field
// is refused; an empty range is refused (a range is never null), an empty
// patched version means null.
func parseEdits(ranges, patched []string, add bool) (vulnEdits, error) {
	e := vulnEdits{by: map[string]*vulnEdit{}, add: add}
	take := func(flag string, specs []string, isRange bool) error {
		for _, s := range specs {
			name, val, ok := strings.Cut(s, "=")
			name, val = strings.TrimSpace(name), strings.TrimSpace(val)
			// A module path holds none of the characters of a range: a spec
			// typed without MODULE= ("<= 1.2") would otherwise read as the
			// module "<" and the value "1.2".
			if !ok || name == "" || strings.ContainsAny(name, "<>=!,~^ \t\r\n") || strings.IndexFunc(name, unicode.IsControl) >= 0 {
				return fmt.Errorf("%s %q: want MODULE=VALUE, MODULE being a module path", flag, s)
			}
			if isRange && val == "" {
				return fmt.Errorf("%s %q: a range cannot be empty", flag, s)
			}
			ed := e.by[name]
			if ed == nil {
				ed = &vulnEdit{}
				e.by[name] = ed
				e.order = append(e.order, name)
			}
			v := noV(val)
			slot := &ed.patched
			if isRange {
				slot = &ed.rng
			}
			if *slot != nil {
				return fmt.Errorf("%s names %q twice", flag, name)
			}
			*slot = &v
		}
		return nil
	}
	if err := take("--vulnerable-range", ranges, true); err != nil {
		return e, err
	}
	if err := take("--patched", patched, false); err != nil {
		return e, err
	}
	return e, nil
}

func rawStr(p *string) json.RawMessage {
	if *p == "" {
		return json.RawMessage("null")
	}
	b, _ := json.Marshal(*p)
	return b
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
// returns the whole array with only the asked fields changed on the packages
// the edits name (matched by package name), and the indexes it touched.
func versionsPayload(raw json.RawMessage, e vulnEdits) ([]patchVuln, []int, error) {
	var vs []patchVuln
	if err := json.Unmarshal(raw, &vs); err != nil {
		return nil, nil, fmt.Errorf("vulnerabilities: %w", err)
	}
	if len(vs) == 0 {
		return nil, nil, errors.New("refused: the advisory names no vulnerability to change")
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
	eco := vs[0].pkg().Ecosystem
	var touched []int
	for _, name := range e.order {
		idx := -1
		for i, v := range vs {
			if v.pkg().Name == name {
				if idx >= 0 {
					return nil, nil, fmt.Errorf("refused: the advisory names %q twice; edit it on GitHub", name)
				}
				idx = i
			}
		}
		if idx < 0 {
			if !e.add {
				return nil, nil, fmt.Errorf("refused: package %q is not in the advisory; --add-package adds it", name)
			}
			if e.by[name].rng == nil {
				return nil, nil, fmt.Errorf("refused: --add-package %q needs --vulnerable-range %s=RANGE: a package with a patched version and no affected range was never decided", name, name)
			}
			pk, _ := json.Marshal(vulnPackage{Ecosystem: eco, Name: name})
			vs = append(vs, patchVuln{"package": pk, "vulnerable_version_range": json.RawMessage("null"), "patched_versions": json.RawMessage("null")})
			idx = len(vs) - 1
		}
		if ed := e.by[name]; ed.rng != nil {
			vs[idx]["vulnerable_version_range"] = rawStr(ed.rng)
		}
		if ed := e.by[name]; ed.patched != nil {
			vs[idx]["patched_versions"] = rawStr(ed.patched)
		}
		touched = append(touched, idx)
	}
	return vs, touched, nil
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
	if !fixRe.MatchString(o.fixCommit) {
		return fmt.Errorf("publish needs --fix-commit, the full 40-hex SHA of the fix (a short one cannot be told from another commit); got %q", o.fixCommit)
	}
	fix := strings.ToLower(o.fixCommit)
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
			tag, tagSHA, err := releasedTag(c, o.base, tok, owner, repo, strings.TrimSpace(p))
			if err != nil {
				return err
			}
			if err := containsFix(c, o.base, tok, owner, repo, fix, tag, tagSHA); err != nil {
				return err
			}
			fmt.Fprintf(out, "  patched %q is the released tag %q of %s/%s (commit %s), and it contains %s\n", clean(p), tag, owner, repo, tagSHA[:12], fix[:12])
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
// It returns the tag name and the SHA of the COMMIT the tag points at (an
// annotated tag is peeled), taken from the answers read here, so the compare
// that follows is made on what was checked and not on a name a branch can share.
func releasedTag(c *http.Client, base, tok, owner, repo, ver string) (string, string, error) {
	ver = strings.TrimLeft(strings.TrimSpace(ver), "=> ")
	if ver == "" || ver == "v" || ver == "." || ver == ".." || strings.Contains(ver, "..") {
		return "", "", fmt.Errorf("refused: %q is not a patched version that can name a tag", clean(ver))
	}
	cands := []string{ver}
	if strings.HasPrefix(ver, "v") {
		cands = append(cands, strings.TrimPrefix(ver, "v"))
	} else {
		cands = []string{"v" + ver, ver}
	}
	for _, t := range cands {
		u := fmt.Sprintf("%s/repos/%s/%s/git/ref/tags/%s", strings.TrimRight(base, "/"), owner, repo, url.PathEscape(t))
		b, code, err := do(c, http.MethodGet, u, tok, nil, 200, 404)
		if err != nil {
			return "", "", err
		}
		if code == 200 {
			sha, err := peel(c, base, tok, owner, repo, t, b)
			if err != nil {
				return "", "", err
			}
			return t, sha, nil
		}
	}
	return "", "", fmt.Errorf("refused: patched version %q is not a released tag of %s/%s (tried %s); publish after the release", ver, owner, repo, strings.Join(cands, ", "))
}

var fixRe = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)

type gitObject struct {
	SHA  string `json:"sha"`
	Type string `json:"type"`
}

// peel reads the answer of GET git/ref/tags/{t} and follows an annotated tag
// (GET git/tags/{sha}) until it reaches a commit, whose SHA it returns. The ref
// must be refs/tags/{t} and every SHA a full 40-hex one; anything else is
// refused, because the compare is made on that SHA and nothing else.
// https://docs.github.com/en/rest/git/refs, https://docs.github.com/en/rest/git/tags
func peel(c *http.Client, base, tok, owner, repo, t string, b []byte) (string, error) {
	var r struct {
		Ref    string    `json:"ref"`
		Object gitObject `json:"object"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return "", fmt.Errorf("tag %q: %w", t, err)
	}
	if r.Ref != "refs/tags/"+t {
		return "", fmt.Errorf("refused: asked for the tag %q, the answer is for the ref %q", t, clean(r.Ref))
	}
	obj := r.Object
	for depth := 0; ; depth++ {
		if !fixRe.MatchString(obj.SHA) {
			return "", fmt.Errorf("refused: tag %q leads to %q, not a full commit SHA", t, clean(obj.SHA))
		}
		switch obj.Type {
		case "commit":
			return strings.ToLower(obj.SHA), nil
		case "tag":
			if depth >= 5 {
				return "", fmt.Errorf("refused: tag %q is an annotated tag of annotated tags, deeper than 5", t)
			}
			u := fmt.Sprintf("%s/repos/%s/%s/git/tags/%s", strings.TrimRight(base, "/"), owner, repo, obj.SHA)
			tb, _, err := do(c, http.MethodGet, u, tok, nil, 200)
			if err != nil {
				return "", err
			}
			var tg struct {
				Object gitObject `json:"object"`
			}
			if err := json.Unmarshal(tb, &tg); err != nil {
				return "", fmt.Errorf("tag %q: %w", t, err)
			}
			obj = tg.Object
		default:
			return "", fmt.Errorf("refused: tag %q points at a %q, not a commit", t, clean(obj.Type))
		}
	}
}

// containsFix asks GitHub to compare the fix with the tag (base = fix, head =
// tag): "ahead" means the tag has commits the fix lacks and the fix is its
// ancestor, "identical" means the tag is the fix. "behind" (the tag predates the
// fix), "diverged" (the fix is on another line of history), a 404 (the commit is
// not in the repository: it exists only in a temporary private fork) and any
// other answer are refused, naming the tag.
// https://docs.github.com/en/rest/commits/commits#compare-two-commits
//
// The compare is made on the commit SHA the tag resolved to (tagSHA, from
// releasedTag), SHA against SHA, so nothing is left to resolve by name.
func containsFix(c *http.Client, base, tok, owner, repo, fix, tag, tagSHA string) error {
	if !fixRe.MatchString(tagSHA) {
		return fmt.Errorf("refused: tag %q has no commit SHA to compare", tag)
	}
	u := fmt.Sprintf("%s/repos/%s/%s/compare/%s...%s", strings.TrimRight(base, "/"), owner, repo, fix, tagSHA)
	b, code, err := do(c, http.MethodGet, u, tok, nil, 200, 404, 422)
	if err != nil {
		return err
	}
	if code == 404 || code == 422 { // the docs list both and do not say which one a missing commit gets
		return fmt.Errorf("refused: tag %s cannot be compared with the fix %s: the commit is not in %s/%s (still only in a temporary private fork?); publish after the fix is merged and released", tag, fix, owner, repo)
	}
	var r struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return fmt.Errorf("compare %s: %w", tag, err)
	}
	switch r.Status {
	case "ahead", "identical":
		return nil
	case "behind", "diverged":
		return fmt.Errorf("refused: tag %s does not contain the fix %s (compare says %s)", tag, fix, r.Status)
	}
	return fmt.Errorf("refused: tag %s: compare with the fix %s answered %q, not ahead or identical", tag, fix, r.Status)
}

func advURL(base, owner, repo, id string) string {
	u := fmt.Sprintf("%s/repos/%s/%s/security-advisories", strings.TrimRight(base, "/"), owner, repo)
	if id != "" {
		u += "/" + id
	}
	return u
}

// splitRepo is the shared checked validator: owner and repo become URL path
// segments, so URL metacharacters must be refused.
var splitRepo = reponame.Split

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
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		return nil, 0, err
	}
	if len(b) > maxResponse { // a cut body can be a complete JSON value: refuse it by name
		return nil, resp.StatusCode, fmt.Errorf("%s %s: the answer is longer than %d bytes, refused unread", method, u, maxResponse)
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
	return strings.TrimSpace(clean(s))
}
