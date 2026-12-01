package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const noPinWorkflow = "on: push\njobs:\n  j:\n    runs-on: x\n    steps:\n      - run: echo hi\n"

// The flags of --fix may follow the directory: with the standard library's
// rule (flags stop at the first operand) --commit became a second operand and
// the command refused with "exactly one repository directory".
func TestFixTakesFlagsInAnyPosition(t *testing.T) {
	dir := fixtureRepo(t, noPinWorkflow)
	for _, args := range [][]string{
		{"--fix", dir, "--commit"},
		{"--commit", "--fix", dir},
		{dir, "--fix", "--commit"},
		{"--fix", dir, "--commit", "--trailer", "Co-Authored-By: A <a@example.com>", "--trailer", "Reviewed-by: B"},
		{"--trailer=Co-Authored-By: A <a@example.com>", "--fix", "--commit", dir},
	} {
		var out, errw bytes.Buffer
		if code := run(args, &out, &errw, nil); code != 0 {
			t.Errorf("%q: exit %d: %s", args, code, errw.String())
			continue
		}
		if !strings.Contains(out.String(), "nothing to fix") {
			t.Errorf("%q: output %q", args, out.String())
		}
	}
}

func TestTrailerNeedsFix(t *testing.T) {
	var out, errw bytes.Buffer
	if code := run([]string{t.TempDir(), "--trailer", "A: b"}, &out, &errw, nil); code != 2 || !strings.Contains(errw.String(), "need --fix") {
		t.Errorf("--trailer without --fix: %d %q", code, errw.String())
	}
}

func TestTrailerNeedsCommit(t *testing.T) {
	dir := fixtureRepo(t, onePinWorkflow)
	var out, errw bytes.Buffer
	code := runFixWith(&out, &errw, fixOpts{trailers: []string{"A: b"}}, []string{dir}, fakeGo(new([]call)))
	if code != 2 || !strings.Contains(errw.String(), "--trailer needs --commit") {
		t.Errorf("%d %q", code, errw.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "tools")); err == nil {
		t.Error("a refused run still wrote tools/")
	}
}

func TestTrailerShapeIsChecked(t *testing.T) {
	for _, bad := range []string{"nocolon", ": value", "Key:", "Key:   ", "bad key: v", "-Key: v", ""} {
		dir := fixtureRepo(t, onePinWorkflow)
		var out, errw bytes.Buffer
		code := runFixWith(&out, &errw, fixOpts{commit: true, trailers: []string{"Ok: fine", bad}}, []string{dir}, fakeGo(new([]call)))
		if code != 2 || !strings.Contains(errw.String(), "is not \"Key: value\"") {
			t.Errorf("%q: %d %q", bad, code, errw.String())
		}
		if _, err := os.Stat(filepath.Join(dir, "tools")); err == nil {
			t.Errorf("%q: a refused run still wrote tools/", bad)
		}
	}
}

func TestFloating(t *testing.T) {
	for v, want := range map[string]bool{
		"latest": true, "master": true, "main": true, "v1": true, "v1.2": true,
		"v1.2.3": false, "v1.2.3-rc.1": false, "v0.0.0-20200101000000-abcdefabcdef": false,
	} {
		if got := floating(v); got != want {
			t.Errorf("floating(%q) = %v", v, got)
		}
	}
}

func TestResolvedVersion(t *testing.T) {
	gomod := []byte("module x\n\nrequire (\n\texample.com/a v1.0.0\n\texample.com/a/b v1.5.0\n\texample.com/m v0.3.0\n)\n")
	rev := []byte("module x\n\nrequire (\n\texample.com/a/b v1.5.0\n\texample.com/a v1.0.0\n)\n")
	for _, c := range []struct {
		mod       []byte
		pkg, want string
	}{
		{gomod, "example.com/a/b/c", "v1.5.0"},
		{gomod, "example.com/a/z", "v1.0.0"},
		{gomod, "example.com/a", "v1.0.0"},
		{gomod, "example.com/a/b", "v1.5.0"},
		{rev, "example.com/a/b/c", "v1.5.0"},
		{rev, "example.com/a/z", "v1.0.0"},
	} {
		got, err := resolvedVersion(c.mod, c.pkg)
		if err != nil || got != c.want {
			t.Errorf("resolvedVersion(%q) = %q, %v; want %s", c.pkg, got, err, c.want)
		}
	}
	// example.com/m is not a parent of example.com/mm/cmd: a prefix of the
	// text is not a prefix of the path.
	if v, err := resolvedVersion(gomod, "example.com/mm/cmd"); err == nil {
		t.Errorf("a sibling module answered %q", v)
	}
	if _, err := resolvedVersion([]byte("module x\n"), "example.com/a"); err == nil {
		t.Error("an empty go.mod answered")
	}
	if _, err := resolvedVersion([]byte("require (\n"), "example.com/a"); err == nil {
		t.Error("an unparsable go.mod answered")
	}
}

