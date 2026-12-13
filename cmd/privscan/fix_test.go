package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-fleettools/fleettools/internal/privpath"
)

const cloneRoot = "/Users/alicia/Documents/VCS/GIT/localhost/mholt-caddy-l4-audit"

// caddyReport has the shapes of the 2026-12-10 incident.
const caddyReport = "## Proof\n" +
	"goroutine 1 [running]:\n" +
	"\t/Users/alicia/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.27.4.darwin-arm64/src/testing/testing.go:1890 +0x4\n" +
	"\t" + cloneRoot + "/layer4/server.go:88 +0x1\n" +
	"\t" + cloneRoot + "/layer4/server.go:90 +0x2\n" +
	"The layer4 package keeps server.go small; layer4 and server.go again.\n"

// machine installs a synthetic environment: a fake clone, a private config dir.
func machine(t *testing.T) (config string) {
	t.Helper()
	old, oldCfg := envFor, configDir
	envFor = func() privpath.Env {
		return privpath.Env{Clone: func(p, _ string) (string, string, bool) {
			if strings.HasPrefix(p, cloneRoot+"/") {
				return cloneRoot, "github.com/mholt/caddy-l4", true
			}
			return "", "", false
		}}
	}
	config = t.TempDir()
	configDir = func() (string, error) { return config, nil }
	t.Cleanup(func() { envFor, configDir = old, oldCfg })
	return config
}

func TestFixKeepsProseAndWritesTheBackup(t *testing.T) {
	machine(t)
	p := write(t, "report.md", caddyReport)
	var out, errOut bytes.Buffer
	if code := run([]string{"--no-self", "--fix", p}, &out, &errOut); code != 1 {
		t.Fatalf("exit %d stderr=%s", code, errOut.String())
	}
	got, _ := os.ReadFile(p)
	want := "## Proof\n" +
		"goroutine 1 [running]:\n" +
		"\t$GOROOT/src/testing/testing.go:1890 +0x4\n" +
		"\tgithub.com/mholt/caddy-l4/layer4/server.go:88 +0x1\n" +
		"\tgithub.com/mholt/caddy-l4/layer4/server.go:90 +0x2\n" +
		"The layer4 package keeps server.go small; layer4 and server.go again.\n"
	if string(got) != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	bp, _ := backupPath(p)
	bak, err := os.ReadFile(bp)
	if err != nil || string(bak) != caddyReport {
		t.Errorf("the original was not kept: %v", err)
	}
	// The default is to leave a private directory name alone, and to say so.
	if !strings.Contains(errOut.String(), "left in the prose") {
		t.Errorf("no note about the clone directory name:\n%s", errOut.String())
	}
}

