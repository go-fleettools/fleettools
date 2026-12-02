package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"

	"github.com/go-fleettools/fleettools/internal/cli"
)

// exitUnknownCommit is the exit status of a path that names a commit GitHub
// does not know (422), that resolves to another sha, or that names in a
// FILTER something other than a full sha. Such a request would otherwise be
// answered with a well-formed empty list (actions/runs?head_sha=<x> is
// {"total_count":0,...}), which reads as "no runs" when the truth is "that is
// not a commit".
const exitUnknownCommit = 10

// maxCommitNames bounds the lookups one invocation may send.
const maxCommitNames = 8

var (
	fullSHA = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)
	hexLike = regexp.MustCompile(`^[0-9a-fA-F]{4,40}$`)
)

// commitRef is a commit name a path carries. A strict one sits in a FILTER
// parameter (head_sha, commit_sha, sha), which GitHub matches against the
// FULL sha only: it must be the full 40 hex and resolve to itself. A
// non-strict one sits in a path segment (commits/X, git/commits/X), where
// GitHub resolves any ref itself, so only a hex-looking name is checked.
type commitRef struct {
	name, filter string
	strict       bool
}

// commitRefs returns the owner, repository and the commit names a path under
// repos/O/R/ carries. A path that IS the commit's own lookup
// (repos/O/R/commits/X, repos/O/R/git/commits/X) names none: GitHub answers
// that request itself with 404/422, never with an empty list. A query that does
// not parse is an error, never a skipped check. repositories/<id>/... paths
// are not guarded.
func commitRefs(path string) (owner, repo string, refs []commitRef, err error) {
	path = strings.TrimPrefix(path, "/")
	p, rawQuery, _ := strings.Cut(path, "?")
	segs := strings.Split(p, "/")
	if len(segs) < 4 || segs[0] != "repos" || segs[1] == "" || segs[2] == "" {
		return "", "", nil, nil
	}
	owner, repo = segs[1], segs[2]
	rest := segs[3:]
	unescape := func(x string) string {
		if u, err := url.PathUnescape(x); err == nil {
			return u
		}
		return x
	}
	add := func(r commitRef) {
		if r.name == "" {
			return
		}
		for i := range refs {
			if refs[i].name == r.name {
				if r.strict && !refs[i].strict {
					refs[i] = r
				}
				return
			}
		}
		refs = append(refs, r)
	}
	switch {
	case rest[0] == "commits" && len(rest) > 2:
		if x := unescape(rest[1]); hexLike.MatchString(x) {
			add(commitRef{name: x})
		}
	case rest[0] == "statuses" && len(rest) == 2:
		if x := unescape(rest[1]); hexLike.MatchString(x) {
			add(commitRef{name: x})
		}
	case rest[0] == "git" && len(rest) > 3 && rest[1] == "commits":
		if x := unescape(rest[2]); hexLike.MatchString(x) {
			add(commitRef{name: x})
		}
	}
	q, qerr := url.ParseQuery(rawQuery)
	if qerr != nil {
		return owner, repo, nil, fmt.Errorf("query %q does not parse (%v): a commit named in it could not be checked", rawQuery, qerr)
	}
	for _, key := range []string{"head_sha", "commit_sha", "sha"} {
		for _, x := range q[key] {
			if key == "sha" && rest[0] == "commits" {
				// commits?sha= takes a branch, tag or sha: a ref is fine
				if hexLike.MatchString(x) {
					add(commitRef{name: x, filter: key})
				}
				continue
			}
			add(commitRef{name: x, filter: key, strict: true})
		}
	}
	return owner, repo, refs, nil
}

var (
	resolvedMu sync.Mutex
	resolved   = map[string]string{} // base|owner/repo|name -> full sha
)

// guardCommits resolves, with one GET each (memoised per base, repository
// and name for the process), every commit the path names. It refuses before
// the real request: exit 10 for a 422, a sha that resolves to another, or a
// filter given anything but its full sha; exit 3 when the lookup is a 404
// (the repository or the commit is absent); exit 2 for a query that does not
// parse or more than maxCommitNames names.
func guardCommits(c *http.Client, base, path, tok string, rd redactor, errw io.Writer) error {
	owner, repo, refs, err := commitRefs(path)
	if err != nil {
		return cli.Unanswerable("%s", rd.s(err.Error()))
	}
	if len(refs) > maxCommitNames {
		return cli.Unanswerable("%d commit names in the path: refusing more than %d lookups", len(refs), maxCommitNames)
	}
	for _, r := range refs {
		notFull := r.strict && !fullSHA.MatchString(r.name)
		if notFull && !hexLike.MatchString(r.name) {
			return &cli.Exit{Code: exitUnknownCommit, Err: fmt.Errorf("%s=%s: a filter matches only the full 40-hex sha, and %q is not a sha", r.filter, rd.s(r.name), rd.s(r.name))}
		}
		full, err := lookup(c, base, owner, repo, r.name, tok, rd, errw)
		if err != nil {
			return err
		}
		if notFull {
			return &cli.Exit{Code: exitUnknownCommit, Err: fmt.Errorf("%s=%s is not the full sha: GitHub matches %s only against the full sha and would answer an EMPTY list; %s resolves to %s in %s/%s: use that", r.filter, rd.s(r.name), r.filter, rd.s(r.name), full, owner, repo)}
		}
	}
	return nil
}

// lookup returns the full sha of name in owner/repo, with one GET unless it
// is already known.
func lookup(c *http.Client, base, owner, repo, name, tok string, rd redactor, errw io.Writer) (string, error) {
	key := base + "|" + owner + "/" + repo + "|" + name
	resolvedMu.Lock()
	known, ok := resolved[key]
	resolvedMu.Unlock()
	if ok {
		return known, nil
	}
	u := strings.TrimRight(base, "/") + "/repos/" + owner + "/" + repo + "/commits/" + url.PathEscape(name)
	body, hdr, code, err := get(c, u, tok)
	if err != nil {
		return "", cli.Unanswerable("%s", rd.s(err.Error()))
	}
	switch {
	case code == 404:
		return "", &cli.Exit{Code: 3, Err: fmt.Errorf("404 absent: the repository %s/%s or the commit %s is absent (looked up with one GET before the real request): %s", owner, repo, rd.s(name), rd.s(u))}
	case code == 422:
		return "", &cli.Exit{Code: exitUnknownCommit, Err: fmt.Errorf("unknown commit %s in %s/%s (HTTP 422): %s", rd.s(name), owner, repo, rd.s(apiMessage(body)))}
	case code < 200 || code > 299:
		return "", statusExit(errw, rd, u, code, hdr, body)
	}
	var cm struct {
		SHA string `json:"sha"`
	}
	if err := json.Unmarshal(body, &cm); err != nil || !fullSHA.MatchString(cm.SHA) {
		return "", cli.Unanswerable("commit %s in %s/%s: the answer carries no 40-hex sha", rd.s(name), owner, repo)
	}
	if fullSHA.MatchString(name) && !strings.EqualFold(cm.SHA, name) {
		return "", &cli.Exit{Code: exitUnknownCommit, Err: fmt.Errorf("unknown commit %s in %s/%s: GitHub resolved it to %s", rd.s(name), owner, repo, cm.SHA)}
	}
	sha := strings.ToLower(cm.SHA)
	resolvedMu.Lock()
	resolved[key] = sha
	resolvedMu.Unlock()
	return sha, nil
}
