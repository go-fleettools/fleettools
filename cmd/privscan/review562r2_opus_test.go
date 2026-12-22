package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Review of #562 at 3e919d9 (opus, round 2). Each test FAILS on that head.

// R2-1, end to end. The user decided (F3) that the host of a share is private.
// --fix replaces the UNC path, keeps the host's bare name in the prose, and
// reports success: the re-scan holds Identities, which never holds a host.
func TestReview562R2FixKeepsTheUNCHostAndReportsSuccess(t *testing.T) {
	machine(t)
	body := `copied from \\FILESERVER\share\thesis\main.tex` + "\nask the admins of FILESERVER\n"
	p := write(t, "report.md", body)
	var out, errOut bytes.Buffer
	code := run([]string{"--no-self", "--fix", p}, &out, &errOut)
	got, _ := os.ReadFile(p)
	if strings.Contains(string(got), "FILESERVER") {
		t.Errorf("exit %d: the UNC host is still in the fixed file:\n%s\nstderr:\n%s", code, got, errOut.String())
	}
}

// Same input through export: OUT is certified and marked with the host in it.
func TestReview562R2ExportCertifiesTheUNCHost(t *testing.T) {
	machine(t)
	src := write(t, "report.md", `copied from \\FILESERVER\share\thesis\main.tex`+"\nask the admins of FILESERVER\n")
	dst := filepath.Join(t.TempDir(), "out.md")
	var out, errOut bytes.Buffer
	code := run([]string{"export", "--no-self", src, dst}, &out, &errOut)
	if got, err := os.ReadFile(dst); err == nil && strings.Contains(string(got), "FILESERVER") {
		t.Errorf("export exit %d certified a text that names the UNC host:\n%s", code, got)
	}
}

// R2-5. replaceFile renames a new file over the NAME it was given
// (fixfile.go:97). A second hard link to the same file keeps the original,
// private text, while --fix reports the file fixed. The in-place write it
// replaced updated every link.
func TestReview562R2FixLeavesTheOriginalBehindAHardLink(t *testing.T) {
	machine(t)
	p := write(t, "report.md", "measured on /Users/alicia/Documents/x.tex\n")
	q := filepath.Join(filepath.Dir(p), "copy.md")
	if err := os.Link(p, q); err != nil {
		t.Skip("no hard links here:", err)
	}
	var out, errOut bytes.Buffer
	if code := run([]string{"--no-self", "--fix", p}, &out, &errOut); code != 1 {
		t.Fatalf("--fix exit %d:\n%s%s", code, out.String(), errOut.String())
	}
	if got, _ := os.ReadFile(q); strings.Contains(string(got), "alicia") {
		t.Errorf("--fix reported success; the other link to the same file still holds the account:\n%s", got)
	}
}
