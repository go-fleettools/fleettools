package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// safeRun is Run with a crash turned into a failed assertion: a guard that
// stops a nil dereference is asserted by the failure it returns, so a test
// that meets the crash instead says so rather than aborting the whole binary.
func safeRun(t *testing.T, ctx context.Context, o Options, bin string, args []string, out, errb io.Writer) (int, error) {
	t.Helper()

	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("Run crashed instead of returning a failure: %v", r)
		}
	}()

	return Run(ctx, o, bin, args, out, errb)
}

func runEnv(t *testing.T, e *env, args ...string) (int, error, string, string) {
	t.Helper()

	var out, errb bytes.Buffer

	code, err := safeRun(t, context.Background(), e.opts, e.bin, args, &out, &errb)

	return code, err, out.String(), errb.String()
}

// clientOf connects to the fake host the way Run does.
func clientOf(t *testing.T, e *env) *ssh.Client {
	t.Helper()

	signer, err := loadSigner(e.keyFile)
	if err != nil {
		t.Fatal(err)
	}

	c, err := connect(context.Background(), e.opts, signer)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { c.Close() })

	return c
}

func wantFail(t *testing.T, code int, err error, want int, frag string) {
	t.Helper()

	var f *Failure
	if !errors.As(err, &f) {
		t.Fatalf("want a *Failure %d, got code %d err %v", want, code, err)
	}

	if f.Code != want || code != want {
		t.Fatalf("want status %d, got code %d failure %d (%s)", want, code, f.Code, f.Reason)
	}

	if code < 64 || code > 78 {
		t.Fatalf("an infrastructure failure must be in 64-78, got %d", code)
	}

	if !strings.Contains(f.Reason, frag) {
		t.Fatalf("reason %q lacks %q", f.Reason, frag)
	}
}

