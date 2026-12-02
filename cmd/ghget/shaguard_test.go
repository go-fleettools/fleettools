package main

import (
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
)

const realSHA = "23ab5ba467567bcb13f8a963720b35b009c058fd"

type fakeGH struct {
	mu    sync.Mutex
	paths []string
	// lie makes the commit lookup answer another sha than the one asked.
	lie string
	// status overrides the unknown-commit status (default 422).
	status int
}

func (g *fakeGH) handler(w http.ResponseWriter, q *http.Request) {
	g.mu.Lock()
	g.paths = append(g.paths, q.URL.Path)
	g.mu.Unlock()
	if x, ok := strings.CutPrefix(q.URL.Path, "/repos/o/r/commits/"); ok && !strings.Contains(x, "/") {
		switch {
		case g.lie != "":
			fmt.Fprintf(w, `{"sha":%q}`, g.lie)
		case len(x) >= 7 && strings.HasPrefix(realSHA, strings.ToLower(x)):
			fmt.Fprintf(w, `{"sha":%q}`, realSHA)
		default:
			st := g.status
			if st == 0 {
				st = 422
			}
			w.WriteHeader(st)
			fmt.Fprint(w, `{"message":"No commit found for SHA: `+x+`"}`)
		}
		return
	}
	if strings.HasSuffix(q.URL.Path, "/actions/runs") && q.URL.Query().Get("head_sha") != "" {
		// what GitHub does for ANY head_sha: a well-formed answer
		fmt.Fprint(w, `{"total_count":0,"workflow_runs":[]}`)
		return
	}
	fmt.Fprint(w, `{"ok":true}`)
}

func (g *fakeGH) count() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.paths)
}

func guardRun(t *testing.T, g *fakeGH, path string) (int, string, string) {
	t.Helper()
	s := newGuardServer(t, g)
	return do(t, "--base", s, "--token-file", tokFile(t, 0o600), path)
}

func newGuardServer(t *testing.T, g *fakeGH) string {
	t.Helper()
	resetResolved(t)
	s, _ := server(t, g.handler)
	return s.URL
}

func resetResolved(t *testing.T) {
	t.Helper()
	clear := func() {
		resolvedMu.Lock()
		resolved = map[string]string{}
		resolvedMu.Unlock()
	}
	clear()
	t.Cleanup(clear)
}

func TestShaGuardZeroPaddedPrefixRefused(t *testing.T) {
	g := &fakeGH{}
	padded := "23ab5ba" + strings.Repeat("0", 33)
	code, out, errs := guardRun(t, g, "repos/o/r/actions/runs?head_sha="+padded)
	if code != 10 || out != "" || !strings.Contains(errs, "unknown commit "+padded+" in o/r") {
		t.Fatalf("code %d out %q err %q", code, out, errs)
	}
	for _, p := range g.paths {
		if strings.HasSuffix(p, "/actions/runs") {
			t.Fatalf("the real request was sent after a refusal: %v", g.paths)
		}
	}
}

func TestShaGuardRealSHAOneExtraCall(t *testing.T) {
	g := &fakeGH{}
	code, out, errs := guardRun(t, g, "repos/o/r/actions/runs?head_sha="+realSHA)
	if code != 0 || !strings.Contains(out, "total_count") {
		t.Fatalf("code %d out %q err %q", code, out, errs)
	}
	want := []string{"/repos/o/r/commits/" + realSHA, "/repos/o/r/actions/runs"}
	if !reflect.DeepEqual(g.paths, want) {
		t.Fatalf("calls %v, want %v", g.paths, want)
	}
}

// A head_sha filter matches the FULL sha only: a short prefix that GitHub
// resolves still yields an empty list, so it is refused with the sha to use.
func TestShaGuardShortPrefixInFilterRefused(t *testing.T) {
	for _, key := range []string{"head_sha", "commit_sha", "sha"} {
		g := &fakeGH{}
		code, out, errs := guardRun(t, g, "repos/o/r/actions/runs?"+key+"=23ab5ba")
		if code != 10 || out != "" || !strings.Contains(errs, realSHA) || g.count() != 1 {
			t.Fatalf("%s: code %d out %q calls %v err %q", key, code, out, g.paths, errs)
		}
	}
}

func TestShaGuardNonHexFilterRefusedWithoutLookup(t *testing.T) {
	g := &fakeGH{}
	code, _, errs := guardRun(t, g, "repos/o/r/actions/runs?head_sha=main")
	if code != 10 || g.count() != 0 || !strings.Contains(errs, "not a sha") {
		t.Fatalf("code %d calls %v err %q", code, g.paths, errs)
	}
}