func TestFixRefusesToOverwriteABackup(t *testing.T) {
	machine(t)
	p := write(t, "report.md", caddyReport)
	bp, err := backupPath(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(bp), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bp, []byte("earlier original"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := run([]string{"--no-self", "--fix", p}, &out, &errOut); code != 2 {
		t.Fatalf("exit %d, want 2", code)
	}
	if got, _ := os.ReadFile(p); string(got) != caddyReport {
		t.Error("the file was rewritten although the backup could not be written")
	}
	if got, _ := os.ReadFile(bp); string(got) != "earlier original" {
		t.Error("an existing backup was overwritten")
	}
}

func TestFixPrintsTheTableBeforeTheVerdictSortedByCount(t *testing.T) {
	machine(t)
	p := write(t, "report.md", caddyReport)
	var out, errOut bytes.Buffer
	// --show: the raw rows hold the private prefix, which the default table no
	// longer prints (see TestTableWithoutShowHoldsNoPrivateText).
	run([]string{"--no-self", "--fix", "--show", p}, &out, &errOut)
	s := out.String()
	table := strings.Index(s, "REPLACED STRINGS")
	verdict := strings.Index(s, "3 replacement(s); original kept as")
	if table < 0 || verdict < 0 || table > verdict {
		t.Fatalf("table must precede the verdict:\n%s", s)
	}
	big := strings.Index(s, "    2  "+cloneRoot)
	small := strings.Index(s, "    1  /Users/alicia/go/pkg/mod/golang.org/toolchain@")
	if big < 0 || small < 0 || big > small {
		t.Errorf("rows missing or not sorted by count:\n%s", s)
	}
	if !strings.Contains(s, "NOT readability") {
		t.Errorf("the table does not say clean is not readability:\n%s", s)
	}
}

func TestFixElidesAPrivateDirectoryOnlyWithAPublicRepo(t *testing.T) {
	machine(t)
	body := "I audited in mholt-caddy-l4-audit.\n" + cloneRoot + "/layer4/server.go\n"
	old := ghAPI
	t.Cleanup(func() { ghAPI = old })
	for _, c := range []struct {
		name, tree string
		err        error
		want       string
	}{
		{"absent from the repo", `{"tree":[{"path":"layer4/server.go"}],"truncated":false}`, nil, "I audited in <name elided>."},
		{"present in the repo", `{"tree":[{"path":"mholt-caddy-l4-audit/x"}],"truncated":false}`, nil, "I audited in mholt-caddy-l4-audit."},
		{"truncated tree", `{"tree":[],"truncated":true}`, nil, "I audited in mholt-caddy-l4-audit."},
		{"unreadable", ``, errors.New("403"), "I audited in mholt-caddy-l4-audit."},
	} {
		ghAPI = func(...string) ([]byte, error) { return []byte(c.tree), c.err }
		p := write(t, "b.md", body)
		var out, errOut bytes.Buffer
		run([]string{"--no-self", "--fix", "--repo", "mholt/caddy-l4", p}, &out, &errOut)
		got, _ := os.ReadFile(p)
		if !strings.HasPrefix(string(got), c.want+"\n") {
			t.Errorf("%s: got %q", c.name, got)
		}
		if !strings.Contains(string(got), "github.com/mholt/caddy-l4/layer4/server.go") {
			t.Errorf("%s: path not rewritten: %q", c.name, got)
		}
	}
	// No --repo: the name is never elided, and the API is never asked.
	ghAPI = func(...string) ([]byte, error) { t.Error("the API was called without --repo"); return nil, nil }
	p := write(t, "b.md", body)
	var out, errOut bytes.Buffer
	run([]string{"--no-self", "--fix", p}, &out, &errOut)
	if got, _ := os.ReadFile(p); !strings.HasPrefix(string(got), "I audited in mholt-caddy-l4-audit.") {
		t.Errorf("elided without --repo: %q", got)
	}
}

func TestFixWithOrgIsStillRefused(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"--fix", "--org", "o", "f.md"}, &out, &errOut); code != 2 {
		t.Errorf("exit %d, want 2", code)
	}
}

func TestExportWritesOutAndTheMarker(t *testing.T) {
	cfg := machine(t)
	src := write(t, "src.md", caddyReport)
	dst := filepath.Join(t.TempDir(), "out.md")
	var out, errOut bytes.Buffer
	if code := run([]string{"export", "--no-self", src, dst}, &out, &errOut); code != 0 {
		t.Fatalf("exit %d stderr=%s", code, errOut.String())
	}
	if got, _ := os.ReadFile(src); string(got) != caddyReport {
		t.Error("export touched SRC")
	}
	got, err := os.ReadFile(dst)
	if err != nil || !strings.Contains(string(got), "$GOROOT/src/testing/testing.go:1890") {
		t.Fatalf("OUT: %v %q", err, got)
	}
	sum := sha256.Sum256(got)
	m, err := os.ReadFile(filepath.Join(cfg, "fleettools", "privscan", "exports", hex.EncodeToString(sum[:])))
	if err != nil || !strings.Contains(string(m), hex.EncodeToString(sum[:])) {
		t.Errorf("no provenance marker for OUT: %v", err)
	}
	if !strings.Contains(out.String(), "REPLACED STRINGS") {
		t.Errorf("no table:\n%s", out.String())
	}
}

func TestExportRefusesOnAResidualMatchAndRemovesOut(t *testing.T) {
	cfg := machine(t)
	// The account sits INSIDE A WORD of the TAIL of the path, which is kept as
	// public text and not elided (an account standing as a token is): the re-scan
	// must catch it.
	src := write(t, "src.md", "see /Users/alicia/notes/xalicia-private/x.md\n")
	dst := filepath.Join(t.TempDir(), "out.md")
	var out, errOut bytes.Buffer
	if code := run([]string{"export", "--no-self", src, dst}, &out, &errOut); code != 1 {
		t.Fatalf("exit %d, want 1; stderr=%s", code, errOut.String())
	}
	if _, err := os.Stat(dst); !os.IsNotExist(err) {
		t.Error("OUT was not removed")
	}
	if _, err := os.Stat(filepath.Join(cfg, "fleettools")); !os.IsNotExist(err) {
		t.Error("a marker was written for a refused export")
	}
	if !strings.Contains(errOut.String(), "REFUSED") {
		t.Errorf("no refusal:\n%s", errOut.String())
	}
	if strings.Contains(errOut.String(), "alicia") {
		t.Errorf("the refusal reprinted the account:\n%s", errOut.String())
	}
}

