package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestMain lets the test binary stand in for QEMU: when FAKE_QEMU_SCRIPT is
// set it prints the script (the kernel argument is ignored), echoes what the
// runner writes on its standard input as "rx:<text>", then waits.
func TestMain(m *testing.M) {
	if s := os.Getenv("FAKE_QEMU_SCRIPT"); s != "" {
		fmt.Print(strings.ReplaceAll(s, `\n`, "\n"))
		fmt.Fprint(os.Stderr, os.Getenv("FAKE_QEMU_STDERR"))

		if os.Getenv("FAKE_QEMU_MON") != "" {
			// the monitor: echo the first line the runner sends on it
			for _, a := range os.Args {
				if sock, ok := strings.CutPrefix(a, "unix:"); ok {
					if c, err := net.Dial("unix", sock); err == nil {
						l, _ := bufio.NewReader(c).ReadString('\n')
						fmt.Printf("mon:%sPASS\n", l)
					}
				}
			}
		}

		if os.Getenv("FAKE_QEMU_ECHO") != "" {
			b := make([]byte, 64)
			n, _ := os.Stdin.Read(b)
			fmt.Printf("rx:%s\nPASS\n", b[:n])
		}

		if os.Getenv("FAKE_QEMU_HANG") != "" {
			time.Sleep(time.Minute)
		}

		os.Exit(0)
	}

	os.Exit(m.Run())
}

func runFake(t *testing.T, script string, env map[string]string, actions []Action, timeout time.Duration) (int, string, error) {
	t.Helper()

	t.Setenv("FAKE_QEMU_SCRIPT", script)

	for k, v := range env {
		t.Setenv(k, v)
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer

	code, err := Run(context.Background(), Options{
		QEMU:    exe,
		Machine: "virt",
		CPU:     "max",
		Memory:  "64M",
		Timeout: timeout,
		Actions: actions,
	}, "kernel", &out)

	return code, out.String(), err
}

func TestVerdicts(t *testing.T) {
	for _, tc := range []struct {
		name, script string
		env          map[string]string
		code         int
	}{
		{"pass", `=== RUN T\n--- PASS: T\nPASS\n`, nil, ExitPass},
		{"fail", `--- FAIL: T\nFAIL\n`, nil, ExitFail},
		{"panic", `panic: boom\n`, nil, ExitPanic},
		{"exception", `EL1 exception\n`, nil, ExitPanic},
		{"no verdict", `hello\n`, nil, ExitStopped},
		{"timeout", `hello\n`, map[string]string{"FAKE_QEMU_HANG": "1"}, ExitTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, out, _ := runFake(t, tc.script, tc.env, nil, 3*time.Second)

			if code != tc.code {
				t.Fatalf("exit %d, want %d, output %q", code, tc.code, out)
			}

			if !strings.Contains(out, strings.Split(tc.script, `\n`)[0]) {
				t.Fatalf("guest output not copied: %q", out)
			}
		})
	}
}

func TestPassOnlyOnWholeLine(t *testing.T) {
	// "PASS" inside a line is not a verdict
	code, _, _ := runFake(t, `--- PASS: T\n`, nil, nil, 3*time.Second)

	if code != ExitStopped {
		t.Fatalf("exit %d, want %d", code, ExitStopped)
	}
}

func TestMachineEL2(t *testing.T) {
	o := opts("q")
	if got := o.machine(); got != "virt" {
		t.Fatalf("EL1: %q", got)
	}

	o.EL2 = true
	if got := o.machine(); got != "virt,virtualization=on" {
		t.Fatalf("EL2: %q", got)
	}
}