func TestShaGuardShaFilterOfCommitsMayBeARef(t *testing.T) {
	g := &fakeGH{}
	if code, _, errs := guardRun(t, g, "repos/o/r/commits?sha=main"); code != 0 || g.count() != 1 {
		t.Fatalf("code %d calls %v err %q", code, g.paths, errs)
	}
	g = &fakeGH{}
	if code, _, _ := guardRun(t, g, "repos/o/r/commits?sha="+"23ab5ba"+strings.Repeat("0", 33)); code != 10 {
		t.Fatalf("code %d calls %v", code, g.paths)
	}
	g = &fakeGH{}
	if code, _, _ := guardRun(t, g, "repos/o/r/deployments?sha="+realSHA); code != 0 || g.count() != 2 {
		t.Fatalf("code %d calls %v", code, g.paths)
	}
}

func TestShaGuardRefusedStatuses(t *testing.T) {
	g := &fakeGH{status: 422}
	code, _, errs := guardRun(t, g, "repos/o/r/actions/runs?head_sha="+strings.Repeat("d", 40))
	if code != 10 || !strings.Contains(errs, "(HTTP 422)") || g.count() != 1 {
		t.Fatalf("code %d calls %v err %q", code, g.paths, errs)
	}
	// a 404 is an absence, exit 3, never an unknown commit
	g = &fakeGH{status: 404}
	code, _, errs = guardRun(t, g, "repos/o/r/actions/runs?head_sha="+strings.Repeat("d", 40))
	if code != 3 || !strings.Contains(errs, "repository o/r or the commit") || g.count() != 1 {
		t.Fatalf("code %d calls %v err %q", code, g.paths, errs)
	}
}

func TestShaGuardMalformedQueryRefused(t *testing.T) {
	for _, q := range []string{"a=1;b=2", "head_sha=%zz", "per_page=1&x=a;b", "head_sha=" + realSHA + ";x"} {
		g := &fakeGH{}
		code, out, errs := guardRun(t, g, "repos/o/r/actions/runs?"+q)
		if code != 2 || out != "" || g.count() != 0 || !strings.Contains(errs, "does not parse") {
			t.Errorf("%q: code %d out %q calls %v err %q", q, code, out, g.paths, errs)
		}
	}
}

func TestShaGuardTooManyNamesRefused(t *testing.T) {
	q := ""
	for i := 0; i <= maxCommitNames; i++ {
		q += fmt.Sprintf("&head_sha=%040x", i+1)
	}
	g := &fakeGH{}
	code, _, errs := guardRun(t, g, "repos/o/r/actions/runs?x=1"+q)
	if code != 2 || g.count() != 0 || !strings.Contains(errs, "refusing more than") {
		t.Fatalf("code %d calls %v err %q", code, g.paths, errs)
	}
}

func TestShaGuardNonHexPathRefNotChecked(t *testing.T) {
	for _, p := range []string{"repos/o/r/commits/feature%2Ffoo/status", "repos/o/r/commits/main/check-runs", "repos/o/r/commits/feature/foo/status"} {
		g := &fakeGH{}
		if code, _, errs := guardRun(t, g, p); code != 0 || g.count() != 1 {
			t.Errorf("%s: code %d calls %v err %q", p, code, g.paths, errs)
		}
	}
}

func TestShaGuardStatusesSegment(t *testing.T) {
	g := &fakeGH{}
	code, _, _ := guardRun(t, g, "repos/o/r/statuses/"+"23ab5ba"+strings.Repeat("0", 33))
	if code != 10 || g.count() != 1 {
		t.Fatalf("code %d calls %v", code, g.paths)
	}
}

func TestShaGuardOtherStatusIsNotAnUnknownCommit(t *testing.T) {
	s, _ := server(t, func(w http.ResponseWriter, q *http.Request) {
		w.WriteHeader(500)
		fmt.Fprint(w, `{"message":"boom"}`)
	})
	resetResolved(t)
	code, _, errs := do(t, "--base", s.URL, "--token-file", tokFile(t, 0o600), "repos/o/r/actions/runs?head_sha=deadbeef")
	if code != 2 || strings.Contains(errs, "unknown commit") || !strings.Contains(errs, "HTTP 500: boom") {
		t.Fatalf("code %d %q", code, errs)
	}
}

