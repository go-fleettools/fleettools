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

func refusedAndWarned(fs []Finding) (refused, warned []Finding) {
	for _, f := range fs {
		if f.Warn {
			warned = append(warned, f)
		} else {
			refused = append(refused, f)
		}
	}
	return
}

// A lexer verb named consumeRune is not a budget charge, and a Limits struct of
// numbers is configuration: neither is refused (round 2, repros lex/).
func TestAVerbNamedLikeAChargeAndConfigAreNotBudgets(t *testing.T) {
	if got := scan(t, "bglex", RulePerItem, RuleNoAmplTest, RuleChargeAfter); len(got) != 0 {
		t.Fatalf("a lexer and a config struct were flagged: %v", got)
	}
	if got := scan(t, "bgconfig", RulePerItem, RuleNoAmplTest, RuleChargeAfter); len(got) != 0 {
		t.Fatalf("config-only Limits was flagged (the PR says it is quiet): %v", got)
	}
}

// Round 2 repros ev/: V5 (a parser loop calling AcceptToken) and V6 (one budget
// per recursive call) are refused; V3 (a method or helper makes the budget) and
// V4 (sub-messages named like documents) are warnings; V1, V2 and V7 are the
// stated recall limit and stay unseen.
func TestRound2EvaluatorRepros(t *testing.T) {
	refused, warned := refusedAndWarned(scan(t, "bgev", RulePerItem))
	has := func(fs []Finding, line int) bool {
		for _, f := range fs {
			if f.Line == line {
				return true
			}
		}
		return false
	}
	for _, line := range []int{60, 67} { // V5 newBudget in the AcceptToken loop; V6 parse
		if !has(refused, line) {
			t.Errorf("line %d must be refused: refused %v warned %v", line, refused, warned)
		}
	}
	for _, line := range []int{11, 13, 47} { // V3 Budget(), makeBudget; V4 named like documents
		if !has(warned, line) || has(refused, line) {
			t.Errorf("line %d must be a warning only: refused %v warned %v", line, refused, warned)
		}
	}
	for _, line := range []int{20, 26, 78} { // V1, V2, V7: not seen
		if has(refused, line) || has(warned, line) {
			t.Errorf("line %d is a stated recall limit, now reported: %v %v", line, refused, warned)
		}
	}
}

