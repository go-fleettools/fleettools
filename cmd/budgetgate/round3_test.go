package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Round 3, HIGH: `func () chargeBytes(n int) {}` parses, and recvName read
// Recv.List[0]. A PreToolUse exit 2 blocks the tool: a hook that cannot judge
// must exit 0 with no decision.
func TestAReceiverlessMethodDoesNotCrashTheReader(t *testing.T) {
	if fs := scan(t, "norecv", RulePerItem, RuleChargeAfter, RuleNoAmplTest); len(fs) != 0 {
		t.Fatalf("findings in a package with no receiver: %v", fs)
	}
	repo := repoWith(t, map[string]string{"a/a.go": readTestdata(t, "norecv/n.go")})
	var out, errOut strings.Builder
	if code := hookMode(&out, &errOut, strings.NewReader(hookJSON(t, repo, "git push"))); code != 0 || out.Len() != 0 {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out.String(), errOut.String())
	}
}

func TestAPanicInTheHookIsANoticeAndExitZero(t *testing.T) {
	repo := repoWith(t, map[string]string{"a/a.go": "package a\n"})

	oldScan, oldJudge := scanRev, judgeFn
	defer func() { scanRev, judgeFn = oldScan, oldJudge }()

	// a reader that panics in one package: that package is NOT JUDGED
	scanRev = func(string, string, string, Options) ([]Finding, error) { panic("boom") }
	var out, errOut strings.Builder
	if code := hookMode(&out, &errOut, strings.NewReader(hookJSON(t, repo, "git push"))); code != 0 || out.Len() != 0 ||
		!strings.Contains(errOut.String(), "NOT JUDGED package a") || !strings.Contains(errOut.String(), "boom") {
		t.Fatalf("package panic: exit %d, stdout %q, stderr %q", code, out.String(), errOut.String())
	}

	// a panic anywhere else in the hook: caught at the top
	scanRev = oldScan
	judgeFn = func(string, string, bool) (string, string) { panic("kaboom") }
	out.Reset()
	errOut.Reset()
	if code := hookMode(&out, &errOut, strings.NewReader(hookJSON(t, repo, "git push"))); code != 0 || out.Len() != 0 ||
		!strings.Contains(errOut.String(), "NOT JUDGED") || !strings.Contains(errOut.String(), "kaboom") {
		t.Fatalf("hook panic: exit %d, stdout %q, stderr %q", code, out.String(), errOut.String())
	}
}

func TestRecvNameOfAMalformedDeclaration(t *testing.T) {
	p, err := loadFrom("d", memSource{"a.go": "package a\n\nfunc () f() {}\n\nfunc (x) g() {}\n"})
	if err != nil || p == nil {
		t.Fatalf("%v %v", p, err)
	}
}

func writeFile(root, name, body string) error {
	p := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, []byte(body), 0o644)
}

func TestRecvNameGuardsAnEmptyReceiverList(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "x.go", "package p\nfunc () f() {}\nfunc (t *T) g() {}\nfunc h() {}\n", 0)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"", "T", ""} {
		if got := recvName(f.Decls[i].(*ast.FuncDecl)); got != want {
			t.Errorf("decl %d: %q, want %q", i, got, want)
		}
	}
}

func TestEachNotJudgedNoticeSaysWhy(t *testing.T) {
	repo := repoWith(t, map[string]string{"a/a.go": "package a\n"})
	if _, n := judgeRef(repo, "nosuch", false); !strings.Contains(n, "is not a commit here") {
		t.Errorf("unknown ref: %q", n)
	}
	if _, n := judgeRef(repo, "-x", false); !strings.Contains(n, "is not a commit here") {
		t.Errorf("option-like ref: %q", n)
	}
	if _, err := gitIn(repo, "update-ref", "-d", "refs/remotes/origin/main"); err != nil {
		t.Fatal(err)
	}
	if _, n := judgeRef(repo, "HEAD", false); !strings.Contains(n, "no origin/HEAD, origin/main or origin/master") {
		t.Errorf("no base: %q", n)
	}
	// a push of a tag-only remote form
	refs, why := pushRefs([]string{"--tags", "origin"})
	if refs != nil || why == "" {
		t.Errorf("--tags origin: %v %q", refs, why)
	}
	refs, why = pushRefs(nil)
	if len(refs) != 1 || refs[0] != "HEAD" || why != "" {
		t.Errorf("bare: %v %q", refs, why)
	}
}

type memSource map[string]string

func (m memSource) goFiles() ([]string, error) {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out, nil
}
func (m memSource) read(n string) ([]byte, error) { return []byte(m[n]), nil }

// Round 3, 2: a cursor checked against the input is not a budget.
func TestALexerWithABoundsCheckIsNotABudget(t *testing.T) {
	if fs := scan(t, "lex2", RulePerItem); len(fs) != 0 {
		t.Fatalf("a bounds check was read as a budget: %v", fs)
	}
}

