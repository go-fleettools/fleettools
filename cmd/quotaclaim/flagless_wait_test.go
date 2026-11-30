package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"time"
)

func flaglessRun(t *testing.T, in *os.File) (string, string, error) {
	t.Helper()
	var out, errb bytes.Buffer
	c := RootCmd()
	c.SetArgs(nil)
	c.SetOut(&out)
	c.SetErr(&errb)
	c.SetIn(in)
	err := c.Execute()
	return out.String(), errb.String(), err
}

// A person at a terminal gets the note on stderr and nothing on stdout: `{}` is
// the answer of a hook protocol nobody spoke.
func TestFlaglessTerminalPrintsOnlyTheNote(t *testing.T) {
	old := isTerminal
	isTerminal = func(*os.File) bool { return true }
	defer func() { isTerminal = old }()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	defer r.Close()
	out, errs, err := flaglessRun(t, r)
	if err != nil || out != "" || !strings.Contains(errs, "--transcript") {
		t.Fatalf("out=%q errs=%q err=%v", out, errs, err)
	}
}

// So does a stdin that holds no Stop payload.
func TestFlaglessNoPayloadPrintsOnlyTheNote(t *testing.T) {
	for name, in := range map[string]string{"empty": "", "object": `{"foo":1}`} {
		out, errs, err := run(t, in)
		if err != nil || out != "" || !strings.Contains(errs, "--transcript") {
			t.Fatalf("%s: out=%q errs=%q err=%v", name, out, errs, err)
		}
	}
}

// A stdin that is never closed does not hang the flag-less call: the read gives
// up, the note says so, and the status stays 0.
func TestFlaglessOpenPipeDoesNotHang(t *testing.T) {
	old, oldWait := isTerminal, flaglessWait
	isTerminal = func(*os.File) bool { return false }
	flaglessWait = 50 * time.Millisecond
	defer func() { isTerminal, flaglessWait = old, oldWait }()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	defer r.Close()
	type res struct {
		out, errs string
		err       error
	}
	done := make(chan res, 1)
	go func() {
		o, e, err := flaglessRun(t, r)
		done <- res{o, e, err}
	}()
	select {
	case x := <-done:
		if x.err != nil || x.out != "" || !strings.Contains(x.errs, "--transcript") {
			t.Fatalf("out=%q errs=%q err=%v", x.out, x.errs, x.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("flag-less quotaclaim hangs on a stdin that is never closed")
	}
}

// A payload that arrives within the bound is still judged: the wait changes
// nothing for a hook, whose stdin Claude Code closes.
func TestFlaglessPayloadWithinTheBoundIsJudged(t *testing.T) {
	redirectState(t)
	p := write(t, t.TempDir(), user(t, "u1", "go"), assistant(t, "a1", claim))
	out, _, err := run(t, `{"hook_event_name":"Stop",`+payload(p, "sw1")[1:])
	if err != nil || !strings.Contains(out, `"block"`) {
		t.Fatalf("out=%q err=%v", out, err)
	}
}

func TestReadWithin(t *testing.T) {
	raw, err := readWithin(strings.NewReader("abc"), time.Second)
	if err != nil || string(raw) != "abc" {
		t.Fatalf("%q %v", raw, err)
	}
	r, w, _ := os.Pipe()
	defer w.Close()
	defer r.Close()
	if _, err := readWithin(r, 20*time.Millisecond); err != errReadTimeout {
		t.Fatalf("err = %v, want the timeout", err)
	}
}
