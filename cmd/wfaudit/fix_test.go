package main

import (
	"archive/zip"
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const fixtureWorkflow = `name: ci
on: push
permissions:
  contents: read
jobs:
  vulns:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v7
      - name: scan
        run: |
          set -eu
          GOTOOLCHAIN=auto go install golang.org/x/vuln/cmd/govulncheck@v1.9.0
          GOTOOLCHAIN=auto go install github.com/go-fleettools/fleettools/cmd/vulngate@v0.123.0
          echo done
  links:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v7
      - run: go run github.com/go-fleettools/fleettools/cmd/linkcheck@v0.88.0 --token-file x README.md
        working-directory: docs
      - run: |
          go run \
            github.com/go-fleettools/fleettools/cmd/linkcheck@v0.88.0 \
            --quiet
      - run: go install -trimpath github.com/a/b/cmd/one@v1.0.0 github.com/a/b/cmd/two@v1.0.0
      - run: go install tool
      - run: go install ./...
      - run: go run ./cmd/local
`

type call struct{ dir, args string }

// fakeGo records the go commands and writes the two files a real run would.
func fakeGo(calls *[]call) goRunner {
	return func(dir string, args ...string) error {
		*calls = append(*calls, call{filepath.Base(dir), strings.Join(args, " ")})
		if len(args) >= 2 && args[0] == "mod" && args[1] == "init" {
			return os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module "+args[2]+"\n"), 0o644)
		}
		if len(args) >= 2 && args[0] == "mod" && args[1] == "tidy" {
			return os.WriteFile(filepath.Join(dir, "go.sum"), []byte("sum\n"), 0o644)
		}
		return nil
	}
}

func fixtureRepo(t *testing.T, workflow string) string {
	t.Helper()
	dir := t.TempDir()
	wf := filepath.Join(dir, ".github", "workflows")
	if err := os.MkdirAll(wf, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wf, "ci.yml"), []byte(workflow), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestFixRewritesAndKeepsEachPin(t *testing.T) {
	dir := fixtureRepo(t, fixtureWorkflow)
	var calls []call
	var out bytes.Buffer
	changed, _, err := fixRepo(&out, dir, "github.com/o/r", fakeGo(&calls))
	if err != nil {
		t.Fatal(err)
	}

	// One side module per distinct version, named after its first tool.
	var got []string
	for _, c := range calls {
		got = append(got, c.dir+": "+c.args)
	}
	for _, want := range []string{
		"vulngate: mod init github.com/o/r/tools/vulngate",
		"vulngate: get -tool github.com/go-fleettools/fleettools/cmd/vulngate@v0.123.0",
		"linkcheck: get -tool github.com/go-fleettools/fleettools/cmd/linkcheck@v0.88.0",
		"govulncheck: get -tool golang.org/x/vuln/cmd/govulncheck@v1.9.0",
		"one: get -tool github.com/a/b/cmd/one@v1.0.0",
		"one: get -tool github.com/a/b/cmd/two@v1.0.0",
		"one: mod tidy",
	} {
		if !contains(got, want) {
			t.Errorf("missing go call %q in\n%s", want, strings.Join(got, "\n"))
		}
	}
	// vulngate and govulncheck must NOT share a module: two versions, two pins.
	if contains(got, "vulngate: get -tool golang.org/x/vuln/cmd/govulncheck@v1.9.0") {
		t.Error("tools with different pins landed in one side module")
	}

	b, err := os.ReadFile(filepath.Join(dir, ".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	ws := `"${{ github.workspace }}/tools/`
	for _, want := range []string{
		"GOTOOLCHAIN=auto go -C " + ws + "govulncheck\" install golang.org/x/vuln/cmd/govulncheck\n",
		"GOTOOLCHAIN=auto go -C " + ws + "vulngate\" install github.com/go-fleettools/fleettools/cmd/vulngate\n",
		"run: env \"$(go -C " + ws + "linkcheck\" tool -n github.com/go-fleettools/fleettools/cmd/linkcheck)\" --token-file x README.md\n",
		"\"$(go -C " + ws + "linkcheck\" tool -n \\\n            github.com/go-fleettools/fleettools/cmd/linkcheck)\" \\\n            --quiet\n",
		"go -C " + ws + "one\" install -trimpath github.com/a/b/cmd/one github.com/a/b/cmd/two\n",
		"      - run: go install tool\n",
		"      - run: go install ./...\n",
		"      - run: go run ./cmd/local\n",
		"          echo done\n",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("rewritten workflow lacks %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "@v") && strings.Contains(strings.ReplaceAll(s, "actions/checkout@v7", ""), "@v") {
		t.Errorf("a pin is left in the workflow:\n%s", s)
	}

	// The audit that found it is now silent, and so is a second fix.
	fs, err := Audit("ci.yml", b)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range fs {
		if f.Rule == "go-run-version" || f.Rule == "go-install-version" {
			t.Errorf("still reported after the fix: %v", f)
		}
	}
	for _, p := range []string{"tools/vulngate/go.mod", "tools/vulngate/go.sum", ".github/workflows/ci.yml"} {
		if !contains(changed, p) {
			t.Errorf("%s not in the changed list %v", p, changed)
		}
	}
	out.Reset()
	if _, _, err := fixRepo(&out, dir, "github.com/o/r", fakeGo(&calls)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "nothing to fix") {
		t.Errorf("second run: %q", out.String())
	}
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func TestFixTwoVersionsOfOneToolKeepBoth(t *testing.T) {
	dir := fixtureRepo(t, "on: push\njobs:\n  j:\n    runs-on: x\n    steps:\n"+
		"      - uses: actions/checkout@v7\n"+
		"      - run: go install example.com/m/cmd/t@v1.0.0\n"+
		"      - run: go install example.com/m/cmd/t@v2.0.0\n")
	var calls []call
	if _, _, err := fixRepo(&bytes.Buffer{}, dir, "github.com/o/r", fakeGo(&calls)); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, ".github", "workflows", "ci.yml"))
	s := string(b)
	if !strings.Contains(s, "/tools/t\" install example.com/m/cmd/t\n") || !strings.Contains(s, "/tools/t-v2.0.0\" install example.com/m/cmd/t\n") {
		t.Errorf("each step must read its own module:\n%s", s)
	}
}

func TestFixLeavesAMixedVersionCommandAlone(t *testing.T) {
	src := "on: push\njobs:\n  j:\n    runs-on: x\n    steps:\n      - uses: actions/checkout@v7\n      - run: go install a.com/x@v1.0.0 b.com/y@v2.0.0\n"
	dir := fixtureRepo(t, src)
	var out bytes.Buffer
	var calls []call
	if _, _, err := fixRepo(&out, dir, "github.com/o/r", fakeGo(&calls)); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, ".github", "workflows", "ci.yml"))
	if string(b) != src {
		t.Errorf("workflow changed:\n%s", b)
	}
	if !strings.Contains(out.String(), "left alone") {
		t.Errorf("no word about the skipped command: %q", out.String())
	}
}

// Two directories are refused and the first is left untouched. It sits before
// the zero-directory refusal on purpose: without the guard that case panics.
func TestFixRefusesTwoDirectoriesAndTouchesNeither(t *testing.T) {
	a, b := fixtureRepo(t, onePinWorkflow), fixtureRepo(t, onePinWorkflow)
	wf := filepath.Join(a, ".github", "workflows", "ci.yml")
	before, err := os.ReadFile(wf)
	if err != nil {
		t.Fatal(err)
	}
	var out, errw bytes.Buffer
	code := runFixWith(&out, &errw, fixOpts{}, []string{a, b}, fakeGo(new([]call)))
	if code != 2 || !strings.Contains(errw.String(), "exactly one") {
		t.Errorf("two directories: %d %q", code, errw.String())
	}
	if after, _ := os.ReadFile(wf); !bytes.Equal(before, after) {
		t.Error("the first directory's workflow was rewritten")
	}
	if _, err := os.Stat(filepath.Join(a, "tools")); err == nil {
		t.Error("the first directory got a tools/ side module")
	}
}

func TestFixCommandRefusals(t *testing.T) {
	var out, errw bytes.Buffer
	if code := run([]string{"--fix"}, &out, &errw, nil); code != 2 || !strings.Contains(errw.String(), "exactly one") {
		t.Errorf("--fix without a directory: %d %q", code, errw.String())
	}
	errw.Reset()
	if code := run([]string{"--fix", "a", "b"}, &out, &errw, nil); code != 2 || !strings.Contains(errw.String(), "exactly one") {
		t.Errorf("--fix with two directories: %d %q", code, errw.String())
	}
	errw.Reset()
	if code := run([]string{"--commit", t.TempDir()}, &out, &errw, nil); code != 2 {
		t.Errorf("--commit without --fix: %d", code)
	}
	if code := run([]string{"--fix", t.TempDir()}, &out, &errw, nil); code != 2 {
		t.Errorf("--fix on a directory with no workflows: %d", code)
	}
}

func TestSplitPin(t *testing.T) {
	for _, c := range []struct {
		in, pkg, ver string
		ok           bool
	}{
		{"example.com/x@v1.2.3", "example.com/x", "v1.2.3", true},
		{"example.com/x@", "", "", false},
		{"@v1", "", "", false},
		{"example.com/x", "", "", false},
		{"", "", "", false},
	} {
		if pkg, ver, ok := splitPin(c.in); pkg != c.pkg || ver != c.ver || ok != c.ok {
			t.Errorf("splitPin(%q) = %q, %q, %v", c.in, pkg, ver, ok)
		}
	}
}

func TestRunFixCommits(t *testing.T) {
	// commitFiles runs git itself, so the identity comes from the environment
	// (a CI runner has none configured).
	for k, v := range map[string]string{"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.com",
		"GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.com", "GITSAFE_ALLOW_VOLATILE": "1"} {
		t.Setenv(k, v)
	}
	git := func(dir string, args ...string) {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", dir}, args...)...)
		c.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com", "GITSAFE_ALLOW_VOLATILE=1")
		if b, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, b)
		}
	}
	dir := fixtureRepo(t, onePinWorkflow)
	git(dir, "init", "-q")
	var calls []call
	var out, errw bytes.Buffer
	if code := runFixWith(&out, &errw, fixOpts{commit: true}, []string{dir}, fakeGo(&calls)); code != 0 {
		t.Fatalf("exit %d: %s", code, errw.String())
	}
	if !strings.Contains(out.String(), "committed 3 file(s)") {
		t.Errorf("output: %q", out.String())
	}
	c := exec.Command("git", "-C", dir, "status", "--porcelain")
	b, err := c.Output()
	if err != nil || len(b) != 0 {
		t.Errorf("working tree not clean after --commit: %q %v", b, err)
	}
}

// zipModule writes a one-package module into a file:// GOPROXY layout.
func zipModule(t *testing.T, proxy, mod, ver string, files map[string]string) {
	t.Helper()
	d := filepath.Join(proxy, mod, "@v")
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(mod + "@" + ver + "/" + name)
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(body))
	}
	zw.Close()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(d, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(ver+".zip", buf.String())
	write(ver+".mod", files["go.mod"])
	write(ver+".info", `{"Version":"`+ver+`","Time":"2024-01-01T00:00:00Z"}`)
	write("list", ver+"\n")
}

// The real thing, with no network: the pinned tool is fetched into a cache
// from a file:// proxy by the fixer, and the rewritten command then runs with
// GOPROXY=off — the same witness as go-fleettools/.github#24 (tools/vuln).
func TestFixWithRealGoThenRunOffline(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the go command")
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go command")
	}
	proxy := t.TempDir()
	zipModule(t, proxy, "example.com/tool", "v1.0.0", map[string]string{
		"go.mod":      "module example.com/tool\n\ngo 1.24\n",
		"cmd/hi/m.go": "package main\n\nimport \"fmt\"\n\nfunc main() { fmt.Println(\"hi from the pinned tool\") }\n",
	})
	t.Setenv("GOPATH", t.TempDir())
	t.Setenv("GOFLAGS", "-modcacherw")
	t.Setenv("GOPROXY", "file://"+filepath.ToSlash(proxy))
	t.Setenv("GOSUMDB", "off")
	t.Setenv("GOTOOLCHAIN", "local")

	dir := fixtureRepo(t, "on: push\njobs:\n  j:\n    runs-on: x\n    steps:\n      - uses: actions/checkout@v7\n      - run: go run example.com/tool/cmd/hi@v1.0.0\n")
	if _, _, err := fixRepo(&bytes.Buffer{}, dir, "github.com/o/r", execGo); err != nil {
		t.Fatal(err)
	}
	mod, err := os.ReadFile(filepath.Join(dir, "tools", "hi", "go.mod"))
	if err != nil || !strings.Contains(string(mod), "tool example.com/tool/cmd/hi") || !strings.Contains(string(mod), "example.com/tool v1.0.0") {
		t.Fatalf("side module go.mod: %v\n%s", err, mod)
	}
	if _, err := os.Stat(filepath.Join(dir, "tools", "hi", "go.sum")); err != nil {
		t.Fatalf("go.sum: %v", err)
	}
	t.Setenv("GOPROXY", "off")
	// What the rewritten step runs: the tool's path from the side module,
	// then the tool itself.
	c := exec.Command("go", "-C", filepath.Join(dir, "tools", "hi"), "tool", "-n", "example.com/tool/cmd/hi")
	path, err := c.Output()
	if err != nil {
		t.Fatalf("go tool -n offline: %v", err)
	}
	bin := t.TempDir()
	t.Setenv("GOBIN", bin)
	if out, err := exec.Command("go", "-C", filepath.Join(dir, "tools", "hi"), "install", "example.com/tool/cmd/hi").CombinedOutput(); err != nil {
		t.Fatalf("go -C install offline: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(bin, "hi")); err != nil {
		if _, err2 := os.Stat(filepath.Join(bin, "hi.exe")); err2 != nil {
			t.Fatalf("go -C install wrote no binary: %v", err)
		}
	}
	b, err := exec.Command(strings.TrimSpace(string(path))).CombinedOutput()
	if err != nil || !strings.Contains(string(b), "hi from the pinned tool") {
		t.Fatalf("rewritten command offline: %v\n%s", err, b)
	}
}

func TestSplitPinAndSanitizeName(t *testing.T) {
	for _, c := range []struct {
		in, pkg, ver string
		ok           bool
	}{
		{"a.com/x@v1", "a.com/x", "v1", true},
		{"a.com/x@", "", "", false},
		{"@v1", "", "", false},
		{"a.com/x", "", "", false},
	} {
		pkg, ver, ok := splitPin(c.in)
		if pkg != c.pkg || ver != c.ver || ok != c.ok {
			t.Errorf("splitPin(%q) = %q %q %v", c.in, pkg, ver, ok)
		}
	}
	if got := sanitizeName("..."); got != "tools" {
		t.Errorf("sanitizeName(...) = %q", got)
	}
	if got := sanitizeName("a b/c"); got != "a-b-c" {
		t.Errorf("sanitizeName = %q", got)
	}
}

func TestExecGoReportsTheFailure(t *testing.T) {
	err := execGo(t.TempDir(), "no-such-subcommand")
	if err == nil || !strings.Contains(err.Error(), "no-such-subcommand") {
		t.Errorf("execGo: %v", err)
	}
	if err := execGo(t.TempDir(), "version"); err != nil {
		t.Errorf("execGo version: %v", err)
	}
}

const onePinWorkflow = "on: push\njobs:\n  j:\n    runs-on: x\n    steps:\n      - uses: actions/checkout@v7\n      - run: go install example.com/m/cmd/t@v1.0.0\n"

// Every go call of the fixer must stop it when it fails: five calls on a fresh
// side module (init, edit, get, tidy).
func TestFixStopsAtEachFailingGoCall(t *testing.T) {
	for n := 0; n < 4; n++ {
		dir := fixtureRepo(t, onePinWorkflow)
		calls := 0
		runner := func(d string, args ...string) error {
			calls++
			if calls-1 == n {
				return os.ErrInvalid
			}
			return fakeGo(new([]call))(d, args...)
		}
		if _, _, err := fixRepo(&bytes.Buffer{}, dir, "github.com/o/r", runner); err == nil {
			t.Errorf("failing call %d: no error", n)
		}
		b, _ := os.ReadFile(filepath.Join(dir, ".github", "workflows", "ci.yml"))
		if string(b) != onePinWorkflow {
			t.Errorf("failing call %d: the workflow was rewritten anyway", n)
		}
	}
}

func TestFixFileErrors(t *testing.T) {
	// A workflow that is not YAML.
	dir := fixtureRepo(t, "a: [\n")
	if _, _, err := fixRepo(&bytes.Buffer{}, dir, "m", fakeGo(new([]call))); err == nil {
		t.Error("unparsable workflow: no error")
	}
	// A directory that matches *.yml cannot be read.
	dir = fixtureRepo(t, onePinWorkflow)
	if err := os.Mkdir(filepath.Join(dir, ".github", "workflows", "d.yml"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := fixRepo(&bytes.Buffer{}, dir, "m", fakeGo(new([]call))); err == nil {
		t.Error("unreadable workflow: no error")
	}
	// tools exists as a file, so the side module cannot be made.
	dir = fixtureRepo(t, onePinWorkflow)
	if err := os.WriteFile(filepath.Join(dir, "tools"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	// A runner that writes nothing, so MkdirAll is the only step that can fail.
	if _, _, err := fixRepo(&bytes.Buffer{}, dir, "m", func(string, ...string) error { return nil }); err == nil {
		t.Error("tools is a file: no error")
	}
	wf := func(dir string) string { return filepath.Join(dir, ".github", "workflows", "ci.yml") }
	// The workflow cannot be written back.
	dir = fixtureRepo(t, onePinWorkflow)
	lock := func(d string, args ...string) error { return os.Chmod(wf(dir), 0o444) }
	if os.Geteuid() != 0 {
		if _, _, err := fixRepo(&bytes.Buffer{}, dir, "m", lock); err == nil {
			t.Error("read-only workflow: no error")
		}
	}
}

func TestSideModulePath(t *testing.T) {
	dir := t.TempDir()
	if got := sideModulePath(dir); !strings.HasPrefix(got, "example.invalid/") {
		t.Errorf("no origin: %q", got)
	}
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "https://github.com/o/r.git"}} {
		if b, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, b)
		}
	}
	if got := sideModulePath(dir); got != "github.com/o/r" {
		t.Errorf("origin: %q", got)
	}
}

func TestCommitFailures(t *testing.T) {
	// Not a repository: git add fails.
	if err := commitFiles(t.TempDir(), []string{"x"}, "m"); err == nil || !strings.Contains(err.Error(), "git add") {
		t.Errorf("no repository: %v", err)
	}
	// A repository whose pre-commit hook refuses: git commit fails.
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}} {
		if b, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, b)
		}
	}
	// A global core.hooksPath would override the repository's own hooks, so
	// point it at a directory holding the refusing hook.
	hooks := t.TempDir()
	if err := os.WriteFile(filepath.Join(hooks, "pre-commit"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "core.hooksPath")
	t.Setenv("GIT_CONFIG_VALUE_0", hooks)
	if err := os.WriteFile(filepath.Join(dir, "f"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := commitFiles(dir, []string{"f"}, "m"); err == nil || !strings.Contains(err.Error(), "git commit") {
		t.Errorf("refusing hook: %v", err)
	}
	// And runFixWith reports it with status 2.
	wfdir := fixtureRepo(t, onePinWorkflow)
	var errw bytes.Buffer
	if b, err := exec.Command("git", "-C", wfdir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, b)
	}
	if code := runFixWith(&bytes.Buffer{}, &errw, fixOpts{commit: true}, []string{wfdir}, fakeGo(new([]call))); code != 2 || !strings.Contains(errw.String(), "git commit") {
		t.Errorf("exit %d: %s", code, errw.String())
	}
}

func TestFixFlagWiring(t *testing.T) {
	// --fix on a repository with nothing pinned: exit 0, no go call.
	clean := fixtureRepo(t, "on: push\njobs:\n  j:\n    runs-on: x\n    steps:\n      - run: make\n")
	var out, errw bytes.Buffer
	if code := run([]string{"--fix", clean}, &out, &errw, nil); code != 0 || !strings.Contains(out.String(), "nothing to fix") {
		t.Errorf("--fix: exit %d, %q %q", code, out.String(), errw.String())
	}
	// Two directories are refused with a message, not a panic.
	out.Reset()
	errw.Reset()
	if code := run([]string{"--fix", clean, clean}, &out, &errw, nil); code != 2 || !strings.Contains(errw.String(), "exactly one") {
		t.Errorf("two dirs: exit %d, %q", code, errw.String())
	}
	// --commit alone is a usage error, not an audit (which would exit 0 here).
	out.Reset()
	errw.Reset()
	if code := run([]string{"--commit", clean}, &out, &errw, nil); code != 2 || !strings.Contains(errw.String(), "--commit and --trailer need --fix") {
		t.Errorf("--commit alone: exit %d, %q", code, errw.String())
	}
}
