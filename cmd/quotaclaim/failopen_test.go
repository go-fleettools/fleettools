package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A settings line `quotaclaim` with no flag is a Stop hook too: a usage error
// there exits non-zero and Claude Code re-opens the turn, on every stop.

func TestFlaglessStopPayloadActsAsHook(t *testing.T) {
	redirectState(t)
	p := write(t, t.TempDir(), user(t, "u1", "go"), assistant(t, "a1", claim))
	in := `{"hook_event_name":"Stop",` + payload(p, "sf1")[1:]
	out, _, err := run(t, in)
	if err != nil || !strings.Contains(out, `"block"`) {
		t.Fatalf("flagless Stop payload must behave as --hook: %q %v", out, err)
	}
}

func TestFlaglessEmptyStdinAllowsWithUsageNote(t *testing.T) {
	out, errs, err := run(t, "")
	if err != nil {
		t.Fatalf("a usage error must not block a hook: %v", err)
	}
	if !strings.Contains(out+errs, "--transcript") || strings.Contains(out, `"block"`) {
		t.Fatalf("want the usage note, no block: %q %q", out, errs)
	}
}

func TestFlaglessGarbageStdinAllows(t *testing.T) {
	for name, in := range map[string]string{
		"text":         "nope",
		"json array":   `[1,2]`,
		"other object": `{"foo":1}`,
	} {
		out, _, err := run(t, in)
		if err != nil || strings.Contains(out, `"block"`) {
			t.Fatalf("%s: out=%q err=%v", name, out, err)
		}
	}
}

// A transcript the hook cannot read allows the stop, status 0, and SAYS so on
// stderr: never a silent clean verdict. A readable one with a real claim blocks.
func TestUnreadableTranscriptAllowsWithNote(t *testing.T) {
	redirectState(t)
	dir := t.TempDir()
	truncated := filepath.Join(dir, "trunc.jsonl")
	if err := os.WriteFile(truncated, []byte(`{"type":"user","message":{"role":"us`), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"missing":   filepath.Join(dir, "none.jsonl"),
		"directory": dir,
		"truncated": truncated,
	}
	for name, p := range cases {
		out, errs, err := run(t, payload(p, "uf-"+name), "--hook")
		if err != nil || strings.Contains(out, `"block"`) {
			t.Errorf("%s: must allow: out=%q err=%v", name, out, err)
		}
		if !strings.Contains(errs, "allowing:") {
			t.Errorf("%s: no stderr note: %q", name, errs)
		}
	}
	p := write(t, t.TempDir(), user(t, "u1", "go"), assistant(t, "a1", claim))
	if out, _, _ := run(t, payload(p, "uf-real"), "--hook"); !strings.Contains(out, `"block"`) {
		t.Fatalf("a real unprobed claim must still block: %q", out)
	}
}

func TestFlaglessTerminalStdinIsNotRead(t *testing.T) {
	redirectState(t)
	p := write(t, t.TempDir(), user(t, "u1", "go"), assistant(t, "a1", claim))
	for _, term := range []bool{true, false} {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		w.WriteString(payload(p, "sf2"))
		w.Close()
		old := isTerminal
		isTerminal = func(*os.File) bool { return term }
		var out, errb bytes.Buffer
		c := RootCmd()
		c.SetArgs(nil)
		c.SetOut(&out)
		c.SetErr(&errb)
		c.SetIn(r)
		err = c.Execute()
		isTerminal = old
		r.Close()
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(out.String(), `"block"`); got == term {
			t.Fatalf("terminal=%v: block=%v (%s)", term, got, out.String())
		}
	}
}
