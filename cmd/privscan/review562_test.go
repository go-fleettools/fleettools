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

// D1. The README's own motivating leak: an unpublished document's name under
// ~/Documents. The original privscan (no --fix) refuses the bare document name
// in prose; --fix keeps it in the path AND in the prose and reports success.
func TestReview562FixLeavesTheDocumentNameTheScanRefuses(t *testing.T) {
	machine(t)
	body := "measured on /Users/alicia/Documents/fairshare-b300/fairshare-b300.tex\n" +
		"see fairshare-b300.tex for the table\n"
	if n := len(privpath.ScanKnown(body, nil)); n < 2 {
		t.Fatalf("precondition: the scan refuses %d finding(s), want >= 2", n)
	}
	p := write(t, "report.md", body)
	var out, errOut bytes.Buffer
	code := run([]string{"--no-self", "--fix", p}, &out, &errOut)
	got, _ := os.ReadFile(p)
	if strings.Contains(string(got), "fairshare-b300") && !strings.Contains(errOut.String(), "still holds") {
		t.Errorf("exit %d: the private document name survives the fix with a success verdict:\n%s\nstdout:\n%s", code, got, out.String())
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