func TestSuccessStreamsAndCopies(t *testing.T) {
	e := newEnv(t, behaviour{stdout: "PASS\n", stderr: "log line\n"})

	if err := os.MkdirAll(filepath.Join(e.opts.Testdata, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(e.opts.Testdata, "sub", "a.txt"), []byte("alpha"), 0o644); err != nil {
		t.Fatal(err)
	}

	nasty := []string{"-test.run", `^Test(A|B)$`, `a b`, `"q"`, `$HOME`, "`x`", `%PATH%`, `a;b`, ``, `back\`, `back\"x`, `é-ü`}

	code, err, out, errs := runEnv(t, e, nasty...)
	if err != nil || code != 0 {
		t.Fatalf("code %d err %v", code, err)
	}

	if out != "PASS\n" || errs != "log line\n" {
		t.Fatalf("output %q / %q", out, errs)
	}

	if b, _ := e.host.file("pkg/test.exe"); string(b) != "MZ-fake-test-binary" {
		t.Fatalf("binary not copied: %q", b)
	}

	if b, _ := e.host.file("pkg/testdata/sub/a.txt"); string(b) != "alpha" {
		t.Fatalf("testdata not copied: %q", b)
	}

	if b, _ := e.host.file("args.txt"); string(b) != commandLine(nasty) {
		t.Fatalf("arguments %q", b)
	}

	if e.host.present() != 0 || e.host.cleanups != 1 {
		t.Fatalf("directory left: present %d cleanups %d", e.host.present(), e.host.cleanups)
	}
}

func TestTestStatuses(t *testing.T) {
	for _, tc := range []struct {
		status, want int
		msg          string
	}{
		{1, 1, ""},
		{2, 2, "TEST exited with status 2"},
		{75, 75, "its own status, not a winexec failure"},
		{255, 255, ""},
		{-1073741819, 1, "outside 0-255"},
		{0, 0, ""},
	} {
		e := newEnv(t, behaviour{runStatus: tc.status})

		code, err, _, errs := runEnv(t, e)
		if err != nil || code != tc.want {
			t.Fatalf("status %d: code %d err %v", tc.status, code, err)
		}

		if !strings.Contains(errs, tc.msg) {
			t.Fatalf("status %d: stderr %q lacks %q", tc.status, errs, tc.msg)
		}
	}
}

func TestUnreachable(t *testing.T) {
	e := newEnv(t, behaviour{})

	l, _ := net.Listen("tcp", "127.0.0.1:0")
	e.opts.Port = l.Addr().(*net.TCPAddr).Port
	l.Close()

	code, err, _, _ := runEnv(t, e)
	wantFail(t, code, err, ExUnavailable, "unreachable")
}

func TestHostKeyRefusals(t *testing.T) {
	e := newEnv(t, behaviour{})

	// unknown: an empty known_hosts
	if err := os.WriteFile(e.khFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	code, err, _, _ := runEnv(t, e)
	wantFail(t, code, err, ExNoPerm, "not in")

	// mismatched: another key for the same address
	other, _, _ := ed25519.GenerateKey(rand.Reader)
	pub, _ := ssh.NewPublicKey(other)
	line := knownhosts.Line([]string{net.JoinHostPort("127.0.0.1", strconv.Itoa(e.opts.Port))}, pub)

	if err := os.WriteFile(e.khFile, []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	code, err, _, _ = runEnv(t, e)
	wantFail(t, code, err, ExNoPerm, "does not match")

	if e.host.runs != 0 || len(e.host.files) != 0 {
		t.Fatal("something ran on a host whose key was refused")
	}
}

func TestAuthRefused(t *testing.T) {
	e := newEnv(t, behaviour{})

	_, other, _ := ed25519.GenerateKey(rand.Reader)
	writeKey(t, e.keyFile, other, "")

	code, err, _, _ := runEnv(t, e)
	wantFail(t, code, err, ExNoPerm, "authentication refused")

	e = newEnv(t, behaviour{})
	e.opts.User = "someone-else"

	code, err, _, _ = runEnv(t, e)
	wantFail(t, code, err, ExNoPerm, "authentication refused")
}

func TestConfigRefusals(t *testing.T) {
	e := newEnv(t, behaviour{})

	_, k, _ := ed25519.GenerateKey(rand.Reader)
	writeKey(t, e.keyFile, k, "secret")

	code, err, _, _ := runEnv(t, e)
	wantFail(t, code, err, ExConfig, "encrypted")

	e.opts.Identity = filepath.Join(e.dir, "absent")
	code, err, _, _ = runEnv(t, e)
	wantFail(t, code, err, ExConfig, "identity file: ") // the read failed, not the parse

	if err := os.WriteFile(e.keyFile, []byte("not a key"), 0o600); err != nil {
		t.Fatal(err)
	}

	e.opts.Identity = e.keyFile
	code, err, _, _ = runEnv(t, e)
	wantFail(t, code, err, ExConfig, "identity file")

	e = newEnv(t, behaviour{})
	e.opts.KnownHosts = filepath.Join(e.dir, "absent")
	code, err, _, _ = runEnv(t, e)
	wantFail(t, code, err, ExConfig, "cannot be turned off")

	// no --known-hosts and no home directory to look it up in
	t.Setenv("HOME", "")
	t.Setenv("USERPROFILE", "")

	e = newEnv(t, behaviour{})
	e.opts.KnownHosts = ""
	code, err, _, _ = runEnv(t, e)
	wantFail(t, code, err, ExConfig, "no home directory")
}

func TestCancelledBeforeDialIsAnInterrupt(t *testing.T) {
	e := newEnv(t, behaviour{})

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	var out, errb bytes.Buffer

	code, err := safeRun(t, ctx, e.opts, e.bin, nil, &out, &errb)
	wantFail(t, code, err, ExTempFail, "interrupted")
}

func TestStepFailures(t *testing.T) {
	cases := []struct {
		name string
		b    behaviour
		code int
		frag string
	}{
		{"exec refused", behaviour{rejectExec: true}, ExIOErr, "ssh: command powershell"},
		{"busy directory", behaviour{prepareBusy: true}, ExIOErr, "status 73"},
		{"arguments refused", behaviour{failArgs: true}, ExIOErr, "copying the arguments: the host answered status 74"},
		{"connection lost on the arguments", behaviour{dropArgs: true}, ExIOErr, "copying the arguments: connection lost"},
		{"connection lost on the status", behaviour{dropStatus: true}, ExIOErr, "reading the status of the test: connection lost"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t, c.b)
			code, err, _, _ := runEnv(t, e)
			wantFail(t, code, err, c.code, c.frag)
		})
	}
}

func TestSessionAndExecGuards(t *testing.T) {
	e := newEnv(t, behaviour{})
	c := clientOf(t, e)

	// no random name, no remote directory: nothing is sent
	saved := randRead

	defer func() { randRead = saved }()

	randRead = func([]byte) (int, error) { return 0, errors.New("no entropy") }

	_, err := session(context.Background(), c, e.opts, nil, nil, io.Discard, io.Discard)
	wantFail(t, failCode(err), err, ExIOErr, "no entropy")

	if len(e.host.dirs) != 0 {
		t.Fatal("a directory was made without a name")
	}

	randRead = saved

	// a file that vanished between the plan and the copy
	missing := filepath.Join(e.dir, "vanished")
	files := []entry{{local: missing, remote: "pkg/test.exe", size: 1}}

	var out, errb bytes.Buffer

	_, err = session(context.Background(), c, e.opts, files, nil, &out, &errb)
	wantFail(t, failCode(err), err, ExNoInput, "vanished")

	// a script too long for the command line is refused before anything is sent
	runs := e.host.runs

	st, err := execOnce(context.Background(), c, strings.Repeat("a", 10000), nil, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "exceeds") || st != 0 {
		t.Fatalf("an over-long script: status %d err %v", st, err)
	}

	if e.host.runs != runs {
		t.Fatal("an over-long script reached the host")
	}
}

func TestUsageRefusals(t *testing.T) {
	e := newEnv(t, behaviour{})

	e.opts.Host = "192.0.2.1"
	code, err, _, _ := runEnv(t, e)
	wantFail(t, code, err, ExUsage, "--allow-remote-host")

	for _, mut := range []func(*Options){
		func(o *Options) { o.User = "" },
		func(o *Options) { o.Identity = "" },
		func(o *Options) { o.Port = 0 },
		func(o *Options) { o.Port = 70000 },
		func(o *Options) { o.Timeout = 0 },
		func(o *Options) { o.MaxBytes = 0 },
	} {
		e = newEnv(t, behaviour{})
		mut(&e.opts)

		code, err, _, _ = runEnv(t, e)
		wantFail(t, code, err, ExUsage, "")
	}

	e = newEnv(t, behaviour{})
	code, err, _, _ = runEnv(t, e, "a\x00b")
	wantFail(t, code, err, ExUsage, "NUL")
}

func TestLoopbackNames(t *testing.T) {
	for h, want := range map[string]bool{"127.0.0.1": true, "::1": true, "localhost": true, "127.9.9.9": true, "10.0.0.1": false, "example.com": false, "": false} {
		if isLoopback(h) != want {
			t.Errorf("isLoopback(%q) != %v", h, want)
		}
	}
}

func TestCopyFailure(t *testing.T) {
	e := newEnv(t, behaviour{failPut: true})

	code, err, _, _ := runEnv(t, e)
	wantFail(t, code, err, ExIOErr, "copying pkg/test.exe")

	if e.host.present() != 0 || e.host.cleanups != 1 {
		t.Fatalf("no cleanup after a failed copy: present %d cleanups %d", e.host.present(), e.host.cleanups)
	}

	e = newEnv(t, behaviour{prepareBusy: true})
	code, err, _, _ = runEnv(t, e)
	wantFail(t, code, err, ExIOErr, "creating the remote directory")

	e = newEnv(t, behaviour{dropOnPut: true})
	code, err, _, _ = runEnv(t, e)
	wantFail(t, code, err, ExIOErr, "connection lost")
}

func TestConnectionLostMidRun(t *testing.T) {
	e := newEnv(t, behaviour{dropOnRun: true, stdout: "partial\n"})

	code, err, out, _ := runEnv(t, e)
	wantFail(t, code, err, ExIOErr, "connection lost")

	if out != "partial\n" {
		t.Fatalf("output before the loss was not streamed: %q", out)
	}
}

func TestNoStatusReceived(t *testing.T) {
	e := newEnv(t, behaviour{noExit: true})
	code, err, _, _ := runEnv(t, e)
	wantFail(t, code, err, ExProtocol, "without an exit status")

	e = newEnv(t, behaviour{noMarker: true})
	code, err, _, _ = runEnv(t, e)
	wantFail(t, code, err, ExProtocol, "left no status record")

	e = newEnv(t, behaviour{runStatus: 0, marker: "winexec-status 3"})
	code, err, _, _ = runEnv(t, e)
	wantFail(t, code, err, ExProtocol, "recorded 3")

	e = newEnv(t, behaviour{marker: "garbage"})
	code, err, _, _ = runEnv(t, e)
	wantFail(t, code, err, ExProtocol, "left no status record")
}

func TestTimeoutKillsAndCleans(t *testing.T) {
	e := newEnv(t, behaviour{hang: true})
	e.opts.Timeout = 700 * time.Millisecond

	code, err, _, _ := runEnv(t, e)
	wantFail(t, code, err, ExTempFail, "timeout")

	select {
	case <-e.host.kill:
	default:
		t.Fatal("the remote process was not killed")
	}

	if e.host.present() != 0 {
		t.Fatal("directory left after a timeout")
	}
}

func TestInterruptKillsAndCleans(t *testing.T) {
	e := newEnv(t, behaviour{hang: true})

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(500*time.Millisecond, cancel)

	var out, errb bytes.Buffer

	code, err := safeRun(t, ctx, e.opts, e.bin, nil, &out, &errb)
	wantFail(t, code, err, ExTempFail, "interrupted")

	select {
	case <-e.host.kill:
	default:
		t.Fatal("the remote process was not killed")
	}

	if e.host.present() != 0 {
		t.Fatal("directory left after an interrupt")
	}
}

func TestTestdataRefusals(t *testing.T) {
	td := func(e *env) string { return e.opts.Testdata }

	e := newEnv(t, behaviour{})
	_ = os.MkdirAll(td(e), 0o755)
	_ = os.WriteFile(filepath.Join(td(e), "big"), make([]byte, 2<<20), 0o644)

	code, err, _, _ := runEnv(t, e)
	wantFail(t, code, err, ExDataErr, "more than --max-bytes")

	// refused while walking (the walk stops there), not by the total at the end
	if !strings.Contains(err.Error(), "to copy") || strings.Contains(err.Error(), "binary and testdata total") {
		t.Fatalf("a file that alone crosses the bound is refused by the walk: %v", err)
	}

	e = newEnv(t, behaviour{})
	e.opts.MaxBytes = 10
	code, err, _, _ = runEnv(t, e)
	wantFail(t, code, err, ExDataErr, "binary and testdata total")

	// the walk fails: an unreadable directory, and an entry that cannot be stat'ed
	e = newEnv(t, behaviour{})

	sub := filepath.Join(td(e), "locked")
	_ = os.MkdirAll(sub, 0o755)
	_ = os.WriteFile(filepath.Join(sub, "f"), []byte("x"), 0o644)

	if err := os.Chmod(sub, 0); err == nil {
		if _, rerr := os.ReadDir(sub); rerr != nil {
			code, err, _, _ = runEnv(t, e)
			wantFail(t, code, err, ExDataErr, "testdata")
		}

		_ = os.Chmod(sub, 0o755)
	}

	e = newEnv(t, behaviour{})
	_ = os.MkdirAll(td(e), 0o755)
	_ = os.WriteFile(filepath.Join(td(e), "f"), []byte("x"), 0o644)

	saved := entryInfo

	defer func() { entryInfo = saved }()

	entryInfo = func(fs.DirEntry) (fs.FileInfo, error) { return nil, errors.New("vanished") }

	code, err, _, _ = runEnv(t, e)
	wantFail(t, code, err, ExDataErr, "vanished")

	entryInfo = saved

	e = newEnv(t, behaviour{})
	e.opts.MaxFiles = 2
	_ = os.MkdirAll(td(e), 0o755)

	for _, n := range []string{"a", "b", "c"} {
		_ = os.WriteFile(filepath.Join(td(e), n), []byte(n), 0o644)
	}

	code, err, _, _ = runEnv(t, e)
	wantFail(t, code, err, ExDataErr, "max-files")

	e = newEnv(t, behaviour{})
	_ = os.MkdirAll(td(e), 0o755)
	_ = os.WriteFile(filepath.Join(e.dir, "target"), []byte("x"), 0o644)

	if err := os.Symlink(filepath.Join(e.dir, "target"), filepath.Join(td(e), "link")); err != nil {
		t.Skip("symlinks unavailable")
	}

	code, err, _, _ = runEnv(t, e)
	wantFail(t, code, err, ExDataErr, "not a regular file")

	for _, bad := range []string{"CON", "nul.txt", "a:b", "x.", "q?", "COM1.log", "a|b"} {
		e = newEnv(t, behaviour{})
		_ = os.MkdirAll(td(e), 0o755)

		if err := os.WriteFile(filepath.Join(td(e), bad), []byte("x"), 0o644); err != nil {
			continue // this file system cannot hold the name: nothing to refuse
		}

		code, err, _, _ = runEnv(t, e)
		wantFail(t, code, err, ExDataErr, "testdata")
	}

	e = newEnv(t, behaviour{})
	long := filepath.Join(td(e), strings.Repeat("d", 100), strings.Repeat("e", 100))
	_ = os.MkdirAll(long, 0o755)
	_ = os.WriteFile(filepath.Join(long, "f"), []byte("x"), 0o644)

	code, err, _, _ = runEnv(t, e)
	wantFail(t, code, err, ExDataErr, "longer than")

	if e.host.runs != 0 || len(e.host.dirs) != 0 {
		t.Fatal("the host was touched before the plan was accepted")
	}
}

func TestMissingBinary(t *testing.T) {
	e := newEnv(t, behaviour{})
	e.bin = filepath.Join(e.dir, "absent")

	code, err, _, _ := runEnv(t, e)
	wantFail(t, code, err, ExNoInput, "test binary")

	e.bin = e.dir // a directory

	code, err, _, _ = runEnv(t, e)
	wantFail(t, code, err, ExNoInput, "test binary")
}

func TestRemoteRefusesEverything(t *testing.T) {
	e := newEnv(t, behaviour{refuseAll: true})

	code, err, _, _ := runEnv(t, e)
	wantFail(t, code, err, ExIOErr, "creating the remote directory")
}

func TestEscapeArg(t *testing.T) {
	for in, want := range map[string]string{
		``:         `""`,
		`abc`:      `abc`,
		`a b`:      `"a b"`,
		`a"b`:      `"a\"b"`,
		`a\b`:      `a\b`,
		`a\\"b`:    `"a\\\\\"b"`,
		`a b\`:     `"a b\\"`,
		`$x %y% ;`: `"$x %y% ;"`,
		"a\tb":     "\"a\tb\"",
		`^Test$`:   `^Test$`,
		`(a|b)`:    `(a|b)`,
	} {
		if got := escapeArg(in); got != want {
			t.Errorf("escapeArg(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCommandLineJoinsAndReverses(t *testing.T) {
	if got := commandLine([]string{"a", "b c", ""}); got != `a "b c" ""` {
		t.Fatalf("%q", got)
	}

	if commandLine(nil) != "" {
		t.Fatal("no arguments, no text")
	}
}

func TestRemoteCommandLength(t *testing.T) {
	if _, err := remoteCommand(strings.Repeat("a", 10000)); err == nil {
		t.Fatal("an over-long command line must be refused")
	}

	c, err := remoteCommand("x")
	if err != nil || !strings.HasPrefix(c, psPrefix) {
		t.Fatalf("%q %v", c, err)
	}

	if s, ok := decodeCommand(c); !ok || s != "x" {
		t.Fatalf("round trip: %q", s)
	}

	for _, s := range []string{prepareScript("n"), putScript("n", "pkg/a", 3), runScript("n"), statusScript("n"), cleanupScript("n")} {
		if c, err := remoteCommand(s); err != nil || len(c) > maxCommandLine {
			t.Fatalf("script too long for cmd.exe: %d %v", len(c), err)
		}
	}
}

func TestCheckName(t *testing.T) {
	for _, bad := range []string{"", ".", "..", "a:b", "x.", "x ", "con", "AUX.txt", "lpt3", "a\x01", "a\\b"} {
		if checkName(bad) == nil {
			t.Errorf("%q accepted", bad)
		}
	}

	for _, ok := range []string{"a.txt", "console", "é", "data-1.json", "com10"} {
		if err := checkName(ok); err != nil {
			t.Errorf("%q refused: %v", ok, err)
		}
	}
}