func TestShaGuardLookupTransportError(t *testing.T) {
	s, _ := server(t, func(w http.ResponseWriter, q *http.Request) {})
	base := s.URL
	s.Close()
	resetResolved(t)
	code, out, errs := do(t, "--base", base, "--token-file", tokFile(t, 0o600), "repos/o/r/actions/runs?head_sha="+realSHA)
	if code != 2 || out != "" || !strings.Contains(errs, "/repos/o/r/commits/"+realSHA) {
		t.Fatalf("code %d out %q err %q", code, out, errs)
	}
}

func TestCommitRefsDeduplicates(t *testing.T) {
	_, _, rs, err := commitRefs("repos/o/r/commits/abcd/x?head_sha=abcd&head_sha=abcd&head_sha=def0")
	xs := names(rs)
	if err != nil || !reflect.DeepEqual(xs, []string{"abcd", "def0"}) || !rs[0].strict {
		t.Fatalf("%q %v %v", xs, rs, err)
	}
}

func names(rs []commitRef) []string {
	var xs []string
	for _, r := range rs {
		xs = append(xs, r.name)
	}
	return xs
}

func TestShaGuardResolvedToAnotherSHARefused(t *testing.T) {
	g := &fakeGH{lie: strings.Repeat("a", 40)}
	code, _, errs := guardRun(t, g, "repos/o/r/actions/runs?head_sha="+realSHA)
	if code != 10 || !strings.Contains(errs, "resolved it to "+strings.Repeat("a", 40)) {
		t.Fatalf("code %d %q", code, errs)
	}
	g = &fakeGH{lie: "nonsense"}
	code, _, errs = guardRun(t, g, "repos/o/r/commits/23ab5ba/check-runs")
	if code != 2 || !strings.Contains(errs, "no 40-hex sha") {
		t.Fatalf("code %d %q", code, errs)
	}
}

func TestShaGuardUppercaseSameSHAPasses(t *testing.T) {
	g := &fakeGH{lie: strings.ToUpper(realSHA)}
	code, _, errs := guardRun(t, g, "repos/o/r/actions/runs?head_sha="+realSHA)
	if code != 0 {
		t.Fatalf("code %d %q", code, errs)
	}
}

func TestShaGuardMemoised(t *testing.T) {
	g := &fakeGH{}
	s := newGuardServer(t, g)
	f := tokFile(t, 0o600)
	for i := 0; i < 3; i++ {
		if code, _, errs := do(t, "--base", s, "--token-file", f, "repos/o/r/actions/runs?head_sha="+realSHA); code != 0 {
			t.Fatalf("run %d: %d %q", i, code, errs)
		}
	}
	lookups := 0
	for _, p := range g.paths {
		if strings.HasPrefix(p, "/repos/o/r/commits/") {
			lookups++
		}
	}
	if lookups != 1 || g.count() != 4 {
		t.Fatalf("lookups %d, calls %v", lookups, g.paths)
	}
	// another name or another repository is another key
	if code, _, _ := do(t, "--base", s, "--token-file", f, "repos/o/r/commits/23ab5ba/check-runs"); code != 0 {
		t.Fatal("short path name refused")
	}
	if g.count() != 6 {
		t.Fatalf("a new name was not resolved once: %v", g.paths)
	}
}

func TestShaGuardRefusalIsNotMemoised(t *testing.T) {
	g := &fakeGH{}
	s := newGuardServer(t, g)
	f := tokFile(t, 0o600)
	for i := 0; i < 2; i++ {
		if code, _, _ := do(t, "--base", s, "--token-file", f, "repos/o/r/actions/runs?head_sha=deadbeef"); code != 10 {
			t.Fatalf("run %d: %d", i, code)
		}
	}
	if g.count() != 2 {
		t.Fatalf("calls %v", g.paths)
	}
}

func TestShaGuardCommitSegments(t *testing.T) {
	for _, tc := range []struct {
		path  string
		calls int // with a known sha
	}{
		{"repos/o/r/commits/" + realSHA, 1},                 // the lookup itself: not resolved twice
		{"repos/o/r/commits/" + realSHA + "/check-runs", 2}, // a segment under it
		{"repos/o/r/git/commits/" + realSHA, 1},             // the lookup itself
		{"repos/o/r/git/commits/" + realSHA + "/x", 2},      // hypothetical child
		{"repos/o/r/commits", 1},                            // the list
		{"orgs/o/repos?head_sha=" + realSHA, 1},             // not under repos/O/R
		{"repos/o/r/actions/runs", 1},                       // no commit named
		{"repos/o/r/actions/runs?head_sha=", 1},             // empty value names none
		{"repos/o/r/actions/runs?head_sha=" + realSHA + "&head_sha=" + strings.ToUpper(realSHA), 3}, // two names, two lookups
	} {
		g := &fakeGH{}
		if code, _, errs := guardRun(t, g, tc.path); code != 0 || g.count() != tc.calls {
			t.Errorf("%s: code %d calls %v err %q, want %d calls", tc.path, code, g.paths, errs, tc.calls)
		}
	}
}

