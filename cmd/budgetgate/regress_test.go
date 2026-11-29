package main

import (
	"bytes"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The cases under testdata/bg* come from an adversarial review of this gate
// (PR 491): each one is a shape the first version missed or wrongly refused.

func scanAll(t *testing.T, dir string) []Finding {
	t.Helper()
	fs, err := Scan(filepath.Join("testdata", dir), Options{Rules: map[string]bool{RulePerItem: true}})
	if err != nil {
		t.Fatal(err)
	}
	return fs
}

func TestReviewCasesCaught(t *testing.T) {
	for _, tc := range []struct {
		dir, file string
		refused   []string // lines (by needle) that are refused
		warned    []string // lines that are warnings
	}{
		{"bgwalk", "walk.go",
			[]string{"return newBudget(lim).chargeBytes(1)", "g.Go(func() error", "go func() { _ = newBudget(l)"}, nil},
		{"bgcombo", "plan.go",
			[]string{"b := newBudget()", "expr.NewBudget(expr.DefaultLimits)", "expr.NewEvaluator(expr.DefaultLimits)"}, nil},
	} {
		got := scanAll(t, tc.dir)
		path := filepath.Join("testdata", tc.dir, tc.file)
		want := map[int]bool{}
		for _, n := range tc.refused {
			want[lineOf(t, path, n)] = true
		}
		for _, f := range got {
			if f.Warn {
				continue
			}
			if !want[f.Line] {
				t.Errorf("%s: unexpected refusal %v", tc.dir, f)
			}
			delete(want, f.Line)
		}
		for l := range want {
			t.Errorf("%s: line %d was not refused: %v", tc.dir, l, got)
		}
	}
}

// walk.go A1/A2 and conn.go B2 are reached through a call made from a loop of
// the same package: found by name, so reported as warnings, never refused.
func TestReviewReachCasesAreWarnings(t *testing.T) {
	for _, tc := range []struct{ dir, needle, file string }{
		{"bgwalk", "b := newBudget(l)", "walk.go"},
		{"bgconn", "return &Budget{max:", "conn.go"},
		{"bgaccept", "func processPush", "srv.go"},
	} {
		got := scanAll(t, tc.dir)
		var hit bool
		for _, f := range got {
			// processPush's budget is made on the line after its signature.
			at := lineOf(t, filepath.Join("testdata", tc.dir, tc.file), tc.needle)
			if tc.dir == "bgaccept" {
				at++
			}
			if f.Warn && f.Line == at {
				hit = true
			}
		}
		if !hit {
			t.Errorf("%s: no warning at %q: %v", tc.dir, tc.needle, got)
		}
	}
}

func TestReviewFalsePositivesAreNotRefused(t *testing.T) {
	// accept loop, HandlerFunc, and the config literal: nothing at all.
	for _, dir := range []string{"bgconfig", "bgok"} {
		if got := scanAll(t, dir); len(got) != 0 {
			t.Errorf("%s: false positives: %v", dir, got)
		}
	}
	for _, f := range scanAll(t, "bgaccept") {
		if !f.Warn {
			t.Errorf("bgaccept: refused: %v", f)
		}
		if strings.Contains(f.Msg, "handle") || f.Line < lineOf(t, "testdata/bgaccept/srv.go", "func ProcessBatch") {
			t.Errorf("bgaccept: the accept loop or the HandlerFunc was reported: %v", f)
		}
	}
}

// The stated recall limit: a budget made per public entry (nil means "make
// one") with no loop in the same package calling it is NOT seen.
func TestRecallLimitPerPublicEntryIsNotSeen(t *testing.T) {
	if got := scanAll(t, "bgnil"); len(got) != 0 {
		t.Fatalf("the documented limit changed (update the README and the PR body): %v", got)
	}
}

func scanSrc(t *testing.T, body string) []Finding {
	t.Helper()
	src := `package p

type Budget struct{ used int }

func (b *Budget) Charge(n int) error { b.used += n; return nil }

type Limits struct{ Max int }

type group struct{}

func (g *group) Go(f func() error) {}
func (g *group) Do(f func())       {}
func (g *group) Run(f func())      {}

type command struct {
	RunE func() error
	Fn   func() error
}

type Repo struct {
	Name   string
	Limits Limits
}

func f(items, pushes []int, g *group, ln listener, c command, s server) {
` + body + "\n}\n"
	fs, err := Scan(writePkg(t, src), Options{Rules: map[string]bool{RulePerItem: true}})
	if err != nil {
		t.Fatal(err)
	}
	return fs
}

func TestClosuresAndLoops(t *testing.T) {
	mk := `_ = &Budget{}`
	for _, tc := range []struct {
		name, body string
		refused    int
		warned     int
	}{
		{"g.Go in a loop", `for range items { g.Go(func() error { ` + mk + `; return nil }) }`, 1, 0},
		{"g.Go outside a loop", `g.Go(func() error { ` + mk + `; return nil })`, 0, 0},
		{"g.Do in a loop", `for range items { g.Do(func() { ` + mk + ` }) }`, 1, 0},
		{"g.Do outside a loop", `g.Do(func() { ` + mk + ` })`, 0, 0},
		{"g.Run in a loop", `for range items { g.Run(func() { ` + mk + ` }) }`, 1, 0},
		{"g.Run outside a loop", `g.Run(func() { ` + mk + ` })`, 0, 0},
		{"go func in a loop", `for range items { go func() { ` + mk + ` }() }`, 1, 0},
		{"go func outside a loop", `go func() { ` + mk + ` }()`, 0, 0},
		{"defer func in a loop", `for range items { defer func() { ` + mk + ` }() }`, 1, 0},
		{"defer func outside a loop", `defer func() { ` + mk + ` }()`, 0, 0},
		{"invoked at once in a loop", `for range items { func() { ` + mk + ` }() }`, 1, 0},
		{"invoked at once outside a loop", `func() { ` + mk + ` }()`, 0, 0},
		{"RunE field", `_ = command{RunE: func() error { ` + mk + `; return nil }}`, 0, 0},
		{"RunE field inside a loop is registered, not run per item", `for range items { _ = command{RunE: func() error { ` + mk + `; return nil }} }`, 0, 0},
		{"callback field", `_ = command{Fn: func() error { ` + mk + `; return nil }}`, 1, 0},
		{"callback field in a loop", `for range items { _ = command{Fn: func() error { ` + mk + `; return nil }} }`, 1, 0},
		{"RunE assigned", `c.RunE = func() error { ` + mk + `; return nil }`, 0, 0},
		{"callback assigned", `c.Fn = func() error { ` + mk + `; return nil }`, 1, 0},
		{"non-selector assignment", `x := func() error { ` + mk + `; return nil }; _ = x`, 1, 0},
		{"http.HandlerFunc", `_ = http.HandlerFunc(func() { ` + mk + ` })`, 0, 0},
		{"HandleFunc in a loop", `for range items { http.HandleFunc("/", func() { ` + mk + ` }) }`, 0, 0},
		{"an unknown callee takes a callback", `each(func() { ` + mk + ` })`, 1, 0},
		{"accept loop", `for { _, _ = ln.Accept(); ` + mk + ` }`, 0, 0},
		{"accept loop with go func", `for { c, _ := ln.Accept(); go func() { ` + mk + `; _ = c }() }`, 0, 0},
		{"accept in a nested closure is not the loop's", `for { func() { ln.Accept() }; ` + mk + ` }`, 1, 0},
		{"a loop that accepts nothing", `for { ` + mk + ` }`, 1, 0},
		{"range over pushes", `for range pushes { ` + mk + ` }`, 0, 1},
		{"range over a field of requests", `for range s.requests { ` + mk + ` }`, 0, 1},
		{"range over a call of conns", `for range s.Conns() { ` + mk + ` }`, 0, 1},
		{"range over docs", `for range docs { ` + mk + ` }`, 0, 1},
		{"range over something else", `for range items { ` + mk + ` }`, 1, 0},
		{"range over a literal", `for range []int{1} { ` + mk + ` }`, 1, 0},
		{"parts of one document inside documents", `for range pushes { for range items { ` + mk + ` } }`, 1, 0},
		{"new(Budget) in a loop", `for range items { _ = new(Budget) }`, 1, 0},
		{"new(int) in a loop", `for range items { _ = new(int) }`, 0, 0},
		{"expr.NewBudget in a loop", `for range items { _ = expr.NewBudget() }`, 1, 0},
		{"pkg constructor handed a limit", `for range items { _ = expr.NewEvaluator(expr.DefaultLimits) }`, 1, 0},
		{"pkg constructor handed nothing", `for range items { _ = expr.NewEvaluator(x) }`, 0, 0},
		{"pkg function that is no constructor", `for range items { _ = expr.Parse(limits) }`, 0, 0},
		{"bare constructor handed a limit", `for range items { _ = NewEvaluator(limits) }`, 1, 0},
		{"bare constructor handed nothing", `for range items { _ = NewEvaluator(x) }`, 0, 0},
		{"config literal in a loop", `for range items { _ = Limits{Max: 1} }`, 0, 0},
		{"config var in a loop", `for range items { var l Limits; _ = l }`, 0, 0},
		{"config new in a loop", `for range items { _ = new(Limits) }`, 0, 0},
		{"config held by a struct", `for range items { _ = Repo{Name: "x", Limits: Limits{Max: 1}} }`, 0, 0},
		{"limits passed in to a struct", `l := Limits{}; for range items { _ = Repo{Name: "x", Limits: l} }`, 0, 1},
		{"imported Limits in a loop", `for range items { _ = lib.Limits{} }`, 1, 0},
	} {
		got := scanSrc(t, tc.body)
		var refused, warned int
		for _, g := range got {
			if g.Warn {
				warned++
			} else {
				refused++
			}
		}
		if refused != tc.refused || warned != tc.warned {
			t.Errorf("%s: %d refused, %d warned; want %d, %d: %v", tc.name, refused, warned, tc.refused, tc.warned, got)
		}
	}
}

func TestACounterLimitsTypeIsNotConfig(t *testing.T) {
	src := `package p

type Limits struct{ used, Max int }

func (l *Limits) Charge(n int) { l.used += n }

func f(items []int) {
	for range items {
		_ = Limits{}
	}
}
`
	got, err := Scan(writePkg(t, src), Options{Rules: map[string]bool{RulePerItem: true}})
	if err != nil || len(got) != 1 || got[0].Warn {
		t.Fatalf("a Limits type that counts must be refused: %v %v", got, err)
	}
}

func TestChargePrefixAndGuards(t *testing.T) {
	for _, tc := range []struct {
		name, src string
		want      int
	}{
		{"chargeLive method", "func (b *B) chargeLive(n int) {}\nfunc f(b *B, n int) { b.chargeLive(1); _ = make([]byte, n) }", 0},
		{"alloc before chargeInflated", "func (b *B) chargeInflated(n int) {}\nfunc f(b *B, n int) { _ = make([]byte, n); b.chargeInflated(1) }", 1},
		{"alloc before a charge function", "func charge(n int) {}\nfunc f(n int) { _ = make([]byte, n); charge(1) }", 1},
		{"charge function before the alloc", "func charge(n int) {}\nfunc f(n int) { charge(1); _ = make([]byte, n) }", 0},
		{"the first of two charges counts", "func charge(n int) {}\nfunc f(n int) { charge(1); _ = make([]byte, n); charge(2) }", 0},
		{"the first charge is the earlier one, found last", "func charge(n int) {}\nfunc f(b *B, n int) { if n > 0 { charge(1) }; _ = make([]byte, n); b.chargeLive(1) }", 0},
		{"a selector size", "func (b *B) chargeLive(n int) {}\nfunc f(b *B, h H) { _ = make([]byte, h.n); b.chargeLive(1) }", 1},
		{"a converted size", "func (b *B) chargeLive(n int) {}\nfunc f(b *B, n int) { _ = make([]byte, int(n)); b.chargeLive(1) }", 1},
		{"a converted constant", "func (b *B) chargeLive(n int) {}\nfunc f(b *B) { _ = make([]byte, int(4)); b.chargeLive(1) }", 0},
		{"a conversion of another kind", "func (b *B) chargeLive(n int) {}\nfunc f(b *B, n int) { _ = make([]byte, string(n)); b.chargeLive(1) }", 0},
		{"len() is bounded", "func (b *B) chargeLive(n int) {}\nfunc f(b *B, x []int) { _ = make([]byte, len(x)); b.chargeLive(1) }", 0},
		{"no charge at all", "func f(n int) { _ = make([]byte, n) }", 0},
		{"make with one argument", "func (b *B) chargeLive(n int) {}\nfunc f(b *B) { _ = make(chan int); b.chargeLive(1) }", 0},
		{"waived", "func (b *B) chargeLive(n int) {}\nfunc f(b *B, n int) {\n//budgetgate:ok sized by the caller\n_ = make([]byte, n); b.chargeLive(1) }", 0},
		{"the blank identifier", "func (b *B) chargeLive(n int) {}\nfunc f(b *B) { _ = make([]byte, _); b.chargeLive(1) }", 0},
	} {
		src := "package p\n\ntype B struct{}\ntype H struct{ n int }\n\n" + tc.src + "\n"
		fs, err := Scan(writePkg(t, src), Options{Rules: map[string]bool{RuleChargeAfter: true}})
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if len(fs) != tc.want {
			t.Errorf("%s: %d findings, want %d: %v", tc.name, len(fs), tc.want, fs)
		}
	}
}

func TestExprTextNamesWhatItCan(t *testing.T) {
	for src, want := range map[string]string{"x": "x", "h.n": "h.n", "int(x)": "int(x)", "a[1]": "an expression"} {
		e, err := parser.ParseExpr(src)
		if err != nil {
			t.Fatal(err)
		}
		if got := exprText(e); got != want {
			t.Errorf("exprText(%s) = %q, want %q", src, got, want)
		}
	}
}

func TestAmplificationShapeEachPartIsNeeded(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       bool
	}{
		{"loop, errors.Is, bound name", `func TestBound(t *testing.T){ for i := 0; i < 10; i++ { in += "a" }; if errors.Is(err, ErrX) { return } }`, true},
		{"range loop generates", `func TestBound(t *testing.T){ for range in { }; if errors.Is(err, ErrX) { return } }`, true},
		{"no generator", `func TestBound(t *testing.T){ if errors.Is(err, ErrX) { return } }`, false},
		{"errors.ErrorIs is not it", `func TestBound(t *testing.T){ for range in { }; x.Is(err, ErrX) }`, false},
		{"assert.ErrorIs", `func TestBound(t *testing.T){ for range in { }; assert.ErrorIs(t, err, ErrX) }`, true},
		{"require.Error", `func TestBound(t *testing.T){ for range in { }; require.Error(t, err) }`, true},
		{"t.Error", `func TestBound(t *testing.T){ for range in { }; t.Error("x") }`, true},
		{"errors.As", `func TestBound(t *testing.T){ for range in { }; errors.As(err, &e) }`, true},
		{"ErrorContains", `func TestBound(t *testing.T){ for range in { }; assert.ErrorContains(t, err, "x") }`, true},
		{"another receiver is not an assertion", `func TestBound(t *testing.T){ for range in { }; log.Error("x") }`, false},
		{"err == nil", `func TestBound(t *testing.T){ for range in { }; if err == nil { t.Fatal() } }`, true},
		{"nil != err", `func TestBound(t *testing.T){ for range in { }; if nil != err { t.Fatal() } }`, true},
		{"err != nil", `func TestBound(t *testing.T){ for range in { }; if err != nil { t.Fatal() } }`, true},
		{"a comparison that is not an error", `func TestBound(t *testing.T){ for range in { }; if x < y { t.Fatal() } }`, false},
		{"a different operator on err", `func TestBound(t *testing.T){ for range in { }; if err < y { t.Fatal() } }`, false},
		{"a bound word in a string", `func TestX(t *testing.T){ for range in { }; _ = "limit"; if err == nil { t.Fatal() } }`, true},
		{"no bound word", `func TestX(t *testing.T){ for range in { }; if err == nil { t.Fatal() } }`, false},
		{"Repeat of a huge input", `func TestBound(t *testing.T){ in := strings.Repeat("a", 1<<30); if err == nil { t.Fatal() } }`, false},
		{"Repeat of a small input", `func TestBound(t *testing.T){ in := strings.Repeat("a", 1<<10); if err == nil { t.Fatal() } }`, true},
		{"a call that is no selector", `func TestBound(t *testing.T){ for range in { }; f(); if err == nil { t.Fatal() } }`, true},
	} {
		f, err := parser.ParseFile(token.NewFileSet(), "x.go", "package p\n"+tc.body, 0)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := amplificationShape(f.Decls[0].(*ast.FuncDecl)); got != tc.want {
			t.Errorf("%s: shape = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A guard that only keeps the code from crashing is asserted by catching the
// crash: a test that merely panics when the guard goes is luck, not a test.
func TestGuardsKeepTheScannerFromCrashing(t *testing.T) {
	for name, fn := range map[string]func(){
		"a directory that cannot be read": func() {
			if fs, err := Scan(filepath.Join("testdata", "nowhere"), Options{Rules: AllRules()}); err == nil || fs != nil {
				t.Errorf("a missing directory read as %v, %v", fs, err)
			}
		},
		"a constructor named new": func() {
			p := &pkgInfo{budgets: map[string]bool{}}
			if _, ok := p.ctorOf("new"); ok {
				t.Error("new read as a constructor")
			}
		},
		"a function with no call in it": func() {
			fs, err := Scan(writePkg(t, "package p\n\nfunc f() { x := 1; _ = x }\n"), Options{Rules: map[string]bool{RuleChargeAfter: true}})
			if err != nil || len(fs) != 0 {
				t.Errorf("%v %v", fs, err)
			}
		},
		"a function with a charge, a make and nodes that are no call": func() {
			src := "package p\n\nfunc f(n int, b *B) {\n\tx := 1\n\t_ = x\n\tbuf := make([]byte, n)\n\t_ = buf\n\tb.Charge(n)\n}\n"
			fs, err := Scan(writePkg(t, src), Options{Rules: map[string]bool{RuleChargeAfter: true}})
			if err != nil || len(fs) != 1 || fs[0].Rule != RuleChargeAfter {
				t.Errorf("a make before the charge: %v %v", fs, err)
			}
		},
		"strings.Repeat with one argument": func() {
			e, _ := parser.ParseExpr(`strings.Repeat("a")`)
			if smallRepeat(e.(*ast.CallExpr)) {
				t.Error("a call with one argument read as a small repeat")
			}
		},
	} {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("%s: the guard is gone, the scanner crashed: %v", name, r)
				}
			}()
			fn()
		}()
	}
}

func TestHookNoticesAreExactlyWhatHappened(t *testing.T) {
	// not a repository: the notice says that, and not "no origin"
	if r, n := judge(t.TempDir(), false); r != "" || !strings.HasPrefix(n, "budgetgate: NOT JUDGED in ") || strings.Contains(n, "no origin") {
		t.Fatalf("a non-repository: %q %q", r, n)
	}
	ampl := "package a\n\nimport (\n\t\"strings\"\n\t\"testing\"\n)\n\nfunc TestBound(t *testing.T) {\n\tin := strings.Repeat(\"a\", 10)\n\tif err := f(in); err == nil {\n\t\tt.Fatal()\n\t}\n}\n"
	srv := strings.Replace(readTestdata(t, "bgaccept/srv.go"), "package srv", "package a", 1)
	// warnings alone: one notice, starting with the warning, no blank first line
	warn := repoWith(t, map[string]string{"a/a.go": srv, "a/a_test.go": ampl})
	if r, n := judge(warn, false); r != "" || !strings.HasPrefix(n, "budgetgate: warnings (not refused), in ") || strings.Contains(n, "NOT JUDGED") {
		t.Fatalf("warnings alone: %q %q", r, n)
	}
	// a package that does not parse beside a package with warnings: both said
	both := repoWith(t, map[string]string{"a/a.go": srv, "a/a_test.go": ampl, "b/b.go": "package b\n\nfunc (\n"})
	r, n := judge(both, false)
	if r != "" || !strings.HasPrefix(n, "budgetgate: NOT JUDGED package b (") || !strings.Contains(n, "\nbudgetgate: warnings (not refused)") {
		t.Fatalf("a broken package beside warnings: %q %q", r, n)
	}
	// ... and beside a refusal: the refusal is returned, the notice kept
	bad := repoWith(t, map[string]string{"a/a.go": readTestdata(t, "bgcombo/plan.go"), "b/b.go": "package b\n\nfunc (\n"})
	if r, n := judge(bad, false); !strings.Contains(r, "one budget per item") || !strings.HasPrefix(n, "budgetgate: NOT JUDGED package b (") {
		t.Fatalf("a broken package beside a refusal: %q %q", r, n)
	}
}

func TestWarningsDoNotFailTheRun(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"--rules", "per-item", "testdata/bgaccept"}, &out, &errOut); code != 0 {
		t.Fatalf("a warning failed the run (%d): %s %s", code, out.String(), errOut.String())
	}
	if !strings.Contains(out.String(), "1 warning(s)") || !strings.Contains(out.String(), "per-item warning") {
		t.Fatalf("the warning is not shown as one: %s", out.String())
	}
	out.Reset()
	if code := run([]string{"--rules", "per-item", "testdata/bgcombo"}, &out, &errOut); code != 1 {
		t.Fatalf("a refusal exited %d: %s", code, out.String())
	}
}