// Round 3, 5: V6 through mutual recursion is refused, not warned.
func TestMutualRecursionIsRefused(t *testing.T) {
	fs := scan(t, "mutual", RulePerItem)
	refused := 0
	for _, f := range fs {
		if !f.Warn {
			refused++
		}
	}
	if refused == 0 {
		t.Fatalf("a budget made on each turn of f -> g -> f was not refused: %v", fs)
	}
}

// Round 3, 3: the refs a push sends, and the cases that cannot be located.
func TestAPushIsJudgedOnTheRefsItSends(t *testing.T) {
	for _, tc := range []struct {
		cmd  string
		refs string
		why  bool
	}{
		{"git push", "HEAD", false},
		{"git push origin", "HEAD", false},
		{"git push origin feature", "feature", false},
		{"git push -u origin feature", "feature", false},
		{"git push origin a b", "a,b", false},
		{"git push origin src:dst", "src", false},
		{"git push origin +src:dst", "src", false},
		{"git push origin HEAD:refs/heads/x", "HEAD", false},
		{"git push origin :gone", "", false},
		{"git push --delete origin gone", "", false},
		{"git push origin --force-with-lease feature", "feature", false},
		{"git push -o ci.skip origin feature", "feature", false},
		{"git push --repo r origin feature", "feature", false},
		{"git push origin feature > out.txt", "feature", false},
		{"git push 2>&1", "HEAD", false},
		{"git push --all", "", true},
		{"git push --mirror", "", true},
		{"git push --tags", "", true},
		{"git push origin $b", "", true},
		{"git push origin refs/heads/*:refs/heads/*", "", true},
		{"gitpush -u origin feature", "feature", false},
		{"pushd /x && git push", "HEAD", true},
		{"popd; git push", "HEAD", true},
		{"cd - && git push", "HEAD", true},
		{"cd $d && git push", "HEAD", true},
		{"git -C $d push", "HEAD", true},
		{"cd /x && git push origin feature", "feature", false},
	} {
		ps, _ := pushes(tc.cmd, "/w")
		if len(ps) != 1 {
			t.Errorf("%q: %v", tc.cmd, ps)
			continue
		}
		got := strings.Join(ps[0].refs, ",")
		if tc.why {
			got = tc.refs // not judged: the refs are not read
		}
		if got != tc.refs || (ps[0].why != "") != tc.why {
			t.Errorf("%q: refs %q why %q, want %q why=%v", tc.cmd, got, ps[0].why, tc.refs, tc.why)
		}
	}
}

func TestThePushedBranchIsJudgedNotHEAD(t *testing.T) {
	bad := readTestdata(t, "loop/loop.go")
	clean := "package a\n\nfunc F() {}\n"
	repo := repoWith(t, map[string]string{"a/a.go": bad}) // HEAD is on main with the bad commit
	git := func(args ...string) {
		t.Helper()
		if _, err := gitIn(repo, append([]string{"-c", "user.name=t", "-c", "user.email=t@t"}, args...)...); err != nil {
			t.Fatal(err)
		}
	}
	git("branch", "bad")
	git("reset", "-q", "--hard", "HEAD~1")
	git("checkout", "-q", "-b", "feature")
	if err := writeFile(repo, "a/a.go", clean); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("commit", "-q", "-m", "clean")
	// HEAD (feature) is clean; the branch `bad` is not.
	for _, tc := range []struct {
		cmd  string
		deny bool
		note string
	}{
		{"git push", false, ""},
		{"git push origin feature", false, ""},
		{"git push origin bad", true, ""},
		{"git push origin bad:other", true, ""},
		{"git push origin feature bad", true, ""},
		{"git push origin HEAD:bad", false, ""},
		{"git push origin nosuch", false, "NOT JUDGED"},
		{"git push origin $b", false, "NOT JUDGED"},
		{"pushd " + repo + " && git push origin bad", false, "NOT JUDGED"},
	} {
		var out, errOut strings.Builder
		code := hookMode(&out, &errOut, strings.NewReader(hookJSON(t, repo, tc.cmd)))
		if code != 0 || strings.Contains(out.String(), `"deny"`) != tc.deny || (tc.note != "" && !strings.Contains(errOut.String(), tc.note)) {
			t.Errorf("%q: exit %d deny=%v want %v; stdout %q stderr %q", tc.cmd, code, strings.Contains(out.String(), `"deny"`), tc.deny, out.String(), errOut.String())
		}
	}
}

// Round 3, 6: git quotes a non-ASCII path unless asked for -z.
func TestANonASCIIFileNameIsRead(t *testing.T) {
	bad := readTestdata(t, "loop/loop.go")
	repo := repoWith(t, map[string]string{"é/é.go": bad})
	fs, err := ScanRev(repo, "HEAD", "é", Options{Rules: map[string]bool{RulePerItem: true}})
	if err != nil || len(fs) == 0 {
		t.Fatalf("a package whose directory and file are not ASCII was skipped: %v %v", fs, err)
	}
	if r, _ := judge(repo, false); !strings.Contains(r, "one budget per item") {
		t.Fatalf("the hook did not list or read it: %q", r)
	}
}
