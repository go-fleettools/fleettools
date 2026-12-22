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

// ⛔ Round 10b (L-new-2): the three export lines that name OUT show it with the
// home as ~, in each spelling of the same directory.
func TestR10ExportLinesNeverPrintTheHomeAccount(t *testing.T) {
	src := underHome(t, "see /Users/alicia/x\n")
	home := filepath.Dir(src)
	bad := filepath.Join(home, "bad.md")
	if err := os.WriteFile(bad, []byte("report by Aliciana\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	spell := func(name string) string {
		return home + string(filepath.Separator) + "." + string(filepath.Separator) + name
	}
	var out, errOut bytes.Buffer
	if code := run([]string{"export", "--no-self", src, spell("out1.md")}, &out, &errOut); code != 0 {
		t.Fatalf("export exit %d:\n%s%s", code, out.String(), errOut.String())
	}
	if code := run([]string{"export", "--no-self", src, spell("out1.md")}, &out, &errOut); code != 2 {
		t.Fatalf("overwrite exit %d, want 2", code)
	}
	if code := run([]string{"export", "--no-self", "--name", "alicia", bad, spell("out2.md")}, &out, &errOut); code != 1 {
		t.Fatalf("refusal exit %d", code)
	}
	all := out.String() + errOut.String()
	for _, want := range []string{"wrote ~", "exists", "REFUSED"} {
		if !strings.Contains(all, want) {
			t.Errorf("expected %q in:\n%s", want, all)
		}
	}
	if strings.Contains(all, "bobbyxname") {
		t.Errorf("the home account is in the output:\n%s", all)
	}
}

// tildeHome compares cleaned paths: a doubled separator or a `.` component is the
// same directory.
func TestR10TildeHomeComparesCleanedPaths(t *testing.T) {
	home := filepath.Join(t.TempDir(), "bobbyxname")
	t.Setenv("HOME", home)
	sep := string(filepath.Separator)
	for _, p := range []string{
		home + sep + "x.md",
		home + sep + sep + "x.md",
		home + sep + "." + sep + "x.md",
		home + sep + "sub" + sep + ".." + sep + "x.md",
	} {
		if got := tildeHome(p); got != "~"+sep+"x.md" {
			t.Errorf("tildeHome(%q) = %q", p, got)
		}
	}
	if got := tildeHome(home); got != "~" {
		t.Errorf("tildeHome(home) = %q, want ~", got)
	}
	for _, p := range []string{home + "x" + sep + "y", filepath.Join(filepath.Dir(home), "other", "y")} {
		if got := tildeHome(p); got != p {
			t.Errorf("tildeHome(%q) = %q, want it unchanged", p, got)
		}
	}
}

// ⛔ Round 10b (D1): end to end, an account of two words reached through `..`
// does not reach OUT.
func TestR10ExportTwoWordAccountAfterClimb(t *testing.T) {
	machine(t)
	src := write(t, "src.md", "see /Users/alicia/../Jeanx Dupontx/notes/x.txt here\n")
	dst := filepath.Join(t.TempDir(), "out.md")
	var out, errOut bytes.Buffer
	code := run([]string{"export", "--no-self", src, dst}, &out, &errOut)
	b, _ := os.ReadFile(dst)
	if code == 0 && (strings.Contains(string(b), "Dupontx") || strings.Contains(string(b), "Jeanx")) {
		t.Errorf("exit 0 and OUT holds the account: %q", b)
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
