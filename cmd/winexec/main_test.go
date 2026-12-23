package main

import (
	"bytes"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

func TestFilterArgs(t *testing.T) {
	got, err := filterArgs([]string{"-test.v", "-test.testlogfile=/tmp/x", "-test.run=A", "--test.testlogfile", "plain"})
	if err != nil {
		t.Fatal(err)
	}

	if strings.Join(got, "|") != "-test.v|-test.run=A|plain" {
		t.Fatalf("%q", got)
	}

	for _, r := range refusedFlags {
		for _, a := range []string{r, r + "=x", "-" + r} {
			_, err := filterArgs([]string{a})

			f, ok := err.(*Failure)
			if !ok || f.Code != ExUsage {
				t.Fatalf("%s: %v", a, err)
			}
		}
	}
}

func TestExitMapping(t *testing.T) {
	var b bytes.Buffer

	if exit(nil, &b) != 0 {
		t.Fatal("nil")
	}

	if exit(&testStatus{7}, &b) != 7 {
		t.Fatal("test status")
	}

	if (&testStatus{7}).Error() == "" {
		t.Fatal("empty message")
	}

	if exit(fail(ExNoPerm, "refused"), &b) != ExNoPerm || !strings.Contains(b.String(), "winexec: no verdict: refused\n") {
		t.Fatalf("%q", b.String())
	}

	b.Reset()

	if exit(errTest("unknown flag"), &b) != ExUsage || !strings.HasPrefix(b.String(), "winexec: no verdict: ") {
		t.Fatalf("%q", b.String())
	}
}

type errTest string

func (e errTest) Error() string { return string(e) }

func drive(t *testing.T, args ...string) (int, string, string) {
	t.Helper()

	cmd := RootCmd()

	var out, errb bytes.Buffer

	cmd.SetOut(&out)
	cmd.SetErr(&errb)
	cmd.SetArgs(args)

	err := cmd.Execute()

	return exit(err, &errb), out.String(), errb.String()
}

func TestRootCmdEndToEnd(t *testing.T) {
	e := newEnv(t, behaviour{stdout: "ok\n", runStatus: 3})
	base := []string{
		"--user", e.opts.User, "--identity", e.keyFile, "--known-hosts", e.khFile,
		"--port", strconv.Itoa(e.opts.Port), "--testdata", e.opts.Testdata,
	}

	code, out, errs := drive(t, append(base, e.bin, "-test.v", "-test.timeout", "10m0s")...)
	if code != 3 || out != "ok\n" {
		t.Fatalf("code %d out %q err %q", code, out, errs)
	}

	// flags after the binary belong to the test
	if b, _ := e.host.file("args.txt"); string(b) != "-test.v -test.timeout 10m0s" {
		t.Fatalf("%q", b)
	}

	code, _, errs = drive(t, append(base, "--allow-remote-host=false", "--host", "192.0.2.5", e.bin)...)
	if code != ExUsage || !strings.Contains(errs, "winexec: no verdict:") {
		t.Fatalf("%d %q", code, errs)
	}
}

func TestRootCmdUsageErrors(t *testing.T) {
	if code, _, errs := drive(t); code != ExUsage || !strings.Contains(errs, "no verdict") {
		t.Fatalf("%d %q", code, errs)
	}

	if code, _, _ := drive(t, "--no-such-flag", "x"); code != ExUsage {
		t.Fatalf("%d", code)
	}

	if code, _, _ := drive(t, "--user", "u", "--identity", "k", "--known-hosts", "h", "bin", "-test.coverprofile=x"); code != ExUsage {
		t.Fatalf("%d", code)
	}

	// no way to turn host key checking off, nor to give a password
	for _, f := range []string{"--insecure", "--password", "--no-host-key-check", "--strict-host-key-checking"} {
		if code, _, _ := drive(t, f, "x", "bin"); code != ExUsage {
			t.Fatalf("%s accepted: %d", f, code)
		}
	}
}

func TestMainUsesOsExit(t *testing.T) {
	saved := osExit

	defer func() { osExit = saved }()

	var got = -1

	osExit = func(c int) { got = c }

	t.Setenv("HOME", t.TempDir())

	savedArgs := os.Args

	defer func() { os.Args = savedArgs }()

	os.Args = []string{"winexec"} // no binary: a usage error

	main()

	if got != ExUsage {
		t.Fatalf("exit %d", got)
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

func TestStopSignalsIncludeQuit(t *testing.T) {
	want := map[os.Signal]bool{os.Interrupt: true, syscall.SIGTERM: true, syscall.SIGQUIT: true}
	for _, s := range stopSignals {
		delete(want, s)
	}

	if len(want) != 0 {
		t.Fatalf("signals not handled: %v", want)
	}
}