func TestRequireLine(t *testing.T) {
	run := func(script string, req ...string) (int, error) {
		t.Setenv("FAKE_QEMU_SCRIPT", script)

		exe, _ := os.Executable()
		o := opts(exe)
		o.Require = req

		return Run(context.Background(), o, "kernel", &bytes.Buffer{})
	}

	if code, err := run("SENTINEL\r"+`\nPASS\n`, "SENTINEL"); code != ExitPass || err != nil {
		t.Fatalf("present: exit %d, err %v", code, err)
	}

	if code, err := run(`a SENTINEL b\nPASS\n`, "SENTINEL"); code != ExitFail || err == nil || !strings.Contains(err.Error(), "SENTINEL") {
		t.Fatalf("substring only: exit %d, err %v", code, err)
	}

	if code, err := run(`SENTINEL\nPASS\n`, "SENTINEL", "OTHER"); code != ExitFail || err == nil || !strings.Contains(err.Error(), "OTHER") {
		t.Fatalf("one missing: exit %d, err %v", code, err)
	}

	// a failing run keeps its own verdict
	if code, _ := run(`FAIL\n`, "SENTINEL"); code != ExitFail {
		t.Fatalf("fail: exit %d", code)
	}

	if code, err := run(`PASS\n`); code != ExitPass || err != nil {
		t.Fatalf("none required: exit %d, err %v", code, err)
	}
}

func TestFlagsEL2RequireLine(t *testing.T) {
	exe, _ := os.Executable()

	var code int

	osExit = func(c int) { code = c }
	defer func() { osExit = os.Exit }()

	t.Setenv("FAKE_QEMU_SCRIPT", `PASS\n`)

	cmd := RootCmd()
	cmd.SetOut(&bytes.Buffer{})
	var errb bytes.Buffer
	cmd.SetErr(&errb)
	cmd.SetArgs([]string{"--qemu", exe, "--el2", "--require-line", "NOPE", "--timeout", "3s", "kernel"})

	if err := cmd.Execute(); err != nil || code != ExitFail || !strings.Contains(errb.String(), "NOPE") {
		t.Fatalf("err %v, exit %d, stderr %q", err, code, errb.String())
	}
}

func TestSendAction(t *testing.T) {
	code, out, err := runFake(t, `ready\n`, map[string]string{"FAKE_QEMU_ECHO": "1"},
		[]Action{{Marker: "ready", Send: "A"}}, 3*time.Second)

	if code != ExitPass || err != nil || !strings.Contains(out, "rx:A") {
		t.Fatalf("exit %d, err %v, output %q", code, err, out)
	}
}

func TestParseAction(t *testing.T) {
	a, err := ParseAction(`rx ready=send:hi\n`)
	if err != nil || a.Marker != "rx ready" || a.Send != "hi\n" || a.Break {
		t.Fatalf("got %+v, %v", a, err)
	}

	a, err = ParseAction("go=break")
	if err != nil || !a.Break || a.Marker != "go" {
		t.Fatalf("got %+v, %v", a, err)
	}

	for _, bad := range []string{"", "=break", "x", "x=jump", `x=send:\q`} {
		if _, err := ParseAction(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestCPUList(t *testing.T) {
	exe, _ := os.Executable()

	var codes []int

	osExit = func(c int) { codes = append(codes, c) }
	defer func() { osExit = os.Exit }()

	t.Setenv("FAKE_QEMU_SCRIPT", `PASS\n`)

	cmd := RootCmd()
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetArgs([]string{"--qemu", exe, "--cpu", "a,b,c", "--timeout", "3s", "kernel"})

	if err := cmd.Execute(); err != nil || len(codes) != 0 {
		t.Fatalf("err %v, exit %v", err, codes)
	}

	// the fake reports FAIL for every model, the first one is the verdict
	t.Setenv("FAKE_QEMU_SCRIPT", `FAIL\n`)

	cmd = RootCmd()
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetArgs([]string{"--qemu", exe, "--cpu", "a,b", "--timeout", "3s", "kernel"})

	if err := cmd.Execute(); err != nil || len(codes) != 1 || codes[0] != ExitFail {
		t.Fatalf("err %v, exit %v", err, codes)
	}
}

func TestRootCmd(t *testing.T) {
	exe, _ := os.Executable()

	var code int

	osExit = func(c int) { code = c }
	defer func() { osExit = os.Exit }()

	t.Setenv("FAKE_QEMU_SCRIPT", `FAIL\n`)

	cmd := RootCmd()
	var out, errb bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errb)
	// flags after the binary belong to the test binary
	cmd.SetArgs([]string{"--qemu", exe, "--timeout", "3s", "kernel", "-test.paniconexit0", "-test.timeout=10m0s"})

	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}

	if code != ExitFail {
		t.Fatalf("exit %d, want %d, stderr %q", code, ExitFail, errb.String())
	}

	cmd = RootCmd()
	cmd.SetArgs([]string{"--on", "bad"})
	cmd.SetOut(&out)
	cmd.SetErr(&errb)

	if err := cmd.Execute(); err == nil {
		t.Fatal("missing kernel accepted")
	}
}

func TestRefusesTestFlags(t *testing.T) {
	for _, a := range []string{"-test.run=X", "-test.v", "-test.count=1", "-test.v=true", "-test.gocoverdir=/x", "stray"} {
		cmd := RootCmd()
		cmd.SetOut(&bytes.Buffer{})
		cmd.SetErr(&bytes.Buffer{})
		cmd.SetArgs([]string{"--qemu", "/nonexistent", "kernel", a})

		err := cmd.Execute()
		if err == nil || !strings.Contains(err.Error(), "cannot pass "+fmt.Sprintf("%q", a)) {
			t.Errorf("%q: err %v", a, err)
		}
	}
}

func TestBadActionRefused(t *testing.T) {
	cmd := RootCmd()
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs([]string{"--on", "bad", "kernel"})

	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "invalid action") {
		t.Fatalf("err %v", err)
	}
}

