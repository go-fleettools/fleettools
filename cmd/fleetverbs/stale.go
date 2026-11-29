package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/go-fleettools/fleettools/internal/ghtoken"
)

// ⛔ A CLONE THAT IS BEHIND ANSWERS A CONFIDENT ZERO. On 2026-11-28 an agent ran
// `fleetverbs --match log --cli <clone>`, read "1 verb (testwhy)" and concluded
// that no tool fetches CI job logs. The clone sat at dabcc65 (2026-11-23), before
// `ghget --output` landed, and nothing on the output said so. fleetverbs reads the
// files on disk and never fetches, so it must at least say how old the disk is.
//
// This reads only: `git rev-parse`, `git remote get-url`, and one REST GET with
// the token FILE (never an environment variable, never gh). It never pulls or
// fetches in the clone it is asked about.
var (
	// apiBase is where the compare request goes; a test points it elsewhere.
	apiBase = "https://api.github.com"
	// tokenPath "" means ~/.github-token.
	tokenPath = ""
	// gitRead runs a read-only git command in dir; a test could replace it.
	gitRead = func(dir string, args ...string) (string, error) {
		out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
		return strings.TrimSpace(string(out)), err
	}
)

// A freshness is what is known about one clone against its remote.
type freshness struct {
	line  string // the line to print
	alert bool   // STALE, DIVERGED or UNREAD: a zero from this root is not a measurement
}

var remoteRe = regexp.MustCompile(`github\.com[:/]([A-Za-z0-9._-]+)/([A-Za-z0-9._-]+?)(?:\.git)?/?$`)

// checkFreshness compares the clone at root with its remote's default branch.
func checkFreshness(root string) freshness {
	unread := func(why string) freshness {
		return freshness{alert: true, line: fmt.Sprintf(
			"  ⛔ UNREAD: whether %s is current -- %s. Treat any zero below as unmeasured.", root, why)}
	}
	head, err := gitRead(root, "rev-parse", "HEAD")
	if err != nil || head == "" {
		return unread("not a git clone, so there is no HEAD to compare")
	}
	remote, err := gitRead(root, "remote", "get-url", "origin")
	if err != nil || remote == "" {
		return unread("no origin remote")
	}
	m := remoteRe.FindStringSubmatch(remote)
	// Join never indexes, so no mutation of the guard below can panic.
	repo := strings.Join(m[min(1, len(m)):], "/")
	if repo == "" {
		return unread("origin is not a GitHub repository")
	}
	tok, err := ghtoken.Read(tokenPath)
	if err != nil {
		return unread("no usable token file: " + err.Error())
	}
	req, err := http.NewRequest("GET", apiBase+"/repos/"+repo+"/compare/"+url.PathEscape(head)+"...HEAD", nil)
	if err != nil {
		return unread(fmt.Sprint(err))
	}
	// cmp.Or never indexes or dereferences, so no mutation of a guard can panic.
	req = cmp.Or(req, &http.Request{Header: http.Header{}})
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "fleetverbs-stalecheck")
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		first, _, _ := strings.Cut(fmt.Sprint(err), "\n")
		return unread(first)
	}
	resp = cmp.Or(resp, &http.Response{Body: http.NoBody})
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		return freshness{alert: true, line: fmt.Sprintf(
			"  ⛔ UNREAD: %s HEAD %s is unknown to %s (unpushed commits, or a private repository this token cannot see).", root, short(head), repo)}
	case resp.StatusCode != http.StatusOK:
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		why := fmt.Sprintf("GitHub answered HTTP %d", resp.StatusCode)
		if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests {
			why += " (rate limit or no access)"
		}
		return unread(why)
	}
	var c struct {
		Status   string `json:"status"`
		AheadBy  int    `json:"ahead_by"`
		BehindBy int    `json:"behind_by"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&c); err != nil {
		return unread(errors.New("unreadable answer: " + err.Error()).Error())
	}
	switch c.Status {
	case "identical":
		return freshness{line: fmt.Sprintf("  current: %s is at %s, the head of %s's default branch.", root, short(head), repo)}
	case "ahead": // the remote is ahead of the clone
		return freshness{alert: true, line: fmt.Sprintf(
			"  ⛔ STALE -- %s is %d commit(s) behind %s's default branch (clone HEAD %s). Update it (git pull, by you) before trusting a zero.",
			root, c.AheadBy, repo, short(head))}
	case "behind":
		return freshness{line: fmt.Sprintf("  note: %s HEAD %s is %d commit(s) AHEAD of %s's default branch (unmerged work).",
			root, short(head), c.BehindBy, repo)}
	default:
		return freshness{alert: true, line: fmt.Sprintf(
			"  ⛔ STALE -- %s HEAD %s has DIVERGED from %s's default branch: %d commit(s) it lacks, %d it carries alone.",
			root, short(head), repo, c.AheadBy, c.BehindBy)}
	}
}

func short(rev string) string {
	if len(rev) > 12 {
		return rev[:12]
	}
	return rev
}