// ---- the hook

func TestPushDirsReadsGlobalOptionsAndShellShapes(t *testing.T) {
	for _, tc := range []struct {
		cmd  string
		want []string
		skip bool
	}{
		{"git -C /x push", []string{"/x"}, false},
		{"git -C sub push origin b", []string{"/w/sub"}, false},
		{"git -C /x -C y push", []string{"/x/y"}, false},
		{"git -c core.x=1 -C /x push --force", []string{"/x"}, false},
		{"git --no-pager push", []string{"/w"}, false},
		{"git --git-dir /g push", []string{"/w"}, false},
		{"git --work-tree /t --namespace n push", []string{"/w"}, false},
		{"git -c push", nil, false}, // -c takes its argument: nothing follows
		{"git -C", nil, false},
		{"git status", nil, false},
		{"git commit -m push", nil, false},
		{"git", nil, false},
		{"git --version", nil, false},
		{"BUDGETGATE_SKIP=1 git push --force", []string{"/w"}, true},
		{"FOO=bar git push", []string{"/w"}, false},
		{"FOO=bar", nil, false},
		{"BUDGETGATE_SKIP=1", nil, false},
		{"", nil, false},
		{"cd sub && gitpush", []string{"/w/sub"}, false},
		{"cd /a; cd b; gitpush", []string{"/a/b"}, false},
		{"cd; gitpush", []string{"/w"}, false},
		{"cd \"/q\" && git push", []string{"/q"}, false},
		{"/usr/bin/git push", []string{"/w"}, false},
		{"~/.local/bin/gitpush -u origin b", []string{"/w"}, false},
		{"git push && git -C /y push", []string{"/w", "/y"}, false},
	} {
		ps, _ := pushes(tc.cmd, "/w")
		var dirs []string
		skip := false
		for _, p := range ps {
			dirs = append(dirs, p.dir)
			skip = skip || p.skip
		}
		if strings.Join(dirs, ",") != strings.Join(tc.want, ",") || skip != tc.skip {
			t.Errorf("%q: dirs %v skip %v, want %v %v", tc.cmd, dirs, skip, tc.want, tc.skip)
		}
	}
}

