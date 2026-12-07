// Package reponame validates an "owner/repo" argument before a CLI builds a
// REST path from it. GitHub allows only ASCII letters, digits, '.', '-' and
// '_' in owner and repository names; anything else ('?', '#', '%', space, '/')
// would let a crafted argument rewrite the request path or query.
package reponame

import (
	"fmt"
	"strings"
)

// Split returns the owner and repository of "owner/repo", trimming surrounding
// whitespace. It refuses a missing slash, extra slashes, empty parts, "." and
// ".." and any character outside [A-Za-z0-9._-].
func Split(s string) (owner, repo string, err error) {
	owner, repo, ok := strings.Cut(strings.TrimSpace(s), "/")
	if !ok || !valid(owner) || !valid(repo) {
		return "", "", fmt.Errorf("repository %q: want owner/repo, each part only letters, digits, '.', '_' or '-'", s)
	}
	return owner, repo, nil
}

func valid(s string) bool {
	if s == "" || s == "." || s == ".." {
		return false
	}
	for _, r := range s {
		ok := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-'
		if !ok {
			return false
		}
	}
	return true
}
