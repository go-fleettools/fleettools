// Package main implements tamagoexec, a `go test -exec` runner that boots a
// GOOS=tamago test binary under QEMU and maps the guest result to an exit
// status.
//
// The guest prints the standard `testing` output on its serial console; the
// runner copies it to its own standard output and stops at the final `PASS`
// or `FAIL` line, which is all a bare-metal binary can report (it has no
// process exit status).
package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Exit statuses.
const (
	ExitPass    = 0
	ExitFail    = 1
	ExitPanic   = 2
	ExitStopped = 3 // QEMU ended without a verdict
	ExitTimeout = 124
)

// panicGrace is how long the guest may keep printing after a panic or
// exception line, so that the trace reaches the output.
const panicGrace = 2 * time.Second

// Action is something the runner does when the guest prints a marker.
type Action struct {
	Marker string
	// Send is written to the guest serial console, unless Break is set.
	Send string
	// Break sends a serial break to the guest.
	Break bool
}

// ParseAction parses "marker=send:text" (text is a Go quoted string body, so
// `\n` is a newline) or "marker=break".
func ParseAction(s string) (a Action, err error) {
	marker, what, ok := strings.Cut(s, "=")

	if !ok || marker == "" {
		return a, fmt.Errorf("invalid action %q, want marker=send:text or marker=break", s)
	}

	a.Marker = marker

	switch {
	case what == "break":
		a.Break = true
	case strings.HasPrefix(what, "send:"):
		send, uerr := strconv.Unquote(`"` + strings.TrimPrefix(what, "send:") + `"`)

		if uerr != nil {
			return a, fmt.Errorf("invalid action %q: %w", s, uerr)
		}

		a.Send = send
	default:
		return a, fmt.Errorf("invalid action %q, want marker=send:text or marker=break", s)
	}

	return
}

// Options configure a run.
type Options struct {
	// QEMU is the emulator binary.
	QEMU string
	// Machine, CPU and Memory are the -machine, -cpu and -m arguments.
	Machine string
	CPU     string
	Memory  string
	// Timeout bounds the whole run.
	Timeout time.Duration
	// Actions are performed in order, each once.
	Actions []Action
	// Extra are further QEMU arguments.
	Extra []string
	// EL2 boots the guest at EL2: virtualization=on is added to Machine.
	EL2 bool
	// Stderr receives QEMU's own standard error, never the guest output
	// (nil: os.Stderr).
	Stderr io.Writer
	// Require lists lines (whole, trailing CR ignored) the guest must have
	// printed before its PASS: a missing one turns the PASS into ExitFail.
	Require []string
}

// machine returns the -machine argument.
func (o Options) machine() string {
	if o.EL2 {
		return o.Machine + ",virtualization=on"
	}

	return o.Machine
}

// maxLine bounds the guest line the runner holds to judge it: a longer line
// is passed through to the output but never judged (no verdict, no sentinel
// is that long), so a guest printing no newline cannot grow the runner.
const maxLine = 64 << 10

// recorder remembers which of the wanted lines the guest printed.
type recorder struct {
	want map[string]bool
	part []byte
	max  int
	over bool
}

func newRecorder(lines []string) *recorder {
	r := &recorder{want: map[string]bool{}, max: maxLine}

	for _, l := range lines {
		r.want[l] = false
		r.max = max(r.max, len(l)+1)
	}

	return r
}

func (r *recorder) add(b []byte) {
	if r.over {
		return
	}

	if len(r.part)+len(b) > r.max {
		r.over, r.part = true, r.part[:0]

		return
	}

	r.part = append(r.part, b...)
}

func (r *recorder) Write(b []byte) (int, error) {
	n := len(b)

	for len(b) > 0 {
		i := bytes.IndexByte(b, '\n')
		if i < 0 {
			r.add(b)

			break
		}

		r.add(b[:i])

		if !r.over {
			l := strings.TrimRight(string(r.part), "\r")
			if _, ok := r.want[l]; ok {
				r.want[l] = true
			}
		}

		r.part, r.over = r.part[:0], false
		b = b[i+1:]
	}

	return n, nil
}

// missing returns the wanted lines not seen, in the order asked.
func (r *recorder) missing(lines []string) (m []string) {
	for _, l := range lines {
		if !r.want[l] {
			m = append(m, l)
		}
	}

	return
}