func TestExportRefusalsThatKeepTheirFiles(t *testing.T) {
	machine(t)
	src := write(t, "src.md", "plain\n")
	existing := write(t, "out.md", "precious")
	for name, args := range map[string][]string{
		"existing out": {"export", src, existing},
		"same file":    {"export", src, src},
		"missing src":  {"export", filepath.Join(t.TempDir(), "absent"), filepath.Join(t.TempDir(), "o")},
		"one operand":  {"export", src},
	} {
		var out, errOut bytes.Buffer
		if code := run(args, &out, &errOut); code != 2 {
			t.Errorf("%s: exit %d, want 2", name, code)
		}
	}
	if got, _ := os.ReadFile(existing); string(got) != "precious" {
		t.Error("an existing OUT was overwritten")
	}
	if got, _ := os.ReadFile(src); string(got) != "plain\n" {
		t.Error("SRC was touched")
	}
}

func TestExportRemovesOutWhenTheMarkerCannotBeWritten(t *testing.T) {
	machine(t)
	cfg := t.TempDir()
	blocker := filepath.Join(cfg, "file")
	os.WriteFile(blocker, []byte("x"), 0o644)
	configDir = func() (string, error) { return blocker, nil } // a file where a directory is needed
	src := write(t, "src.md", "plain\n")
	dst := filepath.Join(t.TempDir(), "o.md")
	var out, errOut bytes.Buffer
	if code := run([]string{"export", src, dst}, &out, &errOut); code != 2 {
		t.Errorf("exit %d, want 2", code)
	}
	if _, err := os.Stat(dst); !os.IsNotExist(err) {
		t.Error("an export without a marker was left behind")
	}
}

func TestReadBoundedRefusesAHugeInput(t *testing.T) {
	p := filepath.Join(t.TempDir(), "big")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxInput + 1); err != nil {
		t.Skip("sparse files unsupported")
	}
	f.Close()
	if _, err := readBounded(p); err == nil {
		t.Error("an input over the bound was read")
	}
}

func TestFixOnACleanFileSaysCleanAndKeepsNoBackup(t *testing.T) {
	machine(t)
	p := write(t, "clean.md", "nothing private here\n")
	var out, errOut bytes.Buffer
	if code := run([]string{"--no-self", "--fix", p}, &out, &errOut); code != 0 {
		t.Fatalf("exit %d stderr=%s", code, errOut.String())
	}
	if !strings.Contains(out.String(), tildeHome(p)+": clean") {
		t.Errorf("no clean verdict:\n%s", out.String())
	}
	bp, _ := backupPath(p)
	if _, err := os.Stat(bp); err == nil {
		t.Error("a backup was written for a file with nothing to replace")
	}
	if strings.Contains(out.String(), "replacement(s)") {
		t.Errorf("a clean file reported replacements:\n%s", out.String())
	}
}

func TestFixUnwritableFileIsNamedAndItsOriginalIsKept(t *testing.T) {
	machine(t)
	if os.Geteuid() == 0 {
		t.Skip("root writes through mode 0o400")
	}
	p := write(t, "report.md", caddyReport)
	if err := os.Chmod(p, 0o400); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := run([]string{"--no-self", "--fix", p}, &out, &errOut); code != 2 {
		t.Fatalf("exit %d, want 2; stderr=%s", code, errOut.String())
	}
	if !strings.Contains(errOut.String(), "the original is untouched") {
		t.Errorf("refusal does not say the original is untouched:\n%s", errOut.String())
	}
	if got, _ := os.ReadFile(p); string(got) != caddyReport {
		t.Error("the file changed although it could not be written")
	}
	if strings.Contains(out.String(), "replacement(s)") {
		t.Errorf("a failed write printed a success verdict:\n%s", out.String())
	}
}

func TestFixSaysSoWhenAFindingSurvivesTheRewrite(t *testing.T) {
	machine(t)
	// The tail of a path is kept as public text, and here it holds a second home
	// path: the rewrite removes the first prefix only, so the re-scan must find
	// /home/bobby/x and refuse to call the file fixed.
	p := write(t, "report.md", "/Users/alicia/notes/home/bobby/x\n")
	var out, errOut bytes.Buffer
	code := run([]string{"--no-self", "--fix", p}, &out, &errOut)
	if code != 2 {
		t.Fatalf("exit %d, want 2; out=%s err=%s", code, out.String(), errOut.String())
	}
	if !strings.Contains(errOut.String(), "still holds 1 finding(s) after the fix") {
		t.Errorf("no residual refusal:\n%s", errOut.String())
	}
	if strings.Contains(out.String(), "original kept as") {
		t.Errorf("a residual finding printed the success verdict:\n%s", out.String())
	}
}
