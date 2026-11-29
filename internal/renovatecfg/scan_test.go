package renovatecfg

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// Renovate's configFileNames on GitHub: lib/config/app-strings.ts lines 6-15
// (brace expansion of {,c,5}) minus the .gitlab/ files (lines 27-38).
func TestCandidatesAreRenovatesOrderOnGitHub(t *testing.T) {
	want := []string{
		"renovate.json", "renovate.jsonc", "renovate.json5",
		".github/renovate.json", ".github/renovate.jsonc", ".github/renovate.json5",
		".renovaterc", ".renovaterc.json", ".renovaterc.jsonc", ".renovaterc.json5",
	}
	if !reflect.DeepEqual(Candidates, want) {
		t.Errorf("Candidates = %v\nwant       %v", Candidates, want)
	}
}

func TestBuildQuery(t *testing.T) {
	plain, head := BuildQuery(false), BuildQuery(true)
	if strings.Contains(plain, "defaultBranchRef") || !strings.Contains(head, "defaultBranchRef { name target { oid } }") {
		t.Error("defaultBranchRef belongs to the writing command's query only")
	}
	for _, q := range []string{plain, head} {
		for i, p := range Candidates {
			if !strings.Contains(q, fmt.Sprintf("f%d: object(expression: \"HEAD:%s\")", i, p)) {
				t.Errorf("query lacks %s", p)
			}
		}
		if !strings.Contains(q, `"HEAD:config.js"`) || !strings.Contains(q, "$first: Int!") || !strings.Contains(q, "first: $first") {
			t.Errorf("query: %s", q)
		}
	}
}

func TestGatewayGaveUp(t *testing.T) {
	for msg, want := range map[string]bool{"HTTP 502: bad": true, "gh: HTTP 504": true, "HTTP 500": false, "HTTP 5020": true, "timeout": false} {
		if got := GatewayGaveUp(errors.New(msg)); got != want {
			t.Errorf("%q: %v", msg, got)
		}
	}
}

func TestFetchShrinking(t *testing.T) {
	var sizes []int
	fetch := func(org, cursor string, first int) ([]byte, error) {
		sizes = append(sizes, first)
		if first > 25 {
			return nil, errors.New("HTTP 502: Bad Gateway")
		}
		return []byte("ok"), nil
	}
	size := PageSize
	var out bytes.Buffer
	b, err := FetchShrinking(fetch, "acme", "CUR", &size, &out)
	if err != nil || string(b) != "ok" || size != 25 || fmt.Sprint(sizes) != "[100 50 25]" {
		t.Fatalf("%q %v size %d sizes %v", b, err, size, sizes)
	}
	if strings.Count(out.String(), "page size halved") != 2 {
		t.Errorf("each halving is printed: %q", out.String())
	}
	// A page of one that still fails is the answer.
	size, sizes = 2, nil
	if _, err := FetchShrinking(func(_, _ string, n int) ([]byte, error) {
		sizes = append(sizes, n)
		return nil, errors.New("HTTP 504")
	}, "acme", "", &size, &out); err == nil || fmt.Sprint(sizes) != "[2 1]" {
		t.Fatalf("%v %v", err, sizes)
	}
	// Any other failure is returned at once.
	calls := 0
	size = 100
	if _, err := FetchShrinking(func(_, _ string, _ int) ([]byte, error) { calls++; return nil, errors.New("boom") }, "a", "", &size, &out); err == nil || calls != 1 || size != 100 {
		t.Fatalf("%v calls %d size %d", err, calls, size)
	}
}