// verdict classifies the output received so far, it returns false while there
// is none.
func verdict(line string) (code int, ok bool) {
	switch {
	case line == "PASS":
		return ExitPass, true
	case line == "FAIL":
		return ExitFail, true
	case strings.HasPrefix(line, "panic:"), strings.HasPrefix(line, "EL1 exception"):
		return ExitPanic, true
	}

	return 0, false
}

// Run boots kernel and returns the exit status the guest output maps to, the
// guest output is copied to out and QEMU's own standard error to opts.Stderr
// (the runner's standard error by default).
//
// SIGINT, SIGTERM and SIGQUIT (go test's timeout sends SIGQUIT, then SIGKILL)
// stop the run: QEMU, alone in its process group, is killed with its group
// before Run returns.
func Run(ctx context.Context, opts Options, kernel string, out io.Writer) (int, error) {
	sctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM, syscall.SIGQUIT)
	defer stop()

	// Linux's Pdeathsig fires when the THREAD that started QEMU exits
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	errw := opts.Stderr
	if errw == nil {
		errw = os.Stderr
	}

	// the guest console input: a file, so that exec starts no goroutine
	// that Wait would have to outwait
	stdinR, stdin, err := os.Pipe()
	if err != nil {
		return ExitStopped, err
	}

	defer stdinR.Close()
	defer stdin.Close()

	dir, err := os.MkdirTemp("", "tamagoexec-")
	if err != nil {
		return ExitStopped, err
	}

	defer os.RemoveAll(dir)

	// the monitor is a client of this socket, to send breaks
	sock := filepath.Join(dir, "mon")

	lis, err := net.Listen("unix", sock)
	if err != nil {
		return ExitStopped, err
	}

	defer lis.Close()

	ctx, cancel := context.WithTimeout(sctx, opts.Timeout)
	defer cancel()

	args := []string{
		"-machine", opts.machine(),
		"-cpu", opts.CPU,
		"-m", opts.Memory,
		"-display", "none",
		"-chardev", "stdio,id=con,signal=off",
		"-serial", "chardev:con",
		"-monitor", "unix:" + sock,
		"-kernel", kernel,
	}
	args = append(args, opts.Extra...)

	cmd := exec.CommandContext(ctx, opts.QEMU, args...)
	cmd.Cancel = func() error { return killProc(cmd) }
	confine(cmd)

	stdout, stdoutW := io.Pipe()

	cmd.Stdin = stdinR
	cmd.Stdout = stdoutW
	cmd.Stderr = errw
	cmd.WaitDelay = time.Second

	if err = cmd.Start(); err != nil {
		return ExitStopped, err
	}

	// only QEMU holds the read end now: once it dies a write to the console
	// fails instead of waiting for a reader that is gone
	stdinR.Close()

	// the end of the process is the end of the guest output
	waited := make(chan struct{})

	go func() {
		_ = cmd.Wait()
		stdoutW.Close()
		close(waited)
	}()

	monCh := make(chan net.Conn, 1)

	go func() {
		c, err := lis.Accept()
		if err != nil {
			// a closed connection: writing to it fails
			c, _ = net.Pipe()
			c.Close()
		}

		monCh <- c
	}()

	var mon net.Conn

	sendBreak := func() (err error) {
		if mon == nil {
			select {
			case mon = <-monCh:
			case <-ctx.Done():
				return ctx.Err()
			}
		}

		_, err = io.WriteString(mon, "chardev-send-break con\n")

		return
	}

	rec := newRecorder(opts.Require)
	code, err := pump(ctx, stdout, io.MultiWriter(out, rec), opts.Actions, stdin, sendBreak)

	if sctx.Err() != nil {
		code, err = ExitStopped, errors.New("interrupted")
	}

	if code == ExitPass && err == nil {
		if m := rec.missing(opts.Require); len(m) > 0 {
			code, err = ExitFail, fmt.Errorf("guest passed without printing the required line(s) %q", m)
		}
	}

	if mon != nil {
		mon.Close()
	}

	// the guest never exits by itself, there is no process to wait for
	_ = killProc(cmd)
	stdin.Close()
	stdout.Close()
	<-waited

	return code, err
}

