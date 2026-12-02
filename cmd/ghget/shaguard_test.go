package main

import (
	"fmt"
	"net/http"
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
		case len(x) >= 7 && strings.HasPrefix(realSHA, x):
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
		resolved = map[string]bool{}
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

func TestShaGuardShortPrefixResolvedByGitHub(t *testing.T) {
	g := &fakeGH{}
	code, _, errs := guardRun(t, g, "repos/o/r/actions/runs?head_sha=23ab5ba")
	if code != 0 || g.count() != 2 {
		t.Fatalf("code %d calls %v err %q", code, g.paths, errs)
	}
}

func TestShaGuardRefusedStatuses(t *testing.T) {
	for _, st := range []int{404, 422} {
		g := &fakeGH{status: st}
		code, _, errs := guardRun(t, g, "repos/o/r/actions/runs?head_sha=deadbeef")
		if code != 10 || !strings.Contains(errs, fmt.Sprintf("(HTTP %d)", st)) || g.count() != 1 {
			t.Fatalf("status %d: code %d calls %v err %q", st, code, g.paths, errs)
		}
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
	_, _, xs := commitRefs("repos/o/r/commits/abc/x?head_sha=abc&head_sha=abc&head_sha=def")
	if !reflect.DeepEqual(xs, []string{"abc", "def"}) {
		t.Fatalf("%q", xs)
	}
}

func TestShaGuardResolvedToAnotherSHARefused(t *testing.T) {
	g := &fakeGH{lie: strings.Repeat("a", 40)}
	code, _, errs := guardRun(t, g, "repos/o/r/actions/runs?head_sha="+realSHA)
	if code != 10 || !strings.Contains(errs, "resolved it to "+strings.Repeat("a", 40)) {
		t.Fatalf("code %d %q", code, errs)
	}
	g = &fakeGH{lie: "nonsense"}
	code, _, errs = guardRun(t, g, "repos/o/r/actions/runs?head_sha=23ab5ba")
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
	if code, _, _ := do(t, "--base", s, "--token-file", f, "repos/o/r/actions/runs?head_sha=23ab5ba"); code != 0 {
		t.Fatal("short name refused")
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
		{"repos/o/r/commits/" + realSHA, 1},                                     // the lookup itself: not resolved twice
		{"repos/o/r/commits/" + realSHA + "/check-runs", 2},                     // a segment under it
		{"repos/o/r/git/commits/" + realSHA, 1},                                 // the lookup itself
		{"repos/o/r/git/commits/" + realSHA + "/x", 2},                          // hypothetical child
		{"repos/o/r/commits", 1},                                                // the list
		{"orgs/o/repos?head_sha=" + realSHA, 1},                                 // not under repos/O/R
		{"repos/o/r/actions/runs", 1},                                           // no commit named
		{"repos/o/r/actions/runs?head_sha=", 1},                                 // empty value names none
		{"repos/o/r/actions/runs?head_sha=" + realSHA + "&head_sha=23ab5ba", 3}, // two names, two lookups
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
	o, r, xs := commitRefs("/repos/a/b/actions/runs?head_sha=x%20y&per_page=1")
	if o != "a" || r != "b" || !reflect.DeepEqual(xs, []string{"x y"}) {
		t.Fatalf("%q %q %q", o, r, xs)
	}
	_, _, xs = commitRefs("repos/a/b/commits/ab%2Fc/status")
	if !reflect.DeepEqual(xs, []string{"ab/c"}) {
		t.Fatalf("%q", xs)
	}
	for _, p := range []string{"", "repos", "repos/a", "repos/a/b", "repos//b/commits/x/y", "repos/a//commits/x/y", "user"} {
		if _, _, xs := commitRefs(p); xs != nil {
			t.Errorf("%q: %q", p, xs)
		}
	}
}

func FuzzCommitRefs(f *testing.F) {
	f.Add("repos/o/r/actions/runs?head_sha=abc")
	f.Add("repos/o/r/commits/x/y")
	f.Add("repos/o/r/git/commits/x/y?head_sha=%zz")
	f.Add("")
	f.Fuzz(func(t *testing.T, p string) {
		o, r, xs := commitRefs(p)
		if len(xs) > 0 && (o == "" || r == "") {
			t.Fatalf("names without a repository: %q", xs)
		}
		seen := map[string]bool{}
		for _, x := range xs {
			if x == "" || seen[x] {
				t.Fatalf("empty or repeated name in %q", xs)
			}
			seen[x] = true
		}
	})
}
