// submodulepins answers "which DISTINCT repositories pin this upstream, and at
// which commit or version?" — read from each repository's default branch on
// GitHub, never from a local clone.
//
//	submodulepins --upstream tannevaled/hextra ~/src
//
// Candidates are found cheaply on disk: every directory directly under a root
// whose .gitmodules or go.mod names the upstream is resolved to owner/name
// through its origin remote (a worktree is followed to its common dir), and
// the candidates are deduplicated. The ANSWER is then read from GitHub: the
// .gitmodules entry plus the gitlink sha (a submodule's contents entry carries
// it), or the go.mod require line of a Hugo-module user. The sha or version is
// mapped to a release tag of the upstream where one exists.
//
// A clone can be stale or another session's, so a candidate whose default
// branch holds no pin (or cannot be read) is listed as UNREAD and never
// counted as "no pin". A repository with no clone on this disk is not a
// candidate: say so when quoting the total.
package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/go-fleettools/fleettools/internal/cli"
	"github.com/go-fleettools/fleettools/internal/fleet"
	"github.com/go-fleettools/fleettools/internal/ghclient"
	"github.com/go-fleettools/fleettools/internal/ghtoken"
	"github.com/spf13/cobra"
)

const longHelp = `Lists the distinct repositories that pin an upstream repository, as a git
submodule (.gitmodules + gitlink sha) or as a Go/Hugo module (go.mod require),
read from each one's default branch on GitHub, with the release tag of the
upstream each pin corresponds to.

  submodulepins --upstream tannevaled/hextra --out pinners.txt ~/src

One line per pin: owner/name kind sha-or-version tag default-branch. A tag of
"-" means the pin is not a release commit. With --out the lines go to that file
(UNREAD candidates as "# UNREAD" comment lines) and stdout carries only the
summary: totals, counts by org and by pinned version.

⛔ A candidate whose default branch holds no pin, or that cannot be read, is
UNREAD: it is listed apart and never counted as "pins nothing". The budget
reserve of the shared REST budget is respected: the run stops there and the
remaining candidates are listed as UNREAD(budget).

Exit status: 0 every candidate read, 1 some UNREAD, 2 nothing could be read or
a usage error.`

func main() { cli.Run(RootCmd()) }

type options struct {
	upstream, out, tokenFile, base string
	reserve                        int
}

// RootCmd builds the command; tests drive it through cli.Drive.
func RootCmd() *cobra.Command {
	var o options
	c := cli.New("submodulepins --upstream OWNER/NAME [flags] ROOT...",
		"Which distinct repositories pin an upstream, and at what", longHelp)
	c.RunE = func(cmd *cobra.Command, args []string) error {
		return cli.FromStatus(run(cli.Out(cmd), cli.Err(cmd), o, args))
	}
	c.Flags().StringVar(&o.upstream, "upstream", "", "the pinned repository, OWNER/NAME (required)")
	c.Flags().StringVar(&o.out, "out", "", "write the pin lines to this file; stdout then carries the summary only")
	c.Flags().StringVar(&o.tokenFile, "token-file", "", "file holding the token (default ~/.github-token)")
	c.Flags().StringVar(&o.base, "base", ghclient.APIBase, "API base URL")
	c.Flags().IntVar(&o.reserve, "reserve", fleet.DefaultReserve, "stop when the REST budget has this many calls left")
	return c
}

var upstreamRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._-]+$`)

var originRe = regexp.MustCompile(`(?m)^\[remote "origin"\]\s*\n(?:\s+[^\[\n]*\n)*?\s+url\s*=\s*(\S+)`)
var slugRe = regexp.MustCompile(`github\.com[:/]+([^/\s]+)/([^/\s]+?)(?:\.git)?$`)

// configDir is the directory holding a clone's config: its .git directory, or
// for a worktree (whose .git is a file) the common dir of its gitdir.
func configDir(dir string) (string, error) {
	g := filepath.Join(dir, ".git")
	fi, err := os.Stat(g)
	if err != nil {
		return "", err
	}
	if fi.IsDir() {
		return g, nil
	}
	b, err := os.ReadFile(g)
	if err != nil {
		return "", err
	}
	gd := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(b)), "gitdir:"))
	cd, err := os.ReadFile(filepath.Join(gd, "commondir"))
	if err != nil {
		return "", err
	}
	return filepath.Join(gd, strings.TrimSpace(string(cd))), nil
}

// originSlug returns owner/name of a clone's origin remote, following a
// worktree's .git file to its common dir.
func originSlug(dir string) (string, error) {
	cfgDir, err := configDir(dir)
	if err != nil {
		return "", err
	}
	cfg, err := os.ReadFile(filepath.Join(cfgDir, "config"))
	if err != nil {
		return "", err
	}
	m := originRe.FindSubmatch(cfg)
	if m == nil {
		return "", fmt.Errorf("no origin remote")
	}
	s := slugRe.FindStringSubmatch(string(m[1]))
	if s == nil {
		return "", fmt.Errorf("origin %q is not GitHub", m[1])
	}
	return s[1] + "/" + s[2], nil
}

// mentions reports whether a file under dir names the upstream.
func mentions(dir, upstream string) bool {
	for _, f := range []string{".gitmodules", "go.mod"} {
		b, err := os.ReadFile(filepath.Join(dir, f))
		if err == nil && strings.Contains(strings.ToLower(string(b)), "github.com/"+strings.ToLower(upstream)) ||
			err == nil && strings.Contains(strings.ToLower(string(b)), "github.com:"+strings.ToLower(upstream)) {
			return true
		}
	}
	return false
}

// candidates walks the direct children of each root.
func candidates(roots []string, upstream string) (slugs, unresolved []string, err error) {
	seen := map[string]bool{}
	for _, root := range roots {
		ents, err := os.ReadDir(root)
		if err != nil {
			return nil, nil, err
		}
		for _, e := range ents {
			d := filepath.Join(root, e.Name())
			if !e.IsDir() || !mentions(d, upstream) {
				continue
			}
			s, err := originSlug(d)
			if err != nil {
				unresolved = append(unresolved, e.Name()+": "+err.Error())
				continue
			}
			if k := strings.ToLower(s); !seen[k] {
				seen[k] = true
				slugs = append(slugs, s)
			}
		}
	}
	sort.Strings(slugs)
	sort.Strings(unresolved)
	return slugs, unresolved, nil
}

type submodule struct{ path, url string }

func upstreamURL(u, upstream string) bool {
	u = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(u), ".git"))
	up := strings.ToLower(upstream)
	return strings.HasSuffix(u, "github.com/"+up) || strings.HasSuffix(u, "github.com:"+up)
}

// parseGitmodules returns the entries whose url is the upstream.
func parseGitmodules(text, upstream string) []submodule {
	var out []submodule
	var cur submodule
	flush := func() {
		if cur.path != "" && upstreamURL(cur.url, upstream) {
			out = append(out, cur)
		}
		cur = submodule{}
	}
	for _, l := range strings.Split(text, "\n") {
		l = strings.TrimSpace(l)
		k, v, ok := strings.Cut(l, "=")
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		switch {
		case strings.HasPrefix(l, "["):
			flush()
		case ok && k == "path":
			cur.path = v
		case ok && k == "url":
			cur.url = v
		}
	}
	flush()
	return out
}

// parseGoMod returns the version the go.mod requires the upstream at.
func parseGoMod(text, upstream string) (string, bool) {
	for _, l := range strings.Split(text, "\n") {
		if i := strings.Index(l, "//"); i >= 0 {
			l = l[:i]
		}
		f := strings.Fields(strings.TrimPrefix(strings.TrimSpace(l), "require"))
		if len(f) >= 2 && strings.EqualFold(f[0], "github.com/"+upstream) {
			return f[1], true
		}
	}
	return "", false
}

type pin struct{ slug, kind, ver, tag, branch string }

func (p pin) line() string {
	tag := p.tag
	if tag == "" {
		tag = "-"
	}
	return strings.Join([]string{p.slug, p.kind, p.ver, tag, p.branch}, " ")
}

type reader struct {
	c    *ghclient.Client
	tags map[string]string // commit sha -> tag
}

type contentsFile struct {
	Type    string `json:"type"`
	SHA     string `json:"sha"`
	Content string `json:"content"`
	Enc     string `json:"encoding"`
}

// file reads one path at a ref; status 404 is an answer, not an error.
func (r *reader) file(slug, path, ref string) (contentsFile, int, error) {
	resp, err := r.c.Do("GET", "repos/"+slug+"/contents/"+path+"?ref="+ref, nil)
	if err != nil {
		return contentsFile{}, 0, err
	}
	if resp.Status != 200 {
		return contentsFile{}, resp.Status, nil
	}
	var cf contentsFile
	if err := json.Unmarshal(resp.Body, &cf); err != nil {
		return cf, resp.Status, err
	}
	if cf.Enc == "base64" {
		b, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(cf.Content, "\n", ""))
		if err != nil {
			return cf, resp.Status, err
		}
		cf.Content = string(b)
	}
	return cf, 200, nil
}

func (r *reader) goModTag(v string) string {
	if strings.HasPrefix(v, "v") {
		for _, t := range r.tags {
			if t == v {
				return t
			}
		}
	}
	if i := strings.LastIndex(v, "-"); i >= 0 && len(v)-i-1 >= 12 {
		for sha, t := range r.tags {
			if strings.HasPrefix(sha, v[i+1:]) {
				return t
			}
		}
	}
	return ""
}

// inspect reads one candidate: its pins, or the reason it is UNREAD.
func (r *reader) inspect(slug, upstream string) ([]pin, string, error) {
	resp, err := r.c.Do("GET", "repos/"+slug, nil)
	if err != nil {
		return nil, "", err
	}
	if resp.Status != 200 {
		return nil, fmt.Sprintf("repository HTTP %d", resp.Status), nil
	}
	var meta struct {
		FullName string `json:"full_name"`
		Branch   string `json:"default_branch"`
	}
	if json.Unmarshal(resp.Body, &meta) != nil || meta.Branch == "" || meta.FullName == "" {
		return nil, "repository metadata unreadable", nil
	}
	slug = meta.FullName // a renamed repository answers under its new name
	var pins []pin
	gm, st, err := r.file(slug, ".gitmodules", meta.Branch)
	if err != nil {
		return nil, "", err
	}
	switch st {
	case 200:
		for _, s := range parseGitmodules(gm.Content, upstream) {
			l, st2, err := r.file(slug, s.path, meta.Branch)
			if err != nil {
				return nil, "", err
			}
			if st2 != 200 || l.Type != "submodule" {
				return nil, fmt.Sprintf(".gitmodules names %s but its gitlink is unreadable (HTTP %d, type %q)", s.path, st2, l.Type), nil
			}
			pins = append(pins, pin{slug, "submodule", l.SHA, r.tags[l.SHA], meta.Branch})
		}
	case 404:
	default:
		return nil, fmt.Sprintf(".gitmodules HTTP %d", st), nil
	}
	gom, st, err := r.file(slug, "go.mod", meta.Branch)
	if err != nil {
		return nil, "", err
	}
	switch st {
	case 200:
		if v, ok := parseGoMod(gom.Content, upstream); ok {
			pins = append(pins, pin{slug, "gomod", v, r.goModTag(v), meta.Branch})
		}
	case 404:
	default:
		return nil, fmt.Sprintf("go.mod HTTP %d", st), nil
	}
	if len(pins) == 0 {
		return nil, "default branch " + meta.Branch + " holds no pin (moved, removed, or only on another branch); NOT counted as a pinner", nil
	}
	return pins, "", nil
}

func (r *reader) tagMap(upstream string) error {
	r.tags = map[string]string{}
	for p := 1; ; p++ {
		resp, err := r.c.Do("GET", fmt.Sprintf("repos/%s/tags?per_page=100&page=%d", upstream, p), nil)
		if err != nil {
			return err
		}
		if resp.Status != 200 {
			return fmt.Errorf("tags of %s: HTTP %d", upstream, resp.Status)
		}
		var ts []struct {
			Name   string `json:"name"`
			Commit struct {
				SHA string `json:"sha"`
			} `json:"commit"`
		}
		if err := json.Unmarshal(resp.Body, &ts); err != nil {
			return err
		}
		for _, t := range ts {
			r.tags[t.Commit.SHA] = t.Name
		}
		if len(ts) < 100 {
			return nil
		}
	}
}

func run(stdout, stderr io.Writer, o options, roots []string) int {
	fleet.WarnIfStale(stderr)
	if !upstreamRe.MatchString(o.upstream) || len(roots) == 0 {
		fmt.Fprintln(stderr, "submodulepins: want --upstream OWNER/NAME and at least one ROOT directory")
		return 2
	}
	tok, err := ghtoken.Read(o.tokenFile)
	if err != nil {
		fmt.Fprintln(stderr, "submodulepins:", err)
		return 2
	}
	slugs, unresolved, err := candidates(roots, o.upstream)
	if err != nil {
		fmt.Fprintln(stderr, "submodulepins:", err)
		return 2
	}
	if len(slugs)+len(unresolved) == 0 {
		// A scan that found nothing passes everything: the roots are wrong.
		fmt.Fprintln(stderr, "submodulepins: no directory under the roots names", o.upstream, "- wrong roots?")
		return 2
	}
	c := ghclient.New(tok, o.reserve)
	c.Base = o.base
	rd := &reader{c: c}
	if err := rd.tagMap(o.upstream); err != nil {
		fmt.Fprintln(stderr, "submodulepins:", err)
		return 2
	}
	have := map[string]bool{}
	var lines, unread []string
	var pins []pin
	for _, d := range unresolved {
		unread = append(unread, "UNREAD(local) "+d)
	}
	for i, s := range slugs {
		ps, why, err := rd.inspect(s, o.upstream)
		if err != nil {
			if errors.Is(err, ghclient.ErrReserve) {
				fmt.Fprintf(stderr, "submodulepins: %v; %d of %d candidates read\n", err, i, len(slugs))
				for _, r := range slugs[i:] {
					unread = append(unread, "UNREAD(budget) "+r)
				}
				break
			}
			unread = append(unread, "UNREAD "+s+": "+err.Error())
			continue
		}
		if why != "" {
			unread = append(unread, "UNREAD "+s+": "+why)
			continue
		}
		for _, p := range ps {
			if !have[p.line()] {
				have[p.line()] = true
				lines = append(lines, p.line())
				pins = append(pins, p)
			}
		}
	}
	sort.Strings(lines)
	sort.Strings(unread)
	header := "# owner/name kind pinned-sha-or-version tag default-branch"
	body := header + "\n" + strings.Join(lines, "\n") + "\n"
	for _, u := range unread {
		body += "# " + u + "\n"
	}
	if o.out != "" {
		if err := os.WriteFile(o.out, []byte(body), 0o644); err != nil {
			fmt.Fprintln(stderr, "submodulepins:", err)
			return 2
		}
	} else {
		fmt.Fprint(stdout, body)
	}
	summarize(stdout, pins, len(slugs)+len(unresolved), unread)
	if len(pins) == 0 {
		return 2
	}
	if len(unread) > 0 {
		return 1
	}
	return 0
}

func summarize(w io.Writer, pins []pin, candidates int, unread []string) {
	repos := map[string]bool{}
	byOrg, byVer := map[string]map[string]bool{}, map[string]map[string]bool{}
	for _, p := range pins {
		repos[p.slug] = true
		org, _, _ := strings.Cut(p.slug, "/")
		v := p.tag
		if v == "" {
			v = p.ver
		}
		for m, k := range map[*map[string]map[string]bool]string{&byOrg: org, &byVer: v} {
			if (*m)[k] == nil {
				(*m)[k] = map[string]bool{}
			}
			(*m)[k][p.slug] = true
		}
	}
	fmt.Fprintf(w, "candidates %d, distinct pinning repositories %d, UNREAD %d\n", candidates, len(repos), len(unread))
	for _, g := range []struct {
		name string
		m    map[string]map[string]bool
	}{{"by org", byOrg}, {"by pinned version (tag, else sha or version)", byVer}} {
		fmt.Fprintln(w, g.name+":")
		keys := make([]string, 0, len(g.m))
		for k := range g.m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(w, "  %-40s %d\n", k, len(g.m[k]))
		}
	}
}