// latestGo is fakeGo for a tool asked for @latest: `go get` leaves the version
// it resolved in go.mod, as the real one does.
func latestGo(calls *[]call) goRunner {
	base := fakeGo(calls)
	return func(dir string, args ...string) error {
		if err := base(dir, args...); err != nil {
			return err
		}
		if len(args) > 0 && args[0] == "get" {
			return os.WriteFile(filepath.Join(dir, "go.mod"),
				[]byte("module m\n\nrequire (\n\texample.com/m v1.4.2\n\texample.com/other v1.9.9\n)\n"), 0o644)
		}
		return nil
	}
}

const latestWorkflow = "on: push\njobs:\n  j:\n    runs-on: x\n    steps:\n      - uses: actions/checkout@v7\n      - run: go install example.com/m/cmd/t@latest\n"

func TestLatestIsReportedAndRecorded(t *testing.T) {
	for k, v := range map[string]string{"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.com",
		"GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.com", "GITSAFE_ALLOW_VOLATILE": "1"} {
		t.Setenv(k, v)
	}
	dir := fixtureRepo(t, latestWorkflow)
	if b, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, b)
	}
	var out, errw bytes.Buffer
	opt := fixOpts{commit: true, trailers: []string{"Co-Authored-By: A <a@example.com>", "Reviewed-by: B"}}
	if code := runFixWith(&out, &errw, opt, []string{dir}, latestGo(new([]call))); code != 0 {
		t.Fatalf("exit %d: %s", code, errw.String())
	}
	const pinned = "pinned example.com/m/cmd/t@latest → v1.4.2"
	if !strings.Contains(out.String(), pinned+"\n") {
		t.Errorf("stdout lacks the pin: %q", out.String())
	}
	b, err := exec.Command("git", "-C", dir, "log", "-1", "--format=%B").Output()
	if err != nil {
		t.Fatal(err)
	}
	want := "ci: read pinned tools from a tools/ side module, not go run/install pkg@version\n\n" +
		"`go run`/`go install pkg@version` also looks up the deprecation of the module's NEWEST\n" +
		"release against sum.golang.org, so a fresh tag turns CI red for ~30 minutes.\n" +
		"Written by wfaudit --fix (go-fleettools/fleettools).\n\n" +
		pinned + "\n\n" +
		"Co-Authored-By: A <a@example.com>\nReviewed-by: B"
	if got := strings.TrimSpace(string(b)); got != want {
		t.Errorf("commit message:\n%s\nwant:\n%s", got, want)
	}
	tr, err := exec.Command("git", "-C", dir, "log", "-1", "--format=%(trailers:key=Co-Authored-By,valueonly)").Output()
	if err != nil || strings.TrimSpace(string(tr)) != "A <a@example.com>" {
		t.Errorf("git does not read the trailer: %q %v", tr, err)
	}
}

// A semver pin is already the version: nothing to report, no extra paragraph.
func TestPinnedVersionsReportNothing(t *testing.T) {
	dir := fixtureRepo(t, fixtureWorkflow)
	var out bytes.Buffer
	_, pinned, err := fixRepo(&out, dir, "github.com/o/r", fakeGo(new([]call)))
	if err != nil || len(pinned) != 0 || strings.Contains(out.String(), "pinned ") {
		t.Errorf("pinned %q, out %q, err %v", pinned, out.String(), err)
	}
}

func TestLatestFailures(t *testing.T) {
	// go get that leaves no requirement behind: the version cannot be read.
	dir := fixtureRepo(t, latestWorkflow)
	if _, _, err := fixRepo(&bytes.Buffer{}, dir, "m", fakeGo(new([]call))); err == nil || !strings.Contains(err.Error(), "requires no module") {
		t.Errorf("a go.mod with no requirement: %v", err)
	}
	// go get that removes go.mod: the read fails.
	dir = fixtureRepo(t, latestWorkflow)
	base := fakeGo(new([]call))
	rm := func(d string, args ...string) error {
		if err := base(d, args...); err != nil {
			return err
		}
		if len(args) > 0 && args[0] == "get" {
			return os.Remove(filepath.Join(d, "go.mod"))
		}
		return nil
	}
	if _, _, err := fixRepo(&bytes.Buffer{}, dir, "m", rm); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a missing go.mod: %v", err)
	}
}
