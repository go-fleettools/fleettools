// Package apibase decides which API base URLs the fleet GitHub token may be
// sent to. A --base flag that accepts any https URL turns a typo, or a hostile
// argument, into a token sent to another host; Check refuses it before any
// request is built.
package apibase

import (
	"fmt"
	"net/url"
	"strings"
)

// Default is the only host the token goes to unless the caller names more.
const Default = "api.github.com"

// IsLoopback reports a loopback http base with a port, which tests use. The
// base is parsed, not prefix-matched: "http://127.0.0.1:1@evil.example/" starts
// with the loopback prefix but its host is evil.example.
func IsLoopback(base string) bool {
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "http" || u.User != nil || u.Port() == "" {
		return false
	}
	h := u.Hostname()
	return h == "127.0.0.1" || h == "::1"
}

// Check refuses, before any request, a base the token may not be sent to: only
// https://api.github.com, an https host named in allow (a GitHub Enterprise
// Server), or a loopback http test base. Credentials in the URL and a custom
// https port are refused. The refusal names the host.
func Check(base string, allow []string) error {
	u, err := url.Parse(base)
	if err != nil {
		return fmt.Errorf("base %q: not a URL", base)
	}
	// A query or fragment would swallow the path appended to the base
	// ("<base>?x=/repos/o/r" requests the base itself), so refuse it for every
	// consumer, loopback test bases included.
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "" || strings.ContainsAny(base, "?#") {
		return fmt.Errorf("base %q: a query or fragment is not allowed", base)
	}
	if IsLoopback(base) {
		return nil
	}
	if u.Scheme != "https" || u.User != nil || (u.Port() != "" && u.Port() != "443") {
		return fmt.Errorf("base %q: https only, with no credentials and no custom port (host %s)", base, u.Hostname())
	}
	h := strings.ToLower(u.Hostname())
	if h == Default {
		return nil
	}
	for _, a := range allow {
		if strings.EqualFold(a, h) {
			return nil
		}
	}
	return fmt.Errorf("base host %q is not %s and not in --allow-host: the token is never sent to it", h, Default)
}
