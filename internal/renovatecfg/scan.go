package renovatecfg

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// FetchFunc runs the organisation query for one page of at most first
// repositories and returns the raw JSON.
type FetchFunc func(org, cursor string, first int) ([]byte, error)

// PageSize is the first page asked for: GraphQL's maximum.
const PageSize = 100

// GatewayGaveUp reports a GitHub front end that gave up on the query, which
// for GraphQL is its ~10 s execution limit: openweft answered HTTP 502 four
// times out of four over four days (2026-11-23 to 2026-11-27) to a page of
// 100 repositories x 9 blob objects. The same cursor asked for fewer
// repositories is a smaller query, not the same one again.
func GatewayGaveUp(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "HTTP 502") || strings.Contains(msg, "HTTP 504")
}

// FetchShrinking asks for one page and, while the gateway gives up, asks for
// the SAME cursor with half as many repositories. Nothing of a failed page was
// read, so nothing is counted twice. The smaller size is kept for the pages
// that follow. A page of one that still fails is the answer, returned as is.
// Every halving is printed, so a slow organisation is visible as one.
func FetchShrinking(fetch FetchFunc, org, cursor string, size *int, stdout io.Writer) ([]byte, error) {
	// The condition is on the way BACK into the loop, not out of it: what is
	// not a halving returns, so a broken condition ends the loop instead of
	// spinning on a successful answer.
	for {
		raw, err := fetch(org, cursor, *size)
		if err != nil && GatewayGaveUp(err) && *size > 1 {
			*size /= 2
			fmt.Fprintf(stdout, "%s  page size halved to %d after: %v\n", org, *size, err)
			continue
		}
		return raw, err
	}
}

const fileFragment = `fragment B on Blob { text isTruncated }`

// BuildQuery is the organisation query. withHead adds each repository's default
// branch name and head commit, which a command that WRITES needs to know that
// the branch has not moved since it read the files.
func BuildQuery(withHead bool) string {
	var b strings.Builder
	b.WriteString(`query($org: String!, $cursor: String, $first: Int!) { organization(login: $org) {
 cfg: repository(name: ".github") { object(expression: "HEAD:config.js") { ...B } }
 repositories(first: $first, after: $cursor) {
  pageInfo { hasNextPage endCursor }
  nodes { name isArchived isFork`)
	if withHead {
		b.WriteString("\n   defaultBranchRef { name target { oid } }")
	}
	for i, p := range Candidates {
		fmt.Fprintf(&b, "\n   f%d: object(expression: \"HEAD:%s\") { ...B }", i, p)
	}
	b.WriteString("\n   wf: object(expression: \"HEAD:.github/workflows\") { ... on Tree { entries { name } } }")
	b.WriteString("\n  } } } }\n" + fileFragment)
	return b.String()
}

// hasWorkflow reads the wf alias of a node: true when .github/workflows holds
// at least one *.yml or *.yaml entry. A node without the alias (an answer that
// was not asked for it) says nothing, and is taken to have one.
func hasWorkflow(raw json.RawMessage, asked bool) bool {
	if !asked {
		return true
	}
	var t *struct {
		Entries []struct {
			Name string `json:"name"`
		} `json:"entries"`
	}
	if json.Unmarshal(raw, &t) != nil || t == nil {
		return false
	}
	for _, e := range t.Entries {
		if strings.HasSuffix(e.Name, ".yml") || strings.HasSuffix(e.Name, ".yaml") {
			return true
		}
	}
	return false
}

// Blob is a file object of the query.
type Blob struct {
	Text        *string `json:"text"`
	IsTruncated bool    `json:"isTruncated"`
}

// Page is one decoded answer of the organisation query.
type Page struct {
	Data struct {
		Organization *struct {
			Cfg *struct {
				Object *Blob `json:"object"`
			} `json:"cfg"`
			Repositories struct {
				PageInfo struct {
					HasNextPage bool   `json:"hasNextPage"`
					EndCursor   string `json:"endCursor"`
				} `json:"pageInfo"`
				Nodes []map[string]json.RawMessage `json:"nodes"`
			} `json:"repositories"`
		} `json:"organization"`
	} `json:"data"`
	Errors []struct {
		Type    string `json:"type"`
		Message string `json:"message"`
		Path    []any  `json:"path"`
	} `json:"errors"`

	// NoGithub: the answer carried the one tolerated error, NOT_FOUND on
	// organization.cfg -- the organisation has no .github repository.
	NoGithub bool
}

// isNoGithub: exactly NOT_FOUND at ["organization","cfg"].
func isNoGithub(typ string, path []any) bool {
	return typ == "NOT_FOUND" && len(path) == 2 && path[0] == "organization" && path[1] == "cfg"
}

// DecodePage decodes one answer, refusing every GraphQL error but the tolerated one.
func DecodePage(b []byte) (*Page, error) {
	var p Page
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, fmt.Errorf("decoding the GraphQL answer: %w", err)
	}
	for _, e := range p.Errors {
		if !isNoGithub(e.Type, e.Path) {
			return nil, fmt.Errorf("GraphQL: %s", e.Message)
		}
		p.NoGithub = true
	}
	if p.Data.Organization == nil {
		return nil, errors.New("GraphQL answered no organisation")
	}
	if p.NoGithub && p.Data.Organization.Cfg != nil {
		return nil, errors.New("GraphQL: NOT_FOUND on .github yet a .github answer")
	}
	return &p, nil
}

// Repo is what one repository node says about its Renovate config.
type Repo struct {
	Name          string
	Archived      bool
	Fork          bool
	DefaultBranch string // only when the query was built withHead
	Head          string // oid of the default branch's head, likewise
	Path          string // the first candidate file present; "" when there is none
	Text          string
	Kind          Kind
	Entry         string // the first extends entry that duplicates the inherited preset
	Truncated     bool   // the file is truncated or binary: unread
	NoWorkflow    bool   // .github/workflows holds no *.yml/*.yaml: no CI, and the duplicate matches nothing
	Err           error  // Classify could not read the file (not strict JSON, ...)
}

// ParseRepo reads one node of the query. The first candidate file present is
// the one Renovate uses, so it is the only one judged.
func ParseRepo(n map[string]json.RawMessage, in Inherited) Repo {
	var r Repo
	_ = json.Unmarshal(n["name"], &r.Name)
	_ = json.Unmarshal(n["isArchived"], &r.Archived)
	_ = json.Unmarshal(n["isFork"], &r.Fork)
	var ref *struct {
		Name   string `json:"name"`
		Target struct {
			Oid string `json:"oid"`
		} `json:"target"`
	}
	if json.Unmarshal(n["defaultBranchRef"], &ref) == nil && ref != nil {
		r.DefaultBranch, r.Head = ref.Name, ref.Target.Oid
	}
	wf, asked := n["wf"]
	r.NoWorkflow = !hasWorkflow(wf, asked)
	for i, path := range Candidates {
		var b *Blob
		if json.Unmarshal(n[fmt.Sprintf("f%d", i)], &b) != nil || b == nil {
			continue // absent (null) -- or a key the answer lacks, which decodes to nil too
		}
		r.Path = path
		if b.IsTruncated || b.Text == nil {
			r.Truncated = true
			return r
		}
		r.Text = *b.Text
		r.Kind, r.Entry, r.Err = Classify(r.Text, in)
		return r
	}
	return r
}