func TestShaGuardUnknownSegmentRefused(t *testing.T) {
	g := &fakeGH{}
	code, out, errs := guardRun(t, g, "repos/o/r/commits/"+"23ab5ba"+strings.Repeat("0", 33)+"/check-runs")
	if code != 10 || out != "" || !strings.Contains(errs, "unknown commit") || g.count() != 1 {
		t.Fatalf("code %d out %q err %q calls %v", code, out, errs, g.paths)
	}
}

func TestCommitRefs(t *testing.T) {
	o, r, rs, err := commitRefs("/repos/a/b/actions/runs?head_sha=x%20y&per_page=1")
	if err != nil || o != "a" || r != "b" || !reflect.DeepEqual(names(rs), []string{"x y"}) || !rs[0].strict || rs[0].filter != "head_sha" {
		t.Fatalf("%q %q %v %v", o, r, rs, err)
	}
	// a ref with a slash, url-encoded or not, is GitHub's to resolve
	for _, p := range []string{"repos/a/b/commits/ab%2Fc/status", "repos/a/b/commits/feature/foo/status"} {
		if _, _, rs, err := commitRefs(p); err != nil || rs != nil {
			t.Errorf("%q: %v %v", p, rs, err)
		}
	}
	// an escaped hex name is unescaped before it is judged
	_, _, rs, _ = commitRefs("repos/a/b/commits/%61bcd/status")
	if !reflect.DeepEqual(names(rs), []string{"abcd"}) {
		t.Fatalf("%v", rs)
	}
	if _, _, rs, _ = commitRefs("repos/a/b/commits/%zzabcd/status"); rs != nil {
		t.Fatalf("%v", rs)
	}
	_, _, rs, _ = commitRefs("repos/a/b/commits/abcd/status")
	if len(rs) != 1 || rs[0].strict {
		t.Fatalf("%v", rs)
	}
	for _, p := range []string{"", "repos", "repos/a", "repos/a/b", "repos//b/commits/x/y", "repos/a//commits/x/y", "user"} {
		if _, _, rs, err := commitRefs(p); rs != nil || err != nil {
			t.Errorf("%q: %v %v", p, rs, err)
		}
	}
	for _, p := range []string{"repos/a/b/x?a;b", "repos/a/b/x?head_sha=%zz", "repos/a/b/x?x=a;b&head_sha=" + realSHA} {
		if _, _, _, err := commitRefs(p); err == nil {
			t.Errorf("%q: no error", p)
		}
	}
}

func FuzzCommitRefs(f *testing.F) {
	f.Add("repos/o/r/actions/runs?head_sha=abc")
	f.Add("repos/o/r/commits/x/y")
	f.Add("repos/o/r/git/commits/x/y?head_sha=%zz")
	f.Add("repos/o/r/actions/runs?a;b")
	f.Add("repos/o/r/actions/runs?x=a;b&head_sha=" + realSHA)
	f.Add("repos/o/r/actions/runs?head_sha=%zz")
	f.Add("repos/o/r/commits/feature/foo/status")
	f.Add("")
	f.Fuzz(func(t *testing.T, p string) {
		o, r, rs, err := commitRefs(p)
		if err != nil && rs != nil {
			t.Fatalf("names with an error: %v", rs)
		}
		if len(rs) > 0 && (o == "" || r == "") {
			t.Fatalf("names without a repository: %v", rs)
		}
		seen := map[string]bool{}
		for _, x := range rs {
			if x.name == "" || seen[x.name] {
				t.Fatalf("empty or repeated name in %v", rs)
			}
			seen[x.name] = true
		}
		// no request may go out for a commit name this function did not return
		_, rawQuery, _ := strings.Cut(strings.TrimPrefix(p, "/"), "?")
		if err == nil && o != "" {
			q, qerr := url.ParseQuery(rawQuery)
			if qerr != nil {
				t.Fatalf("parse error swallowed: %q", rawQuery)
			}
			for _, key := range []string{"head_sha", "commit_sha"} {
				for _, v := range q[key] {
					if v != "" && !seen[v] {
						t.Fatalf("%s=%q is not guarded in %q", key, v, p)
					}
				}
			}
		}
	})
}
