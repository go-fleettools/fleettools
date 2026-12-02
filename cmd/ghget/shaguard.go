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
// does not know: the request would otherwise be answered with a well-formed
// empty list (actions/runs?head_sha=<unknown> is {"total_count":0,...}), which
// reads as "no runs" when the truth is "that is not a commit".
const exitUnknownCommit = 10

var fullSHA = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)

// commitRefs returns the owner, repository and the commit names a path
// carries: a head_sha query parameter, a commits/<x>/... segment or a
// git/commits/<x>/... segment under repos/O/R/. A path that IS the commit's
// own lookup (repos/O/R/commits/<x>, repos/O/R/git/commits/<x>) names none:
// GitHub answers that request itself with 404/422, never with an empty list,
// so resolving it first would only repeat the call.
func commitRefs(path string) (owner, repo string, xs []string) {
	path = strings.TrimPrefix(path, "/")
	p, rawQuery, _ := strings.Cut(path, "?")
	segs := strings.Split(p, "/")
	if len(segs) < 4 || segs[0] != "repos" || segs[1] == "" || segs[2] == "" {
		return "", "", nil
	}
	owner, repo = segs[1], segs[2]
	rest := segs[3:]
	unescape := func(x string) string {
		if u, err := url.PathUnescape(x); err == nil {
			return u
		}
		return x
	}
	add := func(x string) {
		if x == "" {
			return
		}
		for _, have := range xs {
			if have == x {
				return
			}
		}
		xs = append(xs, x)
	}
	switch {
	case rest[0] == "commits" && len(rest) > 2:
		add(unescape(rest[1]))
	case rest[0] == "git" && len(rest) > 3 && rest[1] == "commits":
		add(unescape(rest[2]))
	}
	if q, err := url.ParseQuery(rawQuery); err == nil {
		for _, x := range q["head_sha"] {
			add(x)
		}
	}
	return owner, repo, xs
}

var (
	resolvedMu sync.Mutex
	resolved   = map[string]bool{}
)

// guardCommits resolves, with one GET each (memoised per base, repository
// and name for the process), every commit the path names, and refuses with
// exit 10 and "unknown commit <x> in O/R" when GitHub does not know it.
func guardCommits(c *http.Client, base, path, tok string, rd redactor, errw io.Writer) error {
	owner, repo, xs := commitRefs(path)
	for _, x := range xs {
		key := base + "|" + owner + "/" + repo + "|" + x
		resolvedMu.Lock()
		ok := resolved[key]
		resolvedMu.Unlock()
		if ok {
			continue
		}
		u := strings.TrimRight(base, "/") + "/repos/" + owner + "/" + repo + "/commits/" + url.PathEscape(x)
		body, hdr, code, err := get(c, u, tok)
		if err != nil {
			return cli.Unanswerable("%s", rd.s(err.Error()))
		}
		if code == 404 || code == 422 {
			return &cli.Exit{Code: exitUnknownCommit, Err: fmt.Errorf("unknown commit %s in %s/%s (HTTP %d): %s", rd.s(x), owner, repo, code, rd.s(apiMessage(body)))}
		}
		if code < 200 || code > 299 {
			return statusExit(errw, rd, u, code, hdr, body)
		}
		var cm struct {
			SHA string `json:"sha"`
		}
		if err := json.Unmarshal(body, &cm); err != nil || !fullSHA.MatchString(cm.SHA) {
			return cli.Unanswerable("commit %s in %s/%s: the answer carries no 40-hex sha", rd.s(x), owner, repo)
		}
		if fullSHA.MatchString(x) && !strings.EqualFold(cm.SHA, x) {
			return &cli.Exit{Code: exitUnknownCommit, Err: fmt.Errorf("unknown commit %s in %s/%s: GitHub resolved it to %s", rd.s(x), owner, repo, cm.SHA)}
		}
		resolvedMu.Lock()
		resolved[key] = true
		resolvedMu.Unlock()
	}
	return nil
}