func TestDecodePage(t *testing.T) {
	good := `{"data":{"organization":{"cfg":null,"repositories":{"pageInfo":{"hasNextPage":true,"endCursor":"C"},"nodes":[{"name":"a"}]}}}}`
	p, err := DecodePage([]byte(good))
	if err != nil || p.NoGithub || len(p.Data.Organization.Repositories.Nodes) != 1 || p.Data.Organization.Repositories.PageInfo.EndCursor != "C" {
		t.Fatalf("%+v %v", p, err)
	}
	notFound := `{"type":"NOT_FOUND","path":["organization","cfg"],"message":"no"}`
	p, err = DecodePage([]byte(`{"errors":[` + notFound + `],"data":{"organization":{"cfg":null,"repositories":{"nodes":[]}}}}`))
	if err != nil || !p.NoGithub {
		t.Fatalf("the tolerated error: %+v %v", p, err)
	}
	for name, body := range map[string]string{
		"not json":      `<html>`,
		"other error":   `{"errors":[{"type":"FORBIDDEN","path":["organization","cfg"],"message":"nope"}],"data":{"organization":{}}}`,
		"wrong path":    `{"errors":[{"type":"NOT_FOUND","path":["organization","x"],"message":"no"}],"data":{"organization":{}}}`,
		"longer path":   `{"errors":[{"type":"NOT_FOUND","path":["organization","cfg","object"],"message":"no"}],"data":{"organization":{}}}`,
		"no org":        `{"data":{"organization":null}}`,
		"answer anyway": `{"errors":[` + notFound + `],"data":{"organization":{"cfg":{"object":null},"repositories":{"nodes":[]}}}}`,
	} {
		if _, err := DecodePage([]byte(body)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func node(t *testing.T, v map[string]any) map[string]json.RawMessage {
	t.Helper()
	b, _ := json.Marshal(v)
	var n map[string]json.RawMessage
	if err := json.Unmarshal(b, &n); err != nil {
		t.Fatal(err)
	}
	return n
}

func blobOf(text string, trunc bool) map[string]any {
	return map[string]any{"text": text, "isTruncated": trunc}
}

func TestParseRepo(t *testing.T) {
	stub := `{"extends":["github>acme/.github"]}`
	r := ParseRepo(node(t, map[string]any{
		"name": "a", "isArchived": true, "isFork": true,
		"defaultBranchRef": map[string]any{"name": "main", "target": map[string]any{"oid": "abc"}},
		"f0":               nil,
		"f2":               blobOf(stub, false),
		"f3":               blobOf("{}", false), // later than the first present: ignored
	}), acme)
	if r.Name != "a" || !r.Archived || !r.Fork || r.DefaultBranch != "main" || r.Head != "abc" ||
		r.Path != "renovate.json5" || r.Text != stub || r.Kind != Stub || r.Entry != "github>acme/.github" || r.Err != nil || r.Truncated {
		t.Fatalf("%+v", r)
	}
	if r := ParseRepo(node(t, map[string]any{"name": "b", "defaultBranchRef": nil}), acme); r.Path != "" || r.Head != "" || r.DefaultBranch != "" {
		t.Errorf("no file, no ref: %+v", r)
	}
	if r := ParseRepo(node(t, map[string]any{"name": "c", "f0": blobOf("", true)}), acme); !r.Truncated || r.Path != "renovate.json" {
		t.Errorf("truncated: %+v", r)
	}
	if r := ParseRepo(node(t, map[string]any{"name": "d", "f0": map[string]any{"text": nil, "isTruncated": false}}), acme); !r.Truncated {
		t.Errorf("binary (no text): %+v", r)
	}
	if r := ParseRepo(node(t, map[string]any{"name": "e", "f0": blobOf("{//", false)}), acme); r.Err == nil || r.Kind != None {
		t.Errorf("unparsable: %+v", r)
	}
}

func TestParseRepoNoWorkflow(t *testing.T) {
	yml := map[string]any{"entries": []map[string]string{{"name": "README.md"}, {"name": "ci.yaml"}}}
	for name, c := range map[string]struct {
		n    map[string]any
		want bool
	}{
		"not asked":      {map[string]any{"name": "a"}, false},
		"no directory":   {map[string]any{"name": "a", "wf": nil}, true},
		"empty tree":     {map[string]any{"name": "a", "wf": map[string]any{"entries": []any{}}}, true},
		"no yaml":        {map[string]any{"name": "a", "wf": map[string]any{"entries": []map[string]string{{"name": "x.md"}}}}, true},
		"a yaml entry":   {map[string]any{"name": "a", "wf": yml}, false},
		"a yml entry":    {map[string]any{"name": "a", "wf": map[string]any{"entries": []map[string]string{{"name": "ci.yml"}}}}, false},
		"wf is a string": {map[string]any{"name": "a", "wf": "x"}, true},
		"wf is a blob":   {map[string]any{"name": "a", "wf": map[string]any{}}, true},
		"truncated file": {map[string]any{"name": "a", "wf": nil, "f0": blobOf("", true)}, true},
	} {
		if r := ParseRepo(node(t, c.n), acme); r.NoWorkflow != c.want {
			t.Errorf("%s: NoWorkflow = %v", name, r.NoWorkflow)
		}
	}
	if q := BuildQuery(false); !strings.Contains(q, `wf: object(expression: "HEAD:.github/workflows") { ... on Tree { entries { name } } }`) {
		t.Errorf("query lacks the workflows alias: %s", q)
	}
}

func TestDecodePageNamesAnUnparsableAnswer(t *testing.T) {
	if _, err := DecodePage([]byte(`<html>`)); err == nil || !strings.Contains(err.Error(), "decoding the GraphQL answer") {
		t.Fatalf("%v", err)
	}
}
