package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Security review of #562. Each test FAILS on 375e933.

// F1, end to end: export answers 0, keeps OUT and writes a marker for a text
// that still names the account.
func TestSec562ExportCertifiesATextThatStillNamesTheAccount(t *testing.T) {
	for name, text := range map[string]string{
		"trailing dot": "The home is /Users/alicia.\nSigned, alicia\n",
		"unc share":    `Measured on \\FILESERVER\alicia$\thesis\main.tex` + "\nSigned, alicia\n",
		"unc host":     `Measured on \\FILESERVER\share\Users\alicia\thesis\main.tex` + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			cfg := machine(t)
			src := write(t, "src.md", text)
			dst := filepath.Join(t.TempDir(), "out.md")
			var out, errOut bytes.Buffer
			code := run([]string{"export", "--no-self", src, dst}, &out, &errOut)
			got, _ := os.ReadFile(dst)
			leaked := strings.Contains(string(got), "alicia") || strings.Contains(string(got), "FILESERVER")
			if code == 0 && leaked {
				t.Errorf("exit 0 and OUT still private:\n%s", got)
			}
			if _, err := os.Stat(filepath.Join(cfg, "fleettools")); err == nil && leaked {
				t.Error("a provenance marker certifies it")
			}
		})
	}
}

// F1, --fix: the same texts are answered "N replacement(s)", status 1 (fixed),
// not 2 (still holds).
func TestSec562FixAnswersFixedOnATextThatStillNamesTheAccount(t *testing.T) {
	machine(t)
	p := write(t, "report.md", "The home is /Users/alicia.\nSigned, alicia\n")
	var out, errOut bytes.Buffer
	code := run([]string{"--no-self", "--fix", p}, &out, &errOut)
	got, _ := os.ReadFile(p)
	if code != 2 && strings.Contains(string(got), "alicia") {
		t.Errorf("exit %d and the file still names the account:\n%s", code, got)
	}
}

// F2. The table prints the private prefix — the account included — on stdout,
// with no --show. main.go:28 says why findings do not reprint what they found:
// the output is sometimes a public log.
func TestSec562TableDoesNotReprintThePrivatePrefix(t *testing.T) {
	machine(t)
	src := write(t, "src.md", caddyReport)
	dst := filepath.Join(t.TempDir(), "out.md")
	var out, errOut bytes.Buffer
	if code := run([]string{"export", "--no-self", src, dst}, &out, &errOut); code != 0 {
		t.Fatalf("exit %d stderr=%s", code, errOut.String())
	}
	if strings.Contains(out.String()+errOut.String(), "alicia") {
		t.Errorf("the output names the account the export removed:\n%s", out.String())
	}
}

// F7. The backup holds every private path, and --fix leaves it beside the
// report: inside a repository it is one `git add -A` away from being pushed.
func TestSec562FixKeepsNoBackupInsideARepository(t *testing.T) {
	machine(t)
	repo := t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(repo, "report.md")
	if err := os.WriteFile(p, []byte(caddyReport), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	run([]string{"--no-self", "--fix", p}, &out, &errOut)
	if b, err := os.ReadFile(p + backupSuffix); err == nil && strings.Contains(string(b), "/Users/alicia") {
		t.Errorf("the unredacted original now sits in the work tree of %s as %s", repo, filepath.Base(p)+backupSuffix)
	}
}
