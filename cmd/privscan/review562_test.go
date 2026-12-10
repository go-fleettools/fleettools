package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-fleettools/fleettools/internal/privpath"
)

// review562: a residual private name must never be followed by a success
// verdict. Each test below is a false clean on head 375e933.

// D1, as decided by the user (F3, 2026-12-10): document and folder names are
// KEPT; the account, the host and the share are private. The reviewer's original
// test asserted that --fix must remove the document name; this one pins the
// decision: --fix removes the account, keeps the names, and the final scan is
// clean. A path that still exposes an account is refused.
func TestReview562FixKeepsDocumentNamesAndRemovesTheAccount(t *testing.T) {
	machine(t)
	body := "measured on /Users/alicia/Documents/fairshare-b300/fairshare-b300.tex\n" +
		"see fairshare-b300.tex for the table\n"
	if n := len(privpath.ScanKnown(body, nil)); n < 2 {
		t.Fatalf("precondition: the scan refuses %d finding(s), want >= 2", n)
	}
	p := write(t, "report.md", body)
	var out, errOut bytes.Buffer
	if code := run([]string{"--no-self", "--fix", p}, &out, &errOut); code != 1 {
		t.Fatalf("--fix exit %d, want 1 (replaced):\n%s%s", code, out.String(), errOut.String())
	}
	got, _ := os.ReadFile(p)
	if strings.Contains(string(got), "alicia") {
		t.Errorf("the account survived the fix:\n%s", got)
	}
	if !strings.Contains(string(got), "Documents/fairshare-b300/fairshare-b300.tex") {
		t.Errorf("the document and folder names were not kept:\n%s", got)
	}
	out.Reset()
	errOut.Reset()
	if code := run([]string{"--no-self", p}, &out, &errOut); code != 0 {
		t.Errorf("the final scan exit %d, want 0:\n%s%s", code, out.String(), errOut.String())
	}
	// A path that still exposes the account is refused.
	q := write(t, "again.md", "see /Users/alicia/Documents/fairshare-b300/x.tex\n")
	out.Reset()
	errOut.Reset()
	if code := run([]string{"--no-self", q}, &out, &errOut); code != 1 {
		t.Errorf("a path with the account exit %d, want 1 (refused)", code)
	}
}

// D2. A UNC share names a person; its share name standing alone in the prose is
// refused by the scan, removed by the old RedactKnown, and kept by --fix, whose
// residual check only re-hunts Accounts(text) (home paths), never UNC shares.
func TestReview562FixLeavesTheUNCShareNameInProse(t *testing.T) {
	machine(t)
	body := `copied from \\FILESRV\alicia$\thesis\main.tex` + "\n-- alicia\n"
	p := write(t, "report.md", body)
	var out, errOut bytes.Buffer
	code := run([]string{"--no-self", "--fix", p}, &out, &errOut)
	got, _ := os.ReadFile(p)
	if strings.Contains(string(got), "alicia") && !strings.Contains(errOut.String(), "still holds") {
		t.Errorf("exit %d: the share owner's name survives with a success verdict:\n%s\nstdout:\n%s", code, got, out.String())
	}
}

// D2, export: the same text is "exported" (exit 0) with the name inside.
func TestReview562ExportKeepsTheUNCShareName(t *testing.T) {
	machine(t)
	dir := t.TempDir()
	src := filepath.Join(dir, "src.md")
	if err := os.WriteFile(src, []byte(`copied from \\FILESRV\alicia$\thesis\main.tex`+"\n-- alicia\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dir, "out.md")
	var out, errOut bytes.Buffer
	code := runExport(&out, &errOut, options{}, src, dst)
	got, _ := os.ReadFile(dst)
	if code == 0 && strings.Contains(string(got), "alicia") {
		t.Errorf("export exit 0 with the share owner's name in OUT:\n%s", got)
	}
}
