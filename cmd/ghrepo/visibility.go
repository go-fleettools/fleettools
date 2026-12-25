package main

// The visibility verb: the one repository setting that publishes (or hides)
// everything at once.
//
// References (read 2026-12-24):
//
//	https://docs.github.com/en/rest/repos/repos#update-a-repository
//	    PATCH /repos/{o}/{r}, body visibility "public"|"private"; 200, 307, 403, 404,
//	    422 (also: an organization may restrict visibility changes to owners)
//	https://docs.github.com/en/rest/branches/branches#list-branches
//	    GET /repos/{o}/{r}/branches, per_page at most 100
//	https://docs.github.com/en/repositories/managing-your-repositorys-settings-and-features/managing-repository-settings/setting-repository-visibility
//	    what each direction loses and exposes

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
)

const (
	branchesPerPage = 100
	maxBranchPages  = 50
)

const toPublicNotice = `going public, per GitHub's documentation:
  the code is visible to everyone and anyone can fork it
  Actions history and logs become visible to everyone
  stars and watchers are erased; private forks are detached into standalone private repositories
  all push rulesets are disabled
  your changes are published as activity
and, as on any public repository, everyone can then read:
  the whole git history, every branch and every tag
  issues and pull requests, with their comments
`

const toPrivateNotice = `going from public to private, GitHub loses, per its documentation:
  stars and watchers are erased
  public forks stay public and are detached into a new network
  a published Pages site is unpublished on a Free plan
  code scanning and custom Dependabot alert rules stop without the security license
  the repository leaves the GitHub Archive Program
if a Pages site has a custom domain, remove or update its DNS records first, to avoid a domain takeover
`

const internalToPrivateNotice = `going from internal to private, per GitHub's documentation:
  stars and watchers are erased
  custom Dependabot alert rules are disabled unless GitHub Code Security is enabled
  code scanning becomes unavailable unless Code Security is enabled
  current forks remain public and are detached from this repository
`

// encodeVisibility builds the PATCH body; a variable so a test can make it fail.
var encodeVisibility = json.Marshal

// listBranches reads every branch name, or refuses: a partial list would
// understate what a change exposes.
func listBranches(c *http.Client, repoURL, tok string) ([]string, error) {
	var names []string
	for page := 1; page <= maxBranchPages; page++ {
		_, b, err := do(c, http.MethodGet, fmt.Sprintf("%s/branches?per_page=%d&page=%d", repoURL, branchesPerPage, page), tok, nil, http.StatusOK)
		if err != nil {
			return nil, err
		}
		var got []struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(b, &got); err != nil {
			return nil, fmt.Errorf("branches: %w", err)
		}
		// "[]" is an empty list; "null" decodes to no list at all.
		if got == nil {
			return nil, errors.New("branches: the reply is not a list; nothing sent")
		}
		for _, br := range got {
			names = append(names, br.Name)
		}
		if len(got) < branchesPerPage {
			return names, nil
		}
	}
	return nil, fmt.Errorf("branches: %d or more, not listed in full; nothing sent", maxBranchPages*branchesPerPage)
}

// visibilityHint says what a refused write most likely means.
func visibilityHint(status int) string {
	switch status {
	case http.StatusForbidden:
		return "the token may not administer this repository"
	case http.StatusNotFound:
		return "no such repository, or the token cannot see or administer it"
	case http.StatusUnprocessableEntity:
		return "GitHub rejected the change; an organization policy may restrict visibility changes to owners"
	}
	return ""
}

// replyLost says whether a failed PATCH may still have been applied: no answer
// at all, a success whose body could not be read, or a server error.
func replyLost(status int) bool {
	return status == 0 || status/100 == 2 || status >= http.StatusInternalServerError
}

// visibilityOf reads the visibility out of a repository reply.
func visibilityOf(b []byte) (string, error) {
	var r repoInfo
	if err := json.Unmarshal(b, &r); err != nil {
		return "", err
	}
	if r.Visibility == "" {
		return "", errors.New(`no "visibility" in the reply`)
	}
	return r.Visibility, nil
}

// sendVisibility sends the PATCH, once. It returns no error when GitHub
// accepted it, or when the reply was lost and the state reads as asked.
func sendVisibility(out io.Writer, c *http.Client, repoURL, tok string, payload []byte, action string) (int, error) {
	status, _, err := do(c, http.MethodPatch, repoURL, tok, payload, http.StatusOK)
	if err == nil {
		fmt.Fprintln(out, "GitHub accepted the change; reading it back (if the read disagrees it may be stale: run visibility status)")
		return status, nil
	}
	if !replyLost(status) {
		return status, err
	}
	var now string
	_, b, rerr := do(c, http.MethodGet, repoURL, tok, nil, http.StatusOK)
	if rerr == nil {
		now, rerr = visibilityOf(b)
	}
	if rerr != nil {
		return status, fmt.Errorf("UNKNOWN: the reply to the PATCH was lost (%w) and the state cannot be read (%v); it may be %s now; run visibility status", err, rerr, action)
	}
	if now != action {
		return status, fmt.Errorf("not seen as applied: the reply to the PATCH was lost (%w) and the repository reads back %q, which may be stale; run visibility status", err, now)
	}
	fmt.Fprintf(out, "the reply to the PATCH was lost (%v); the read-back shows it was applied\n", err)
	return status, nil
}

// doVisibility reads or changes the visibility; the state is read back with a
// fresh GET after a write and must match.
func doVisibility(out io.Writer, c *http.Client, repoURL, tok string, r repoInfo, o opts, action string) error {
	if r.Visibility == "" {
		return errors.New("visibility: the repository reply carried no \"visibility\", so nothing proves the state")
	}
	fmt.Fprintf(out, "visibility: %s\n", r.Visibility)
	if action == "status" {
		return nil
	}
	if r.Visibility == action {
		fmt.Fprintln(out, "already so; nothing to do")
		return nil
	}
	names, err := listBranches(c, repoURL, tok)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "branches (%d):\n", len(names))
	for _, n := range names {
		fmt.Fprintf(out, "  %s\n", n)
	}
	switch {
	case action == "public":
		fmt.Fprint(out, toPublicNotice)
	case r.Visibility == "public":
		fmt.Fprint(out, toPrivateNotice)
	case r.Visibility == "internal" && action == "private":
		fmt.Fprint(out, internalToPrivateNotice)
	}
	if o.dryRun {
		fmt.Fprintf(out, "would make it %s\n", action)
		return nil
	}
	payload, err := encodeVisibility(map[string]string{"visibility": action})
	if err != nil {
		return err
	}
	if st, err := sendVisibility(out, c, repoURL, tok, payload, action); err != nil {
		if h := visibilityHint(st); h != "" {
			return fmt.Errorf("visibility: %s: %w", h, err)
		}
		return fmt.Errorf("visibility: %w", err)
	}
	_, b, err := do(c, http.MethodGet, repoURL, tok, nil, http.StatusOK)
	if err != nil {
		return fmt.Errorf("visibility: the change was accepted but could not be read back: %w", err)
	}
	// An unreadable body is not a different value.
	if _, uerr := visibilityOf(b); uerr != nil {
		return fmt.Errorf("visibility: the change to %s was accepted, but the read-back body is unreadable (%w); run visibility status", action, uerr)
	}
	var after repoInfo
	if err := json.Unmarshal(b, &after); err != nil || after.Visibility != action {
		return fmt.Errorf("visibility: asked for %s, the repository reads back %q", action, after.Visibility)
	}
	fmt.Fprintf(out, "visibility: %s on %s\n", after.Visibility, r.FullName)
	return nil
}
