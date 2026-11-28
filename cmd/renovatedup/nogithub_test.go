package main

import (
	"errors"
	"strings"
	"sync"
	"testing"
)

// withErrors puts an `errors` array in front of the data of a fixture answer.
func withErrors(body []byte, errs string) []byte {
	return []byte(strings.Replace(string(body), `{"data":`, `{"errors":[`+errs+`],"data":`, 1))
}

const notFoundCfg = `{"type":"NOT_FOUND","path":["organization","cfg"],"message":"Could not resolve to a Repository with the name 'acme/.github'."}`

// The shape GitHub answers for an organisation with no .github repository:
// data present, cfg null, one NOT_FOUND on organization.cfg.
func TestOrgWithoutGithubRepoIsReadAndCleanExit0(t *testing.T) {
	body := withErrors(pageJSON(nil, false, "", repo{name: "a", files: map[string]string{
		"renovate.json": `{"extends":["github>acme/.github"]}`,
	}}), notFoundCfg)
	code, out, errs := drive(t, one(body), "--orgs", "acme")
	if code != 0 {
		t.Fatalf("code %d\n%s\n%s", code, out, errs)
	}
	for _, want := range []string{
		"acme  no .github repository (nothing inherited, nothing to duplicate)",
		"1 org(s) read, 0 unread, 0 with inheritConfig, 0 repo(s) read, 0 STUB, 0 MIXED, 0 UNREAD",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
}

func TestOtherErrorsOnTheCfgAliasStayUnread(t *testing.T) {
	for name, e := range map[string]string{
		"another path":      `{"type":"NOT_FOUND","path":["organization","repositories"],"message":"gone"}`,
		"a longer path":     `{"type":"NOT_FOUND","path":["organization","cfg","object"],"message":"gone"}`,
		"a shorter path":    `{"type":"NOT_FOUND","path":["organization"],"message":"gone"}`,
		"another root":      `{"type":"NOT_FOUND","path":["user","cfg"],"message":"gone"}`,
		"no path":           `{"type":"NOT_FOUND","message":"gone"}`,
		"another type":      `{"type":"FORBIDDEN","path":["organization","cfg"],"message":"gone"}`,
		"no type":           `{"path":["organization","cfg"],"message":"gone"}`,
		"tolerated + other": notFoundCfg + `,{"type":"FORBIDDEN","path":["organization","cfg"],"message":"gone"}`,
	} {
		body := withErrors(pageJSON(nil, false, "", repo{name: "a"}), e)
		code, out, _ := drive(t, one(body), "--orgs", "acme")
		if code != 2 || !strings.Contains(out, "acme  UNREAD  GraphQL: ") || strings.Contains(out, "no .github repository") {
			t.Errorf("%s: code %d\n%s", name, code, out)
		}
	}
}

func TestNotFoundOnTheOrganisationItselfStaysUnread(t *testing.T) {
	body := `{"data":{"organization":null},"errors":[{"type":"NOT_FOUND","path":["organization"],"message":"Could not resolve to an Organization"}]}`
	code, out, _ := drive(t, one([]byte(body)), "--orgs", "acme")
	if code != 2 || !strings.Contains(out, "UNREAD  GraphQL: Could not resolve to an Organization") {
		t.Fatalf("code %d\n%s", code, out)
	}
	// The tolerated error with no organisation in the data is not tolerated.
	body = `{"data":{"organization":null},"errors":[` + notFoundCfg + `]}`
	code, out, _ = drive(t, one([]byte(body)), "--orgs", "acme")
	if code != 2 || !strings.Contains(out, "GraphQL answered no organisation") {
		t.Fatalf("code %d\n%s", code, out)
	}
}

func TestNotFoundOnCfgWithACfgAnswerIsUnread(t *testing.T) {
	body := withErrors(pageJSON(str(cfgOn), false, ""), notFoundCfg)
	code, out, _ := drive(t, one(body), "--orgs", "acme")
	if code != 2 || !strings.Contains(out, "UNREAD  GraphQL: NOT_FOUND on .github yet a .github answer") {
		t.Fatalf("code %d\n%s", code, out)
	}
}

// fetchGraphQL sends the query and its variables through the token-file
// client's seam: $first travels as a number, the cursor only when there is one,
// and a failure is returned as it came.
func TestFetchGraphQLSendsTheVariablesAndKeepsTheFailure(t *testing.T) {
	old := graphQL
	t.Cleanup(func() { graphQL = old })
	fail := errors.New("HTTP 502: Bad Gateway")

	var q string
	var seen map[string]any
	graphQL = func(query string, vars map[string]any) ([]byte, error) {
		q, seen = query, vars
		return []byte(`{"data":{}}`), nil
	}
	if b, err := fetchGraphQL("acme", "CUR", 25); err != nil || string(b) != `{"data":{}}` ||
		seen["cursor"] != "CUR" || seen["first"] != 25 || seen["org"] != "acme" || q != buildQuery() {
		t.Errorf("a clean answer: %q, %v, vars %v", b, err, seen)
	}
	if _, err := fetchGraphQL("acme", "", 100); err != nil {
		t.Fatal(err)
	}
	if _, ok := seen["cursor"]; ok {
		t.Errorf("no cursor on the first page, got %v", seen)
	}
	graphQL = func(string, map[string]any) ([]byte, error) { return nil, fail }
	if _, err := fetchGraphQL("acme", "", 100); err != fail {
		t.Errorf("a failing transport gave %v, want the failure", err)
	}
}

// realGraphQL is the transport as shipped, captured before any test swaps it.
var realGraphQL = graphQL

func TestTheDefaultTransportFailsWhenTheTokenFileCannotBeRead(t *testing.T) {
	oldTok, oldClient := readToken, defaultClient
	t.Cleanup(func() { readToken, defaultClient = oldTok, oldClient })
	readToken = func(string) (string, error) { return "", errors.New("token file unreadable") }
	defaultClient = sync.OnceValues(newClient)
	b, err := realGraphQL("query", nil)
	if err == nil || !strings.Contains(err.Error(), "token file unreadable") || b != nil {
		t.Fatalf("got %q, %v; want the token failure and no answer", b, err)
	}
}
