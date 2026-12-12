package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-fleettools/fleettools/internal/privpath"
)

// Security review r3 of #562 at d4b74a6. All names are synthetic.

// r3export runs export and returns the exit code and OUT ("" when not written).
func r3export(t *testing.T, body string, flags ...string) (int, string, string) {
	t.Helper()
	machine(t)
	src := write(t, "src.md", body)
	dst := filepath.Join(t.TempDir(), "out.md")
	var out, errOut bytes.Buffer
	args := append([]string{"export", "--no-self"}, flags...)
	code := run(append(args, src, dst), &out, &errOut)
	got, _ := os.ReadFile(dst)
	return code, string(got), out.String() + errOut.String()
}

// S1. The account alphabet has no underscore: the match stops at it, the first
// half becomes "~" and the second half is published and certified.
func TestSecR3UnderscoreAccountIsHalfPublished(t *testing.T) {
	code, got, _ := r3export(t, "built in /Users/alicia_dupont/Documents/thesis/main.tex\n")
	t.Logf("exit %d, OUT=%q", code, got)
	if code == 0 && strings.Contains(got, "dupont") {
		t.Errorf("exit 0 and OUT holds half of the account: %q", got)
	}
}

// S1 with the account supplied (what --self does for the running account): the
// known name straddles the piece boundary, so neither the prose pass nor the
// re-scan sees it.
func TestSecR3UnderscoreAccountKnownIsStillHalfPublished(t *testing.T) {
	code, got, _ := r3export(t, "built in /Users/alicia_dupont/Documents/thesis/main.tex\n", "--name", "alicia_dupont")
	t.Logf("exit %d, OUT=%q", code, got)
	if code == 0 && strings.Contains(got, "dupont") {
		t.Errorf("exit 0 and OUT holds half of the known account: %q", got)
	}
}

// S1, --fix: answered "fixed".
func TestSecR3UnderscoreAccountFix(t *testing.T) {
	machine(t)
	p := write(t, "r.md", "built in /Users/alicia_dupont/Documents/thesis/main.tex\n")
	var out, errOut bytes.Buffer
	code := run([]string{"--no-self", "--name", "alicia_dupont", "--fix", p}, &out, &errOut)
	got, _ := os.ReadFile(p)
	t.Logf("exit %d, file=%q", code, got)
	if code != 2 && strings.Contains(string(got), "dupont") {
		t.Errorf("exit %d and the file holds half of the account: %q", code, got)
	}
}

// S1b. Same class: a network account `name@realm`.
func TestSecR3AtAccountIsHalfPublished(t *testing.T) {
	code, got, _ := r3export(t, "built in /Users/alicia@corp.example/Documents/main.tex\n")
	t.Logf("exit %d, OUT=%q", code, got)
	if code == 0 && strings.Contains(got, "corp.example") {
		t.Errorf("exit 0 and OUT holds the realm of the account: %q", got)
	}
}

// S2. A Windows path with escaped backslashes (JSON, Go literals, most logs) is
// read by no pattern at all: certified untouched.
func TestSecR3EscapedWindowsPathIsCertified(t *testing.T) {
	code, got, _ := r3export(t, `{"file": "C:\\Users\\alicia\\Documents\\thesis.tex"}`+"\n")
	t.Logf("exit %d, OUT=%q", code, got)
	if code == 0 && strings.Contains(got, "alicia") {
		t.Errorf("exit 0 and OUT names the account: %q", got)
	}
}

// S3. The bare hunt folds case but not Unicode normalisation: an account read
// precomposed (NFC) in the path and written decomposed (NFD, what macOS file
// APIs return) in the prose survives.
func TestSecR3DecomposedAccountSurvives(t *testing.T) {
	nfc := "jos\u00e9phine"
	nfd := "jose\u0301phine"
	code, got, _ := r3export(t, "in /Users/"+nfc+"/Documents/a.tex\nsigned "+nfd+"\n")
	t.Logf("exit %d, OUT=%q", code, got)
	if code == 0 && strings.Contains(got, nfd) {
		t.Errorf("exit 0 and OUT holds the decomposed account: %q", got)
	}
}

// Round 5 (O3): an account standing as a token inside a kept tail is ELIDED, not
// refused: the tail is public text, the account in it is not.
func TestSecR3AccountInTailIsElided(t *testing.T) {
	code, got, _ := r3export(t, "in /Users/alicia/Documents/alicia-thesis/main.tex\n")
	t.Logf("exit %d, OUT=%q", code, got)
	if code != 0 || strings.Contains(strings.ToLower(got), "alicia") {
		t.Errorf("exit %d, OUT names the account in the kept tail: %q", code, got)
	}
}

// Control: an account inside a larger token of a kept tail (not a token of its
// own, so not elided) is REFUSED by the re-scan (fail closed).
func TestSecR3ControlAccountInsideATailWordIsRefused(t *testing.T) {
	code, got, _ := r3export(t, "in /Users/alicia/Documents/xalicia-thesis/main.tex\n")
	t.Logf("exit %d, OUT=%q", code, got)
	if code == 0 {
		t.Errorf("exit 0 with the account in the kept tail: %q", got)
	}
}

// Control: account inside an email and a URL is elided.
func TestSecR3ControlAccountInEmailAndURL(t *testing.T) {
	code, got, _ := r3export(t, "in /Users/alicia/x.tex\nmail Alicia@example.org see https://example.org/~ALICIA/p\n")
	t.Logf("exit %d, OUT=%q", code, got)
	if code != 0 || strings.Contains(strings.ToLower(got), "alicia") {
		t.Errorf("exit %d, OUT=%q", code, got)
	}
}

// S5. The re-scan is names x lines: N distinct accounts on N lines.
func TestSecR3RescanCostNamesTimesLines(t *testing.T) {
	gen := func(n int) string {
		var b strings.Builder
		for i := 0; i < n; i++ {
			fmt.Fprintf(&b, "see /Users/acct%07d/x.go for more\n", i)
		}
		return b.String()
	}
	cost := func(n int) time.Duration {
		text := gen(n)
		ids := privpath.Identities(text)
		res := privpath.Rewrite(text, nil, privpath.Env{})
		t0 := time.Now()
		privpath.ScanKnown(res.Text, ids)
		return time.Since(t0)
	}
	a, b := cost(3000), cost(12000)
	t.Logf("3000 lines: %v; 12000 lines: %v; ratio %.1f (linear = 4)", a, b, float64(b)/float64(a))
	if float64(b)/float64(a) > 10 {
		t.Errorf("4x the input costs %.1fx", float64(b)/float64(a))
	}
}