func hookJSON(t *testing.T, cwd, cmd string) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"tool_name": "Bash", "cwd": cwd, "tool_input": map[string]string{"command": cmd}})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// repoWith makes a repository whose origin/main holds an empty package and
// whose HEAD adds the given files.
func repoWith(t *testing.T, files map[string]string) string {
	t.Helper()
	repo := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		if _, err := gitIn(repo, append([]string{"-c", "user.name=t", "-c", "user.email=t@t"}, args...)...); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "README"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("commit", "-q", "-m", "base")
	git("update-ref", "refs/remotes/origin/main", "HEAD")
	for name, src := range files {
		p := filepath.Join(repo, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("add", ".")
	git("commit", "-q", "-m", "work")
	return repo
}

func readTestdata(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// No path of the hook may write an "allow": it would approve the command
// itself, which is the permission system's to decide.
func TestNoPathOfTheHookEmitsAllow(t *testing.T) {
	bad := repoWith(t, map[string]string{"a/a.go": readTestdata(t, "bgcombo/plan.go")})
	// A package that declares a budget holds a test of the amplification shape.
	ampl := "package a\n\nimport (\n\t\"strings\"\n\t\"testing\"\n)\n\nfunc TestBound(t *testing.T) {\n\tin := strings.Repeat(\"a\", 10)\n\tif err := f(in); err == nil {\n\t\tt.Fatal()\n\t}\n}\n"
	warn := repoWith(t, map[string]string{"a/a.go": strings.Replace(readTestdata(t, "bgaccept/srv.go"), "package srv", "package a", 1), "a/a_test.go": ampl})
	broken := repoWith(t, map[string]string{"a/a.go": "package a\n\nfunc (\n"})
	clean := repoWith(t, map[string]string{"a/a.go": strings.Replace(readTestdata(t, "bgok/ok.go"), "package ok", "package a", 1), "a/a_test.go": ampl})
	norepo := t.TempDir()
	for _, tc := range []struct {
		name, cwd, cmd string
		wantDeny       bool
		wantStderr     string
	}{
		{"refused", bad, "gitpush origin main", true, ""},
		{"refused through git -C", norepo, "git -C " + bad + " push", true, ""},
		{"waived force push", bad, "BUDGETGATE_SKIP=1 git push --force", false, "WAIVED"},
		{"warnings only", warn, "git push", false, "warnings (not refused)"},
		{"a package that does not parse", broken, "gitpush", false, "NOT JUDGED package"},
		{"not a repository", norepo, "gitpush", false, "NOT JUDGED"},
		{"clean", clean, "gitpush", false, ""},
		{"not a push", bad, "go test ./...", false, ""},
	} {
		var out, errOut bytes.Buffer
		if code := hookMode(&out, &errOut, strings.NewReader(hookJSON(t, tc.cwd, tc.cmd))); code != 0 {
			t.Errorf("%s: exit %d", tc.name, code)
		}
		if strings.Contains(out.String(), `"allow"`) || strings.Contains(out.String(), `"ask"`) {
			t.Errorf("%s: the hook made a permission decision other than deny: %s", tc.name, out.String())
		}
		if tc.wantDeny != strings.Contains(out.String(), `"deny"`) {
			t.Errorf("%s: deny = %v, stdout %q", tc.name, !tc.wantDeny, out.String())
		}
		if !tc.wantDeny && out.Len() != 0 {
			t.Errorf("%s: fail-open wrote on stdout: %q", tc.name, out.String())
		}
		if tc.wantStderr == "" && !tc.wantDeny && errOut.Len() != 0 {
			t.Errorf("%s: a silent case spoke: %q", tc.name, errOut.String())
		}
		if !strings.Contains(errOut.String(), tc.wantStderr) {
			t.Errorf("%s: stderr %q lacks %q", tc.name, errOut.String(), tc.wantStderr)
		}
	}
}

func TestWritesDecisionShape(t *testing.T) {
	var out bytes.Buffer
	writeDecision(&out, "deny", "why")
	var v struct {
		H map[string]string `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(out.Bytes(), &v); err != nil || v.H["permissionDecision"] != "deny" ||
		v.H["hookEventName"] != "PreToolUse" || v.H["permissionDecisionReason"] != "why" {
		t.Fatalf("decision = %s %v", out.String(), err)
	}
}
