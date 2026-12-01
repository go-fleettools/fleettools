package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// lineOf finds the line of the first occurrence of needle in a file, so a test
// names the code it means and not a number an edit will move.
func lineOf(t *testing.T, file, needle string) int {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	for i, l := range strings.Split(string(b), "\n") {
		if strings.Contains(l, needle) {
			return i + 1
		}
	}
	t.Fatalf("%s: %q not found", file, needle)
	return 0
}

func scan(t *testing.T, dir string, rules ...string) []Finding {
	t.Helper()
	sel := map[string]bool{}
	for _, r := range rules {
		sel[r] = true
	}
	fs, err := Scan(filepath.Join("testdata", dir), Options{Rules: sel})
	if err != nil {
		t.Fatal(err)
	}
	return fs
}

func wantLines(t *testing.T, dir string, got []Finding, file string, needles ...string) {
	t.Helper()
	path := filepath.Join("testdata", dir, file)
	want := map[int]bool{}
	for _, n := range needles {
		want[lineOf(t, path, n)] = true
	}
	if len(got) != len(want) {
		t.Fatalf("%s: %d findings, want %d: %v", dir, len(got), len(want), got)
	}
	for _, f := range got {
		if !want[f.Line] {
			t.Errorf("%s: unexpected finding %v", dir, f)
		}
	}
}

func TestPerItemLoopClosureAndLimitsCarrier(t *testing.T) {
	got := scan(t, "loop", RulePerItem)
	wantLines(t, "loop", got, "loop.go", "// site 1", "// site 2", "// site 3", "// site 4")
	for _, f := range got {
		if f.Rule != RulePerItem || !strings.Contains(f.Msg, "one budget per item") {
			t.Errorf("message does not say the rule: %v", f)
		}
	}
}

func TestPerItemReachFollowsAFunctionALoopCalls(t *testing.T) {
	got := scan(t, "reach", RulePerItem)
	wantLines(t, "reach", got, "reach.go", "ev := evaluator{}", "// site: the constructor call")
	var reach Finding
	for _, f := range got {
		if strings.Contains(f.Msg, "called from a loop") {
			reach = f
		}
	}
	if !strings.Contains(reach.Msg, "reach.go:") {
		t.Errorf("the reach finding does not name the loop that calls it: %v", got)
	}
}

func TestQuietOnThreadedCountersEntriesWaiversAndOnce(t *testing.T) {
	if got := scan(t, "quiet", RulePerItem, RuleChargeAfter); len(got) != 0 {
		t.Fatalf("false positives: %v", got)
	}
}

func TestChargeAfterTheWork(t *testing.T) {
	got := scan(t, "charge", RuleChargeAfter)
	wantLines(t, "charge", got, "charge.go", "// site: allocated", "// site 2")
}

func TestPackageWithABudgetNeedsAnAmplificationTest(t *testing.T) {
	got := scan(t, "notest", RuleNoAmplTest)
	if len(got) != 1 || got[0].Rule != RuleNoAmplTest || !strings.Contains(got[0].Msg, "Limits") {
		t.Fatalf("want one no-ampl-test finding naming Limits, got %v", got)
	}
	if got := scan(t, "withtest", RuleNoAmplTest); len(got) != 0 {
		t.Fatalf("a package with the test was refused: %v", got)
	}
	if got := scan(t, "loop", RuleNoAmplTest); len(got) != 1 {
		t.Fatalf("loop has budgets and no test: %v", got)
	}
}

