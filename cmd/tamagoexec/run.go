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
	"path/filepath"
	"strconv"
	"strings"
	"sync"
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

// recorder remembers which of the wanted lines the guest printed.
type recorder struct {
	want map[string]bool
	part []byte
}

func newRecorder(lines []string) *recorder {
	r := &recorder{want: map[string]bool{}}

	for _, l := range lines {
		r.want[l] = false
	}

	return r
}

func (r *recorder) Write(b []byte) (int, error) {
	r.part = append(r.part, b...)

	for {
		i := bytes.IndexByte(r.part, '\n')
		if i < 0 {
			return len(b), nil
		}

		l := strings.TrimRight(string(r.part[:i]), "\r")
		if _, ok := r.want[l]; ok {
			r.want[l] = true
		}

		r.part = r.part[i+1:]
	}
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

// syncWriter serializes writes: QEMU's stderr and the guest console are
// copied by different goroutines into the same destination.
type syncWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (s *syncWriter) Write(b []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.w.Write(b)
}

// Run boots kernel and returns the exit status the guest output maps to, the
// guest output is copied to out.
func Run(ctx context.Context, opts Options, kernel string, w io.Writer) (int, error) {
	out := &syncWriter{w: w}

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

	ctx, cancel := context.WithTimeout(ctx, opts.Timeout)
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
	cmd.Cancel = func() error { return cmd.Process.Kill() }

	stdout, stdoutW := io.Pipe()

	cmd.Stdin = stdinR
	cmd.Stdout = stdoutW
	cmd.Stderr = out
	cmd.WaitDelay = time.Second

	if err = cmd.Start(); err != nil {
		return ExitStopped, err
	}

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

	if code == ExitPass && err == nil {
		if m := rec.missing(opts.Require); len(m) > 0 {
			code, err = ExitFail, fmt.Errorf("guest passed without printing the required line(s) %q", m)
		}
	}

	if mon != nil {
		mon.Close()
	}

	// the guest never exits by itself, there is no process to wait for
	_ = cmd.Process.Kill()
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

	var buf, line []byte
	var grace <-chan time.Time

	code, decided := 0, false

	for {
		select {
		case <-ctx.Done():
			if decided {
				return code, nil
			}

			return ExitTimeout, errors.New("timeout")
		case <-grace:
			return code, nil
		case c := <-ch:
			if len(c.b) > 0 {
				if _, err := out.Write(c.b); err != nil {
					return ExitStopped, err
				}

				buf = append(buf, c.b...)
				line = append(line, c.b...)
			}

			for len(actions) > 0 {
				i := bytes.Index(buf, []byte(actions[0].Marker))
				if i < 0 {
					break
				}

				a := actions[0]
				actions = actions[1:]
				buf = buf[i+len(a.Marker):]

				var err error

				if a.Break {
					err = brk()
				} else {
					_, err = io.WriteString(serial, a.Send)
				}

				if err != nil {
					return ExitStopped, err
				}
			}

			for {
				i := bytes.IndexByte(line, '\n')
				if i < 0 {
					break
				}

				if v, ok := verdict(strings.TrimRight(string(line[:i]), "\r")); ok && !decided {
					code, decided = v, true

					if v == ExitPanic {
						grace = time.After(panicGrace)
					} else {
						return code, nil
					}
				}

				line = line[i+1:]
			}

			if c.err != nil {
				if decided {
					return code, nil
				}

				return ExitStopped, errors.New("guest output ended without a verdict")
			}
		}
	}
}