func TestACounterIsNotAnAcceptLoopUnlessItTakesAConnection(t *testing.T) {
	for name, want := range map[string]bool{"Accept": true, "AcceptTCP": true, "AcceptUnix": true, "AcceptStream": true,
		"AcceptToken": false, "AcceptHeader": false, "Acceptable": false, "": false} {
		if got := acceptCall.MatchString(name); got != want {
			t.Errorf("acceptCall(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestBudgetEvidence(t *testing.T) {
	for _, tc := range []struct {
		src  string
		want bool
	}{
		{"func (l *Lexer) consumeRune() { l.pos++ }", false},
		{"func (l *Lexer) consume(n int) { l.pos += n }", false},
		// a cursor checked against the input is a bounds check, not a budget
		{"func (l *Lexer) consume(n int) bool { return l.pos < n }", false},
		{"func (l *Lexer) consume(n int) bool { if l.pos+n > len(l.src) { return false }; l.pos += n; return true }", false},
		{"func (l *Lexer) consume(n int) bool { return l.pos < n }", false},
		{"func (x *X) take(n int) bool { return n > x.left }", true},
		{"func (x *X) take(n int) bool { return x.used+n > x.max }", true},
		{"func (x *X) take(n int) bool { return (n) >= cap }", true},
		{"func (x *X) take(n int) bool { return n+1 < remaining }", true},
		{"func (e *evaluator) charge(n int) { e.work += n }", true},
		{"func (b *Budget) Charge() {}", true},
		{"func (m *Meter) Spend() {}", true},
		{"func (x *X) reserve(s string) { x.n++ }", false},
		{"func (x *X) spend(n int, s string) { x.left -= n }", true},
		{"func (x *X) spend(n int, s string) { x.pos -= n }", false},
		{"func (x *X) spend(n int)", false},
	} {
		f, err := parser.ParseFile(token.NewFileSet(), "x.go", "package p\n"+tc.src, 0)
		if err != nil {
			t.Fatalf("%s: %v", tc.src, err)
		}
		if got := budgetEvidence(f.Decls[0].(*ast.FuncDecl)); got != tc.want {
			t.Errorf("%s: evidence = %v, want %v", tc.src, got, tc.want)
		}
	}
}

// scan.go:719: a refusal test that names the bound only by an identifier.
func TestAnAmplificationTestMayNameTheBoundByAnIdentifier(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       bool
	}{
		{"identifier names the bound", `func TestX(t *testing.T){ for range in {}; if err == nil { t.Fatal() }; _ = MaxBytes }`, true},
		{"nothing names the bound", `func TestX(t *testing.T){ for range in {}; if err == nil { t.Fatal() }; _ = other }`, false},
		{"the test name does", `func TestOverLimit(t *testing.T){ for range in {}; if err == nil { t.Fatal() } }`, true},
	} {
		f, err := parser.ParseFile(token.NewFileSet(), "x.go", "package p\n"+tc.body, 0)
		if err != nil {
			t.Fatal(err)
		}
		if got := amplificationShape(f.Decls[0].(*ast.FuncDecl)); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

// Running the gate on this module must refuse nothing.
func TestTheGateRefusesNothingInItsOwnModule(t *testing.T) {
	var out, errOut strings.Builder
	if code := run([]string{"../.."}, &out, &errOut); code != 0 {
		t.Fatalf("budgetgate on its own module exited %d:\n%s%s", code, out.String(), errOut.String())
	}
}

// ---- the hook: shapes that push, with a notice or a judgement, never silence.

// The push sends the commit, not the working tree.
func TestAPushIsJudgedOnTheCommitNotOnTheWorkingTree(t *testing.T) {
	bad := readTestdata(t, "loop/loop.go")
	repo := repoWith(t, map[string]string{"a/a.go": bad})
	clean := "package a\n\nfunc F() {}\n"
	if err := os.WriteFile(filepath.Join(repo, "a", "a.go"), []byte(clean), 0o644); err != nil {
		t.Fatal(err)
	}
	if r, _ := judge(repo, false); !strings.Contains(r, "one budget per item") {
		t.Fatalf("a bad commit with a clean working tree was not refused: %q", r)
	}
	good := repoWith(t, map[string]string{"a/a.go": clean})
	if err := os.WriteFile(filepath.Join(good, "a", "a.go"), []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	if r, n := judge(good, false); r != "" || n != "" {
		t.Fatalf("a clean commit was refused for an uncommitted edit: %q %q", r, n)
	}
}

type failingSource struct{}

func (failingSource) goFiles() ([]string, error)  { return []string{"a.go"}, os.ErrPermission }
func (failingSource) read(string) ([]byte, error) { return nil, os.ErrPermission }

type unreadableSource struct{}

func (unreadableSource) goFiles() ([]string, error)  { return []string{"a.go"}, nil }
func (unreadableSource) read(string) ([]byte, error) { return []byte("package a\n"), os.ErrPermission }

func TestASourceThatCannotBeReadIsAnErrorNotAnEmptyPackage(t *testing.T) {
	for name, src := range map[string]source{"list": failingSource{}, "read": unreadableSource{}} {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("%s: crashed: %v", name, r)
				}
			}()
			if p, err := loadFrom("d", src); err == nil || p != nil {
				t.Errorf("%s: loadFrom = %v, %v", name, p, err)
			}
		}()
	}
}

func TestScanRevReadsTheCommitAtTheRootAndInADirectory(t *testing.T) {
	bad := readTestdata(t, "loop/loop.go")
	repo := repoWith(t, map[string]string{"a.go": bad, "sub/b.go": bad})
	for _, rel := range []string{".", "sub"} {
		fs, err := ScanRev(repo, "HEAD", rel, Options{Rules: map[string]bool{RulePerItem: true}})
		if err != nil || len(fs) == 0 {
			t.Errorf("%s: %v %v", rel, fs, err)
		}
	}
	if fs, err := ScanRev(repo, "no-such-rev", "sub", Options{Rules: AllRules()}); err == nil || fs != nil {
		t.Errorf("a revision that does not exist read as %v, %v", fs, err)
	}
	if fs, err := ScanRev(repo, "HEAD", "nowhere", Options{Rules: AllRules()}); err != nil || len(fs) != 0 {
		// ls-tree of a missing directory lists nothing: an empty package, no finding
		t.Errorf("a missing directory: %v %v", fs, err)
	}
}