func TestAmplificationShapeNeedsSmallInput(t *testing.T) {
	for _, tc := range []struct {
		name, src string
		want      bool
	}{
		{"small", `package p; func TestBound(t *testing.T){ in := strings.Repeat("a", 1<<10); err := f(in); if err == nil { t.Fatal() } }`, true},
		{"huge input is not an amplification", `package p; func TestBound(t *testing.T){ in := strings.Repeat("a", 1<<30); err := f(in); if err == nil { t.Fatal() } }`, false},
		{"no refusal asserted", `package p; func TestBound(t *testing.T){ in := strings.Repeat("a", 10); f(in) }`, false},
		{"no bound named", `package p; func TestX(t *testing.T){ in := strings.Repeat("a", 10); err := f(in); if err == nil { t.Fatal() } }`, false},
	} {
		f, err := parser.ParseFile(token.NewFileSet(), "x.go", tc.src, 0)
		if err != nil {
			t.Fatal(err)
		}
		p := f.Decls[0].(*ast.FuncDecl)
		if got := amplificationShape(p); got != tc.want {
			t.Errorf("%s: shape = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestRunExitStatusAndOutput(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"--rules", "per-item", "testdata/loop"}, &out, &errOut); code != 1 {
		t.Fatalf("exit %d, want 1; %s %s", code, out.String(), errOut.String())
	}
	if !strings.Contains(out.String(), "4 finding(s)") {
		t.Errorf("summary missing: %s", out.String())
	}
	out.Reset()
	if code := run([]string{"--rules", "per-item", "testdata/quiet"}, &out, &errOut); code != 0 {
		t.Fatalf("exit %d on a clean package: %s", code, out.String())
	}
	out.Reset()
	errOut.Reset()
	if code := run([]string{"testdata/nowhere"}, &out, &errOut); code != 2 {
		t.Fatalf("an unreadable path exited %d; it is not a pass and not a finding", code)
	}
	if got := out.String() + errOut.String(); strings.Contains(got, "NOT the same as nothing found") || !strings.Contains(got, "nowhere") {
		t.Fatalf("a missing directory must report the read error, not an empty listing: %q", got)
	}
	if code := run([]string{"--rules", "bogus", "testdata/loop"}, &out, &errOut); code == 0 {
		t.Fatal("an unknown rule was accepted")
	}
}

func TestHookReadsPushesAndAllowsWhatItCannotRead(t *testing.T) {
	if _, ok, men := readPush("cd /x/y && gitpush -u origin b", "/w"); ok || !men {
		t.Fatalf("a cd is not a certain push: %v %v", ok, men)
	}
	p, ok, _ := readPush("gitpush -u origin b", "/w")
	if !ok || p.dir != "/w" || p.skip != "" || p.skipBad || strings.Join(p.refs, ",") != "b" {
		t.Fatalf("push = %+v %v", p, ok)
	}
	p, ok, _ = readPush("BUDGETGATE_SKIP=release-fix git push", "/w")
	if !ok || p.dir != "/w" || p.skip != "release-fix" || p.skipBad {
		t.Fatalf("push = %+v %v", p, ok)
	}
	// 1, an empty value and a repeated waiver without a reason waive nothing.
	for _, c := range []string{"BUDGETGATE_SKIP=1 git push", "BUDGETGATE_SKIP= git push", "BUDGETGATE_SKIP=release-fix BUDGETGATE_SKIP=1 git push"} {
		p, ok, _ = readPush(c, "/w")
		if !ok || !p.skipBad || p.skip != "" {
			t.Errorf("%q: push = %+v %v", c, p, ok)
		}
	}
	if _, ok, men := readPush("go test ./...", "/w"); ok || men {
		t.Fatalf("a test run read as a push: %v %v", ok, men)
	}
	for _, in := range []string{"not json", `{"tool_name":"Read"}`, `{"tool_name":"Bash","cwd":"/nonexistent","tool_input":{"command":"gitpush"}}`} {
		var out, errOut bytes.Buffer
		if code := callHook(&out, &errOut, strings.NewReader(in)); code != 0 {
			t.Fatalf("hook exited %d on %q", code, in)
		}
		if strings.Contains(out.String(), `"deny"`) {
			t.Fatalf("hook refused what it could not read: %s", out.String())
		}
	}
}

func TestHookDeniesAPushThatTouchesABadPackage(t *testing.T) {
	repo := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		if _, err := gitIn(repo, append([]string{"-c", "user.name=t", "-c", "user.email=t@t"}, args...)...); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "a.go"), []byte("package a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("commit", "-q", "-m", "base")
	git("update-ref", "refs/remotes/origin/main", "HEAD")
	src, err := os.ReadFile("testdata/loop/loop.go")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "a.go"), src, 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("commit", "-q", "-m", "bad")

	body := func(cmd string) string {
		b, _ := json.Marshal(map[string]any{"tool_name": "Bash", "cwd": repo, "tool_input": map[string]string{"command": cmd}})
		return string(b)
	}
	var out, errOut bytes.Buffer
	callHook(&out, &errOut, strings.NewReader(body("gitpush origin main")))
	if !strings.Contains(out.String(), `"deny"`) || !strings.Contains(out.String(), "one budget per item") {
		t.Fatalf("a push of a bad package was not refused: %s", out.String())
	}
	out.Reset()
	errOut.Reset()
	callHook(&out, &errOut, strings.NewReader(body("BUDGETGATE_SKIP=ship-it gitpush origin main")))
	if out.Len() != 0 || !strings.Contains(errOut.String(), "WAIVED") {
		t.Fatalf("the waiver was not honoured and shown on stderr, with no decision: %q %q", out.String(), errOut.String())
	}
}

func TestFindingsAreSortedByFileThenLine(t *testing.T) {
	got := scan(t, "two", RulePerItem)
	if len(got) != 3 {
		t.Fatalf("want 3 findings, got %v", got)
	}
	if !strings.HasSuffix(got[0].File, "a.go") || !strings.HasSuffix(got[1].File, "a.go") || !strings.HasSuffix(got[2].File, "b.go") || got[0].Line >= got[1].Line {
		t.Fatalf("not sorted by file then line: %v", got)
	}
}

func TestFindingStringHidesALineItDoesNotHave(t *testing.T) {
	if s := (Finding{Rule: "r", File: "d", Msg: "m"}).String(); strings.Contains(s, ":0") {
		t.Fatalf("a package finding printed a line 0: %s", s)
	}
	if s := (Finding{Rule: "r", File: "f.go", Line: 7, Msg: "m"}).String(); !strings.Contains(s, "f.go:7:") {
		t.Fatalf("a line finding lost its line: %s", s)
	}
}

func TestPackageWithoutABudgetNeedsNoTest(t *testing.T) {
	if got := scan(t, "plain", RuleNoAmplTest); len(got) != 0 {
		t.Fatalf("a package with no budget was refused: %v", got)
	}
}

func TestUnreadableInputIsAnErrorNotAPass(t *testing.T) {
	if _, err := Scan(filepath.Join("testdata", "nowhere"), Options{Rules: AllRules()}); err == nil {
		t.Fatal("a missing directory read as clean")
	}
	broken := brokenDir(t)
	if _, err := Scan(broken, Options{Rules: AllRules()}); err == nil {
		t.Fatal("a file that does not parse read as clean")
	}
	var out, errOut bytes.Buffer
	if code := run([]string{broken}, &out, &errOut); code != 2 {
		t.Fatalf("a package that does not parse exited %d, want 2", code)
	}
	out.Reset()
	if code := run([]string{"testdata/nogo"}, &out, &errOut); code != 2 || !strings.Contains(out.String()+errOut.String(), "NOT the same as nothing found") {
		t.Fatalf("a directory with no Go exited %d: %s %s", code, out.String(), errOut.String())
	}
}

func TestPackageDirsSkipWhatTheGoToolDoesNotBuild(t *testing.T) {
	dirs, err := packageDirs("testdata")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range dirs {
		for _, bad := range []string{"vendor", ".dot", "_skip"} {
			if strings.Contains(d, string(filepath.Separator)+bad) {
				t.Errorf("walked into %s", d)
			}
		}
	}
	if len(dirs) < 5 {
		t.Fatalf("too few directories: %v", dirs)
	}
}

func TestRulesParse(t *testing.T) {
	all, err := parseRules("")
	if err != nil || len(all) != 3 {
		t.Fatalf("default rules = %v %v", all, err)
	}
	one, err := parseRules(" per-item , charge-after")
	if err != nil || len(one) != 2 || !one[RulePerItem] || !one[RuleChargeAfter] {
		t.Fatalf("selected rules = %v %v", one, err)
	}
}

func TestHookFlagReachesTheHook(t *testing.T) {
	c := RootCmd()
	var out, errOut bytes.Buffer
	c.SetOut(&out)
	c.SetErr(&errOut)
	c.SetIn(strings.NewReader("not json"))
	c.SetArgs([]string{"--hook"})
	if err := c.Execute(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "could not decode") || errOut.Len() != 0 {
		t.Fatalf("--hook did not read stdin: %q %q", out.String(), errOut.String())
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, os.ErrClosed }

func TestHookSaysWhyItAllowed(t *testing.T) {
	var out, errOut bytes.Buffer
	callHook(&out, &errOut, failingReader{})
	if !strings.Contains(errOut.String(), "could not read") || out.Len() != 0 {
		t.Fatalf("an unreadable payload: %q %q", out.String(), errOut.String())
	}
	errOut.Reset()
	callHook(&out, &errOut, strings.NewReader("{"))
	if !strings.Contains(errOut.String(), "could not decode") {
		t.Fatalf("an undecodable payload: %q", errOut.String())
	}
}

func TestHookJudgesOnlyBashAndOnlyWhatItCanRead(t *testing.T) {
	// not a repository
	if r, n := judge(t.TempDir(), ""); r != "" || !strings.Contains(n, "NOT JUDGED") {
		t.Fatalf("a non-repository was judged: %q %q", r, n)
	}
	// a repository with no origin to measure the range from
	repo := t.TempDir()
	if _, err := gitIn(repo, "init", "-q", "-b", "main"); err != nil {
		t.Fatal(err)
	}
	if r, n := judge(repo, ""); r != "" || !strings.Contains(n, "NOT JUDGED") {
		t.Fatalf("a repository with no base was judged: %q %q", r, n)
	}
	// only Bash is read
	var out, errOut bytes.Buffer
	callHook(&out, &errOut, strings.NewReader(`{"tool_name":"Read","cwd":"`+repo+`","tool_input":{"command":"gitpush"}}`))
	if out.Len() != 0 || errOut.Len() != 0 {
		t.Fatalf("a Read call was judged: %q %q", out.String(), errOut.String())
	}
}

func TestHookIsSilentOnACleanPush(t *testing.T) {
	repo := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		if _, err := gitIn(repo, append([]string{"-c", "user.name=t", "-c", "user.email=t@t"}, args...)...); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "a.go"), []byte("package a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("commit", "-q", "-m", "base")
	git("update-ref", "refs/remotes/origin/main", "HEAD")
	if err := os.WriteFile(filepath.Join(repo, "a.go"), []byte("package a\n\nfunc F() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("commit", "-q", "-m", "clean")
	if r, n := judge(repo, ""); r != "" || n != "" {
		t.Fatalf("a clean push was not silent: %q %q", r, n)
	}
}

func TestSortFindingsOrdersFileThenLineThenRule(t *testing.T) {
	got := []Finding{
		{File: "b.go", Line: 1, Rule: "x"}, {File: "a.go", Line: 9, Rule: "x"},
		{File: "a.go", Line: 2, Rule: "z"}, {File: "a.go", Line: 2, Rule: "y"},
	}
	sortFindings(got)
	want := []string{"a.go:2:y", "a.go:2:z", "a.go:9:x", "b.go:1:x"}
	for i, f := range got {
		if s := fmt.Sprintf("%s:%d:%s", f.File, f.Line, f.Rule); s != want[i] {
			t.Fatalf("position %d is %s, want %s", i, s, want[i])
		}
	}
}

func writePkg(t *testing.T, src string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "p.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func perItemLines(t *testing.T, src string) []int {
	t.Helper()
	fs, err := Scan(writePkg(t, src), Options{Rules: map[string]bool{RulePerItem: true}})
	if err != nil {
		t.Fatal(err)
	}
	var lines []int
	for _, f := range fs {
		lines = append(lines, f.Line)
	}
	return lines
}

func TestOnlyTheBodyOfAForLoopRepeats(t *testing.T) {
	src := `package p

type Budget struct{ used int }

func f(n int) {
	for b := (&Budget{}); b != nil; b = nil {
		_ = 1
	}
	for i := 0; i < n; i++ {
		_ = &Budget{}
	}
}
`
	got := perItemLines(t, src)
	if len(got) != 1 || got[0] != 10 {
		t.Fatalf("flagged lines %v, want only the loop body (10)", got)
	}
}

func TestConstructorNamedNewAloneIsNoConstructor(t *testing.T) {
	p := &pkgInfo{budgets: map[string]bool{"": true}}
	for _, n := range []string{"new", "New"} {
		if _, ok := p.ctorOf(n); ok {
			t.Errorf("%q read as a constructor of the type with no name", n)
		}
	}
}

func TestAnUndeclaredBareNameIsNotAnImportedBudget(t *testing.T) {
	src := `package p

func f(items []int) {
	for range items {
		var x SomeLimits
		_ = x
	}
}
`
	if got := perItemLines(t, src); len(got) != 0 {
		t.Fatalf("a bare undeclared name was taken for an imported budget: %v", got)
	}
	src2 := strings.Replace(src, "var x SomeLimits", "var x lib.SomeLimits", 1)
	if got := perItemLines(t, src2); len(got) != 1 {
		t.Fatalf("an imported lib.SomeLimits made per item was missed: %v", got)
	}
}

func TestHookSaysSoWhenItCannotListTheRange(t *testing.T) {
	repo := t.TempDir()
	git := func(args ...string) string {
		out, err := gitIn(repo, append([]string{"-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(out)
	}
	git("init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "a.go"), []byte("package a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("commit", "-q", "-m", "base")
	git("update-ref", "refs/remotes/origin/main", "HEAD")
	if err := os.WriteFile(filepath.Join(repo, "a.go"), []byte("package a\n\nfunc F() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("commit", "-q", "-m", "next")
	tree := git("rev-parse", "HEAD^{tree}")
	obj := filepath.Join(repo, ".git", "objects", tree[:2], tree[2:])
	if err := os.Chmod(obj, 0o644); err != nil {
		t.Skipf("the tree is not a loose object: %v", err)
	}
	if err := os.Remove(obj); err != nil {
		t.Fatal(err)
	}
	// flipped in round 18: refused, the reason in the refusal
	if r, n := judge(repo, ""); n != "" || !strings.Contains(r, "could not list the range") {
		t.Fatalf("an unreadable range was not announced: %q %q", r, n)
	}
}

func TestConstIntAndSmallRepeat(t *testing.T) {
	for _, tc := range []struct {
		src  string
		want int
		ok   bool
	}{
		{"10", 10, true}, {"1_000", 1000, true}, {"1<<10", 1024, true}, {"(2+3)*4", 20, true},
		{"1<<41", 0, false}, {"1<<-1", 0, false}, {"n", 0, false}, {"1.5", 0, false}, {"n+1", 0, false}, {"1-1", 0, false},
		{"99999999999999999999", 0, false},
	} {
		e, err := parser.ParseExpr(tc.src)
		if err != nil {
			t.Fatal(err)
		}
		if got, ok := constInt(e); got != tc.want || ok != tc.ok {
			t.Errorf("constInt(%s) = %d,%v want %d,%v", tc.src, got, ok, tc.want, tc.ok)
		}
	}
	for _, tc := range []struct {
		src  string
		want bool
	}{
		{`strings.Repeat("a", 100)`, true},
		{`strings.Repeat("a", n)`, true}, // not evaluable: taken as small
		{`strings.Repeat("abcd", 1<<19)`, false},
		{`strings.Repeat("a", 1<<21)`, false},
		{`strings.Repeat("a")`, false},
		{`strings.Repeat("", 5)`, true},
	} {
		e, err := parser.ParseExpr(tc.src)
		if err != nil {
			t.Fatal(err)
		}
		if got := smallRepeat(e.(*ast.CallExpr)); got != tc.want {
			t.Errorf("smallRepeat(%s) = %v want %v", tc.src, got, tc.want)
		}
	}
}

// brokenDir holds a file that does not parse. It is written at run time: a
// committed one would make `gofmt -l .` fail on the whole repository.
func brokenDir(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	if err := os.WriteFile(filepath.Join(d, "b.go"), []byte("package b\n\nfunc (\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return d
}
