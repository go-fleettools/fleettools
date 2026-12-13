package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// underHome makes HOME a directory named after an account and writes body in it,
// so the path the user types contains the account.
func underHome(t *testing.T, body string) (path string) {
	t.Helper()
	machine(t)
	home := filepath.Join(t.TempDir(), "bobbyxname")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	path = filepath.Join(home, "report.md")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// ⛔ Round 10 (L1): every --fix line that names the file shows it with the home
// as ~, so an absolute argument under home never puts the account in a log.
func TestR10FixLinesNeverPrintTheHomeAccount(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		args []string
		want string
	}{
		"clean":       {"nothing private here\n", nil, ": clean"},
		"replaced":    {"see /Users/alicia/x\n", nil, "replacement(s)"},
		"still-holds": {"report by Aliciana\n", []string{"--name", "alicia"}, "still holds"},
	} {
		t.Run(name, func(t *testing.T) {
			p := underHome(t, tc.body)
			var out, errOut bytes.Buffer
			run(append(append([]string{"--no-self", "--fix"}, tc.args...), p), &out, &errOut)
			all := out.String() + errOut.String()
			if !strings.Contains(all, tc.want) {
				t.Fatalf("expected %q in:\n%s", tc.want, all)
			}
			if strings.Contains(all, "bobbyxname") {
				t.Errorf("the home account is in the output:\n%s", all)
			}
		})
	}
}

// ⛔ Round 10 (L3): the export help says what happens, and OUT is never created.
func TestR10ExportHelpMatchesBehaviour(t *testing.T) {
	var out, errOut bytes.Buffer
	run([]string{"export", "--help"}, &out, &errOut)
	h := out.String() + errOut.String()
	if strings.Contains(h, "removes OUT") {
		t.Errorf("the help still says a leftover removes OUT:\n%s", h)
	}
	if !strings.Contains(h, "OUT is never created") {
		t.Errorf("the help does not say OUT is never created:\n%s", h)
	}
	src := write(t, "src.md", "report by Aliciana\n")
	dst := filepath.Join(t.TempDir(), "out.md")
	machine(t)
	if code := run([]string{"export", "--no-self", "--name", "alicia", src, dst}, &out, &errOut); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	if _, err := os.Lstat(dst); err == nil {
		t.Error("OUT exists after a refusal")
	}
}