// pump copies the guest output to out, performs the actions and returns at
// the verdict.
func pump(ctx context.Context, r io.Reader, out io.Writer, actions []Action, serial io.Writer, brk func() error) (int, error) {
	type chunk struct {
		b   []byte
		err error
	}

	ch := make(chan chunk)

	go func() {
		for err := error(nil); err == nil; {
			var n int

			b := make([]byte, 4096)
			n, err = r.Read(b)

			select {
			case ch <- chunk{b[:n], err}:
			case <-ctx.Done():
				return
			}
		}
	}()

	var buf []byte

	var grace, settle <-chan time.Time

	j := &judge{}

	for {
		select {
		case <-ctx.Done():
			if j.decided {
				return j.code, nil
			}

			return ExitTimeout, errors.New("timeout")
		case <-grace:
			return j.code, nil
		case <-settle:
			return j.code, nil
		case c := <-ch:
			if len(c.b) > 0 {
				if _, err := out.Write(c.b); err != nil {
					return ExitStopped, err
				}

				if cut := j.feed(c.b); cut > 0 {
					fmt.Fprintf(out, "\ntamagoexec: %d guest line(s) longer than %d bytes were passed through without being judged\n", cut, maxLine)
				}

				if len(actions) > 0 {
					buf = append(buf, c.b...)
				}
			}

			for len(actions) > 0 {
				i := bytes.Index(buf, []byte(actions[0].Marker))
				if i < 0 {
					break
				}

				a := actions[0]
				actions = actions[1:]
				buf = buf[i+len(a.Marker):]

				if err := act(ctx, a, serial, brk); err != nil {
					if ctx.Err() != nil {
						return ExitTimeout, errors.New("timeout")
					}

					return ExitStopped, err
				}
			}

			buf = keepTail(buf, actions)

			switch {
			case !j.decided:
				settle = nil
			case j.code == ExitFail:
				return ExitFail, nil
			case j.code == ExitPanic && grace == nil:
				grace = time.After(panicGrace)
			case j.code == ExitPass && len(c.b) > 0:
				// a PASS is final only once the guest has been quiet for a
				// while: a test's own "PASS" line, or one inside a failing
				// Example's got/want, comes before the real verdict
				settle = time.After(passSettle)
			}

			if c.err != nil {
				switch {
				case j.decided:
					return j.code, nil
				case j.failSeen:
					return ExitFail, errors.New("guest output ended after a failure with no verdict")
				}

				return ExitStopped, errors.New("guest output ended without a verdict")
			}
		}
	}
}

// passSettle is how long the guest must stay quiet after a PASS line before
// the PASS is the verdict.
var passSettle = time.Second

// act performs one action. A write to the guest console cannot wait for ever:
// it is abandoned when ctx ends (the writer is then closed by the caller).
func act(ctx context.Context, a Action, serial io.Writer, brk func() error) error {
	if a.Break {
		return brk()
	}

	done := make(chan error, 1)

	go func() {
		_, err := io.WriteString(serial, a.Send)
		done <- err
	}()

	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// keepTail keeps of buf only what a marker that began in it can still need:
// the last len(longest marker)-1 bytes.
func keepTail(buf []byte, actions []Action) []byte {
	if len(actions) == 0 {
		return nil
	}

	k := 0
	for _, a := range actions {
		k = max(k, len(a.Marker)-1)
	}

	if len(buf) <= k {
		return buf
	}

	return append([]byte(nil), buf[len(buf)-k:]...)
}

// judge reads the guest output line by line and keeps the verdict. The last
// verdict wins and a failure is never undone: a failing Example prints its
// got/want unindented, so a "PASS" line can come before the final FAIL.
type judge struct {
	line      []byte
	truncated bool
	failSeen  bool
	decided   bool
	code      int
}

// feed consumes guest output and returns how many lines were too long to judge.
func (j *judge) feed(b []byte) (cut int) {
	for len(b) > 0 {
		i := bytes.IndexByte(b, '\n')
		if i < 0 {
			j.add(b)

			return
		}

		j.add(b[:i])

		if j.truncated {
			cut++
		} else {
			j.judge(strings.TrimRight(string(j.line), "\r"))
		}

		j.line, j.truncated = j.line[:0], false
		b = b[i+1:]
	}

	return
}

func (j *judge) add(b []byte) {
	if j.truncated {
		return
	}

	if len(j.line)+len(b) > maxLine {
		j.truncated, j.line = true, j.line[:0]

		return
	}

	j.line = append(j.line, b...)
}

func (j *judge) judge(l string) {
	if strings.HasPrefix(strings.TrimLeft(l, " \t"), "--- FAIL:") {
		// whatever PASS came before, the run failed
		j.failSeen = true

		if j.code == ExitPass {
			j.decided = false
		}

		return
	}

	v, ok := verdict(l)

	switch {
	case !ok:
	case v == ExitPass && (j.failSeen || j.decided):
	case v != ExitPass && j.decided && j.code != ExitPass:
	default:
		j.code, j.decided = v, true
	}
}