func opts(qemu string) Options {
	return Options{QEMU: qemu, Machine: "virt", CPU: "max", Memory: "64M", Timeout: 3 * time.Second}
}

func TestRunSetupFailures(t *testing.T) {
	exe, _ := os.Executable()

	t.Run("no qemu", func(t *testing.T) {
		code, err := Run(context.Background(), opts("/nonexistent/qemu"), "kernel", &bytes.Buffer{})
		if code != ExitStopped || err == nil {
			t.Fatalf("exit %d, err %v", code, err)
		}
	})

	t.Run("no temp dir", func(t *testing.T) {
		t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))

		code, err := Run(context.Background(), opts(exe), "kernel", &bytes.Buffer{})
		if code != ExitStopped || !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("exit %d, err %v", code, err)
		}
	})

	t.Run("socket path too long", func(t *testing.T) {
		long := filepath.Join(t.TempDir(), strings.Repeat("d", 150))
		if err := os.Mkdir(long, 0o700); err != nil {
			t.Skip(err)
		}

		t.Setenv("TMPDIR", long)

		code, err := Run(context.Background(), opts(exe), "kernel", &bytes.Buffer{})
		if code != ExitStopped || err == nil {
			t.Fatalf("exit %d, err %v", code, err)
		}
	})
}

func TestPanicVerdictSurvivesTimeout(t *testing.T) {
	// the timeout falls inside the panic grace: the panic is the verdict
	code, _, _ := runFake(t, `panic: boom\n`, map[string]string{"FAKE_QEMU_HANG": "1"}, nil, 500*time.Millisecond)

	if code != ExitPanic {
		t.Fatalf("exit %d, want %d", code, ExitPanic)
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("write failed") }

func TestPumpWriteFailures(t *testing.T) {
	ctx := context.Background()

	t.Run("output", func(t *testing.T) {
		code, err := pump(ctx, strings.NewReader("PASS\n"), failWriter{}, nil, io.Discard, noBreak)
		if code != ExitStopped || err == nil {
			t.Fatalf("exit %d, err %v", code, err)
		}
	})

	t.Run("serial", func(t *testing.T) {
		code, err := pump(ctx, strings.NewReader("go\nPASS\n"), io.Discard, []Action{{Marker: "go", Send: "A"}}, failWriter{}, noBreak)
		if code != ExitStopped || err == nil {
			t.Fatalf("exit %d, err %v", code, err)
		}
	})

	t.Run("break", func(t *testing.T) {
		brk := func() error { return errors.New("no monitor") }

		code, err := pump(ctx, strings.NewReader("go\nPASS\n"), io.Discard, []Action{{Marker: "go", Break: true}}, io.Discard, brk)
		if code != ExitStopped || err == nil {
			t.Fatalf("exit %d, err %v", code, err)
		}
	})
}
