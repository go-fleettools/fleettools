package main

import (
	"errors"
	"go/parser"
	"go/token"
	"strings"
	"testing"
)

// Round 18: the hook FAILS CLOSED. Whatever cannot be judged is refused; the
// per-push BUDGETGATE_SKIP=1 is the one stamped override.

// Only the sole term ignore is skipped; every other constraint counts as built.
func TestR18NeverBuiltIsOnlyTheIgnoreConvention(t *testing.T) {
	for _, tc := range []struct {
		tag  string
		want bool
	}{
		{"ignore", true},
		{"ignore && linux", false},
		{"!ignore", false},
		{"darwin && !ios", false},
		{"linux && !cgo", false},
		{"unix && !windows", false},
		{"tools", false},
		{"plan9", false},
		{"go1.99", false},
		{"!linux && !darwin && !windows", false},
	} {
		if got := neverBuilt([]byte("//go:build " + tc.tag + "\n\npackage a\n")); got != tc.want {
			t.Errorf("%q: neverBuilt=%v, want %v", tc.tag, got, tc.want)
		}
	}
}

// declaresType goes through the loader's predicate and typed error.
func TestR18DeclaresTypeUsesTheLoadersPredicateAndError(t *testing.T) {
	repo := repoWith(t, map[string]string{
		"a/bad.go":  "//go:build tools\n\npackage a\n\nfunc (\n",
		"a/skip.go": "//go:build ignore\n\npackage a\n\nfunc (\n",
		"a/ok.go":   "package a\n\ntype Budget struct{}\n",
	})
	_, err := declaresType(repo, "HEAD", "a/bad.go", "Budget")
	var pe *parseError
	if !errors.As(err, &pe) {
		t.Errorf("an unparsable built file: err=%v, want a *parseError", err)
	}
	if in, err := declaresType(repo, "HEAD", "a/skip.go", "Budget"); in || err != nil {
		t.Errorf("an ignored file: in=%v err=%v, want false and no error", in, err)
	}
	if in, err := declaresType(repo, "HEAD", "a/ok.go", "Budget"); !in || err != nil {
		t.Errorf("a plain declaration: in=%v err=%v", in, err)
	}
}

// An unparsable file behind a constraint the go tool may well build refuses.
func TestR18UnparsableFileRefusesAndTheSkipOverrideStampsIt(t *testing.T) {
	repo := repoWith(t, map[string]string{
		"a/a.go": "package a\n",
		"a/x.go": "//go:build darwin && !ios\n\npackage a\n\nfunc (\n",
	})
	_, out, _ := hookRun(t, repo, "gitpush origin HEAD")
	if !strings.Contains(out, `"deny"`) || !strings.Contains(out, "NOT JUDGED, so refused: package a") {
		t.Fatalf("not refused: %q", out)
	}
	code, out, e := hookRun(t, repo, "BUDGETGATE_SKIP=ship-it gitpush origin HEAD")
	if code != 0 || out != "" || !strings.Contains(e, `WAIVED by BUDGETGATE_SKIP="ship-it"`) || !strings.Contains(e, "NOT JUDGED, so refused: package a") {
		t.Errorf("the override is not stamped: %d %q %q", code, out, e)
	}
}

// No origin to measure against is a refusal too.
func TestR18GitReadFailureWaivesNothing(t *testing.T) {
	repo := repoWith(t, map[string]string{"a/a.go": "package a\n"})
	if _, err := gitIn(repo, "update-ref", "-d", "refs/remotes/origin/main"); err != nil {
		t.Fatal(err)
	}
	r, n := judgeRef(repo, "HEAD", "")
	if r == "" || n != "" {
		t.Errorf("no base: refused %q notice %q", r, n)
	}
	if r, n = judgeRef(repo, "HEAD", "release fix"); r != "" || !strings.Contains(n, "WAIVED") || !strings.Contains(n, `"release fix"`) {
		t.Errorf("no base under the override: refused %q notice %q", r, n)
	}
}

// A file whose package clause does not even parse is not "ignore", whatever it says.
func TestR18NeverBuiltNeedsAParsablePackageClause(t *testing.T) {
	if neverBuilt([]byte("//go:build ignore\n\nfunc (\n")) {
		t.Error("a file with no package clause was called never built")
	}
}

// A charge method alone, in a file of its own, touches its budget.
func TestR18TouchesAChargeMethodOfAnotherFile(t *testing.T) {
	src := "package a\n\nfunc (b *Budget) Spend(n int) error { b.used += n; return nil }\n"
	f, err := parser.ParseFile(token.NewFileSet(), "x.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !touches(f, "Budget") {
		t.Error("a charge method does not touch its budget")
	}
	if touches(f, "Other") {
		t.Error("a charge method touches another budget")
	}
}

// A file that git cannot show is an error, not an empty file.
func TestR18SourceKeepsBudgetShowFailureIsAnError(t *testing.T) {
	repo := repoWith(t, map[string]string{"a/a.go": "package a\n\n" + r11budget + r12pad})
	orig := gitIn
	defer func() { gitIn = orig }()
	gitIn = func(dir string, args ...string) (string, error) {
		if len(args) > 0 && args[0] == "show" {
			return "", errors.New("SIMULATED show failure")
		}
		return orig(dir, args...)
	}
	if keeps, err := sourceKeepsBudget(repo, "HEAD", "HEAD", "a"); err == nil || keeps || !strings.Contains(err.Error(), "SIMULATED") {
		t.Errorf("keeps=%v err=%v, want an error", keeps, err)
	}
}
