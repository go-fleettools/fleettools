// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	cli "github.com/go-fleettools/fleettools/internal/hcli"
)

const offerText = "Tout est vert.\n\nVeux-tu que je publie une version et que j'ouvre une issue pour le cas du descripteur ?"

// line is one transcript entry.
func line(t *testing.T, e map[string]any) string {
	t.Helper()
	b, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	return string(b) + "\n"
}

func user(t *testing.T, uuid, text string) string {
	return line(t, map[string]any{"type": "user", "uuid": uuid,
		"message": map[string]any{"role": "user", "content": text}})
}

func assistant(t *testing.T, uuid, text string) string {
	return line(t, map[string]any{"type": "assistant", "uuid": uuid,
		"message": map[string]any{"role": "assistant", "content": []map[string]any{{"type": "text", "text": text}}}})
}

func writeFile(t *testing.T, name, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// isolate points the state directory at an empty temp directory.
func isolate(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	old := stateDir
	stateDir = func() (string, error) { return dir, nil }
	t.Cleanup(func() { stateDir = old })
	return dir
}

func run(t *testing.T, stdin string, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	var out, errOut bytes.Buffer
	root := RootCmd()
	root.SetIn(strings.NewReader(stdin))
	code = cli.Drive(root, args, &out, &errOut)
	return out.String(), errOut.String(), code
}

func payload(session, path string) string {
	b, _ := json.Marshal(map[string]string{"session_id": session, "transcript_path": path})
	return string(b)
}

func TestTranscriptFlag(t *testing.T) {
	isolate(t)
	bad := writeFile(t, "bad.jsonl", user(t, "u1", "go")+assistant(t, "a1", offerText))
	out, _, code := run(t, "", "--transcript", bad)
	if code != 1 || !strings.Contains(out, "offers to open an issue") || !strings.Contains(out, "issue, not PR: <reason>") {
		t.Errorf("code %d out %q", code, out)
	}
	good := writeFile(t, "good.jsonl", user(t, "u1", "go")+assistant(t, "a1", "Fait. PR #12 ouverte."))
	if out, _, code := run(t, "", "--transcript", good); code != 0 || strings.TrimSpace(out) != "CLEAN" {
		t.Errorf("code %d out %q", code, out)
	}
	if _, errOut, code := run(t, "", "--transcript", filepath.Join(t.TempDir(), "missing")); code != 2 || errOut == "" {
		t.Errorf("missing: code %d err %q", code, errOut)
	}
	if _, errOut, code := run(t, "", "--transcript", t.TempDir()); code != 2 || !strings.Contains(errOut, "not a regular file") {
		t.Errorf("dir: code %d err %q", code, errOut)
	}
	if _, _, code := run(t, "", "--help"); code != 0 {
		t.Errorf("help: code %d", code)
	}
}

func TestHookBlocksThenStandsDown(t *testing.T) {
	dir := isolate(t)
	tr := writeFile(t, "t.jsonl", user(t, "u1", "go")+assistant(t, "a1", offerText))
	in := payload("sess-1", tr)
	for i := 0; i < 2; i++ {
		out, _, code := run(t, in, "--hook")
		var a hookAnswer
		if err := json.Unmarshal([]byte(out), &a); err != nil || code != 0 || a.Decision != "block" || !strings.Contains(a.Reason, "PR") {
			t.Fatalf("round %d: code %d out %q", i, code, out)
		}
	}
	// the third time it stands down, and says so
	out, errOut, code := run(t, in, "--hook")
	if code != 0 || strings.TrimSpace(out) != "{}" || !strings.Contains(errOut, "standing down") {
		t.Errorf("code %d out %q err %q", code, out, errOut)
	}
	// a new turn is counted afresh
	tr2 := writeFile(t, "t2.jsonl", user(t, "u2", "encore")+assistant(t, "a2", offerText))
	if out, _, _ := run(t, payload("sess-1", tr2), "--hook"); !strings.Contains(out, `"block"`) {
		t.Errorf("new turn: %q", out)
	}
	// a corrupt state file is a fresh start
	if err := os.WriteFile(filepath.Join(dir, "sessions", "sess-1.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, _, _ := run(t, in, "--hook"); !strings.Contains(out, `"block"`) {
		t.Errorf("corrupt state: %q", out)
	}
	// max-blocks 0 never refuses
	if out, _, _ := run(t, payload("sess-2", tr), "--hook", "--max-blocks=0"); strings.TrimSpace(out) != "{}" {
		t.Errorf("max-blocks 0: %q", out)
	}
	// the refusals were logged
	out, _, code = run(t, "", "why", "-n", "2")
	if code != 0 || strings.Count(out, "session sess-1") != 2 || !strings.Contains(out, "descripteur") {
		t.Errorf("why: code %d out %q", code, out)
	}
}

func TestHookWaivedAndClean(t *testing.T) {
	isolate(t)
	w := writeFile(t, "w.jsonl", user(t, "u1", "go")+assistant(t, "a1", "issue, not PR: besoin de l'accord du mainteneur\n\n"+offerText))
	if out, _, _ := run(t, payload("s", w), "--hook"); strings.TrimSpace(out) != "{}" {
		t.Errorf("waived: %q", out)
	}
	// the transcript ends on the user's message: nothing to judge
	u := writeFile(t, "u.jsonl", assistant(t, "a0", offerText)+user(t, "u1", "merci"))
	if out, _, _ := run(t, payload("s", u), "--hook"); strings.TrimSpace(out) != "{}" {
		t.Errorf("user last: %q", out)
	}
}

func TestHookAllowsWhatItCannotRead(t *testing.T) {
	isolate(t)
	tr := writeFile(t, "t.jsonl", user(t, "u1", "go")+assistant(t, "a1", offerText))
	sub, _ := json.Marshal(map[string]string{"transcript_path": tr, "agent_id": "x", "session_id": "s"})
	for name, in := range map[string]string{
		"not json":      "nope",
		"no transcript": `{"session_id":"s"}`,
		"subagent":      string(sub),
		"missing file":  payload("s", filepath.Join(t.TempDir(), "missing")),
		"bad session":   payload("../etc", tr),
		"empty session": payload("", tr),
	} {
		out, errOut, code := run(t, in, "--hook")
		if code != 0 || strings.TrimSpace(out) != "{}" || !strings.Contains(errOut, "allowing") {
			t.Errorf("%s: code %d out %q err %q", name, code, out, errOut)
		}
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("boom") }

func TestHookStdinError(t *testing.T) {
	var out, errOut bytes.Buffer
	root := RootCmd()
	root.SetIn(errReader{})
	code := cli.Drive(root, []string{"--hook"}, &out, &errOut)
	if code != 0 || strings.TrimSpace(out.String()) != "{}" || !strings.Contains(errOut.String(), "boom") {
		t.Errorf("code %d out %q err %q", code, out.String(), errOut.String())
	}
}

func TestHookCannotKeepState(t *testing.T) {
	t.Chdir(t.TempDir()) // a mutant resolving the state dir against cwd writes here
	tr := writeFile(t, "t.jsonl", user(t, "u1", "go")+assistant(t, "a1", offerText))
	old := stateDir
	defer func() { stateDir = old }()
	// no state directory
	stateDir = func() (string, error) { return "", errors.New("no home") }
	out, errOut, _ := run(t, payload("s", tr), "--hook")
	if strings.TrimSpace(out) != "{}" || !strings.Contains(errOut, "cannot keep state") {
		t.Errorf("no dir: %q %q", out, errOut)
	}
	if _, e, code := run(t, "", "why"); code != 2 || !strings.Contains(e, "no state directory") {
		t.Errorf("why without dir: %d %q", code, e)
	}
	// a state directory that cannot be written
	file := writeFile(t, "afile", "x")
	stateDir = func() (string, error) { return filepath.Join(file, "sub"), nil }
	out, errOut, _ = run(t, payload("s", tr), "--hook")
	if strings.TrimSpace(out) != "{}" || !strings.Contains(errOut, "cannot record the refusal") {
		t.Errorf("unwritable: %q %q", out, errOut)
	}
}

func TestNoFlagReadsThePayload(t *testing.T) {
	isolate(t)
	tr := writeFile(t, "t.jsonl", user(t, "u1", "go")+assistant(t, "a1", offerText))
	if out, _, _ := run(t, payload("s", tr)); !strings.Contains(out, `"block"`) {
		t.Errorf("flagless payload: %q", out)
	}
	// a terminal is not a hook
	f, err := os.Open(writeFile(t, "in", ""))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	oldTerm := stdinIsTerminal
	defer func() { stdinIsTerminal = oldTerm }()
	stdinIsTerminal = func(*os.File) bool { return true }
	var out, errOut bytes.Buffer
	root := RootCmd()
	root.SetIn(f)
	code := cli.Drive(root, nil, &out, &errOut)
	if code != 0 || out.Len() != 0 || !strings.Contains(errOut.String(), "no --transcript") {
		t.Errorf("terminal: code %d out %q err %q", code, out.String(), errOut.String())
	}
	// --hook overrides the terminal check
	out.Reset()
	errOut.Reset()
	root = RootCmd()
	root.SetIn(f)
	if cli.Drive(root, []string{"--hook"}, &out, &errOut); strings.TrimSpace(out.String()) != "{}" {
		t.Errorf("--hook on a terminal: %q", out.String())
	}
}

func TestStdinIsTerminal(t *testing.T) {
	f, err := os.Open(writeFile(t, "x", ""))
	if err != nil {
		t.Fatal(err)
	}
	if stdinIsTerminal(f) {
		t.Error("a regular file is not a terminal")
	}
	f.Close()
	if !stdinIsTerminal(f) { // a closed file cannot be stat-ed: not read
		t.Error("an unreadable stdin is treated as a terminal")
	}
}

func TestScanTurn(t *testing.T) {
	apiErr := line(t, map[string]any{"type": "assistant", "uuid": "e", "isApiErrorMessage": true,
		"message": map[string]any{"role": "assistant", "content": []map[string]any{{"type": "text", "text": offerText}}}})
	side := line(t, map[string]any{"type": "assistant", "uuid": "s", "isSidechain": true,
		"message": map[string]any{"role": "assistant", "content": []map[string]any{{"type": "text", "text": offerText}}}})
	toolOnly := line(t, map[string]any{"type": "assistant", "uuid": "t",
		"message": map[string]any{"role": "assistant", "content": []map[string]any{{"type": "tool_use", "id": "x", "name": "Bash"}}}})
	result := line(t, map[string]any{"type": "user", "uuid": "r",
		"message": map[string]any{"role": "user", "content": []map[string]any{{"type": "tool_result", "tool_use_id": "x", "content": "ok"}}}})
	buf := user(t, "u1", "go") + assistant(t, "a1", "Fait.") + toolOnly + result + apiErr + side + "half-written"
	r, opened, err := scanTurn([]byte(buf))
	if err != nil || !opened || r.anchor != "u1" || r.uuid != "a1" || r.text != "Fait." {
		t.Errorf("%+v %v %v", r, opened, err)
	}
	// a window that holds no user message is not opened
	if _, opened, _ := scanTurn([]byte(assistant(t, "a1", "x"))); opened {
		t.Error("opened without a user turn")
	}
	// a line past the scanner's bound is an error, not a silent drop
	if _, _, err := scanTurn(bytes.Repeat([]byte("a"), 65<<20)); err == nil {
		t.Error("no error for a 65 MiB line")
	}
}

func TestReplyOfWindows(t *testing.T) {
	old := firstWindow
	defer func() { firstWindow = old }()
	full := user(t, "u1", "go") + assistant(t, "a1", offerText) + assistant(t, "a3", "x"+strings.Repeat("y", 3000))
	// the window is smaller than the last reply: it grows until the turn opens
	firstWindow = 64
	r, err := replyOf(strings.NewReader(full), int64(len(full)))
	if err != nil || r.anchor != "u1" || !strings.HasPrefix(r.text, "x") {
		t.Errorf("%+v %v", r, err)
	}
	// a window that holds no newline at all
	firstWindow = 10
	flat := strings.Repeat("z", 100)
	if r, err := replyOf(strings.NewReader(flat), int64(len(flat))); err != nil || r.text != "" {
		t.Errorf("%+v %v", r, err)
	}
	// an empty transcript
	if r, err := replyOf(strings.NewReader(""), 0); err != nil || r.text != "" {
		t.Errorf("%+v %v", r, err)
	}
}

type badAt struct{}

func (badAt) ReadAt([]byte, int64) (int, error) { return 0, errors.New("io") }

type fillAt struct{}

func (fillAt) ReadAt(p []byte, _ int64) (int, error) {
	for i := range p {
		p[i] = 'a'
	}
	return len(p), nil
}

func TestReplyOfErrors(t *testing.T) {
	if _, err := replyOf(badAt{}, 10); err == nil || err.Error() != "io" {
		t.Errorf("read error: %v", err)
	}
	oldMax, oldFirst := maxTailBytes, firstWindow
	defer func() { maxTailBytes, firstWindow = oldMax, oldFirst }()
	// a turn that does not open inside the cap is not judged
	maxTailBytes, firstWindow = 100, 10
	flat := user(t, "u1", "go") + strings.Repeat(assistant(t, "a", "x"), 5)
	if _, err := replyOf(strings.NewReader(flat), int64(len(flat))); err == nil || !strings.Contains(err.Error(), "does not open within") {
		t.Errorf("cap: %v", err)
	}
	// a scan error surfaces
	maxTailBytes, firstWindow = 1<<27, 1<<27
	if _, err := replyOf(fillAt{}, 65<<20); err == nil {
		t.Error("scan error swallowed")
	}
}

func TestReplyOfFileErrors(t *testing.T) {
	f := writeFile(t, "f", "")
	old := fstat
	defer func() { fstat = old }()
	// a usable FileInfo beside the error: ignoring the error would read the file
	fstat = func(*os.File) (os.FileInfo, error) { st, _ := os.Stat(f); return st, errors.New("stat") }
	if _, err := replyOfFile(f); err == nil || err.Error() != "stat" {
		t.Errorf("stat: %v", err)
	}
	if err := os.Chmod(f, 0); err == nil {
		if _, err := replyOfFile(f); err == nil && os.Geteuid() != 0 {
			t.Error("unreadable file read")
		}
	}
}

func TestClip(t *testing.T) {
	if clip("abc", 5) != "abc" || clip("abcdéf", 5) != "abcdé…" {
		t.Error("clip")
	}
}

func TestAppendLineRotatesAndFails(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "d", "log")
	if err := appendLine(p, []byte("a\n")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, bytes.Repeat([]byte("x"), maxLogBytes), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := appendLine(p, []byte("b\n")); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); string(b) != "b\n" {
		t.Errorf("log %q", b)
	}
	if _, err := os.Stat(p + ".1"); err != nil {
		t.Error("no rotation")
	}
	if err := appendLine(dir, []byte("c")); err == nil || !strings.Contains(err.Error(), "directory") {
		t.Errorf("a directory was appended to: %v", err)
	}
}

func TestWhy(t *testing.T) {
	t.Chdir(t.TempDir())
	dir := isolate(t)
	if _, e, code := run(t, "", "why"); code != 2 || !strings.Contains(e, "no refusal logged yet") {
		t.Errorf("no log: %d %q", code, e)
	}
	// a log that exists but cannot be read (a directory) is another message
	if err := os.Mkdir(filepath.Join(dir, "denials.jsonl"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, e, code := run(t, "", "why"); code != 2 || !strings.Contains(e, "directory") || strings.Contains(e, "logged yet") {
		t.Errorf("unreadable log: %d %q", code, e)
	}
	if err := os.Remove(filepath.Join(dir, "denials.jsonl")); err != nil {
		t.Fatal(err)
	}
	old := now
	defer func() { now = old }()
	now = func() time.Time { return time.Date(2026, 12, 17, 18, 0, 0, 0, time.UTC) }
	recordDeny("s1", "/t", "a1", "Je peux ouvrir une issue.")
	if err := appendLine(filepath.Join(dir, "denials.jsonl"), []byte("garbage that is not json at all\n")); err != nil {
		t.Fatal(err)
	}
	out, _, code := run(t, "", "why", "-n", "5")
	if code != 0 || !strings.Contains(out, "2026-12-17T18:00:00Z session s1 uuid a1") || !strings.Contains(out, "unreadable record: garbage") {
		t.Errorf("code %d out %q", code, out)
	}
	// recordDeny without a state directory is silent
	stateDir = func() (string, error) { return "", errors.New("none") }
	recordDeny("s", "/t", "u", "p")
}

func TestMain_(t *testing.T) {
	oldArgs := os.Args
	defer func() { os.Args = oldArgs }()
	os.Args = []string{"issueoffer", "--help"}
	main()
}

var realStateDir = stateDir

func TestDefaultStateDir(t *testing.T) {
	home := t.TempDir()
	for _, k := range []string{"HOME", "XDG_CONFIG_HOME", "APPDATA"} {
		t.Setenv(k, home)
	}
	d, err := realStateDir()
	if err != nil || filepath.Base(d) != "issueoffer" || filepath.Base(filepath.Dir(d)) != "fleettools" {
		t.Errorf("%q %v", d, err)
	}
	for _, k := range []string{"HOME", "XDG_CONFIG_HOME", "APPDATA"} {
		t.Setenv(k, "")
	}
	if d, err := realStateDir(); err == nil {
		t.Errorf("no config dir, got %q", d)
	}
}

func TestHelpRequestedRunsNothing(t *testing.T) {
	root := RootCmd()
	root.InitDefaultHelpFlag()
	if err := root.Flags().Set("help", "true"); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	root.SetOut(&out)
	if err := root.RunE(root, nil); err != nil || out.Len() != 0 {
		t.Errorf("%v %q", err, out.String())
	}
}

func TestReplyWithoutUserMessage(t *testing.T) {
	isolate(t)
	tr := writeFile(t, "t.jsonl", assistant(t, "a1", offerText))
	if out, _, _ := run(t, payload("s", tr), "--hook"); !strings.Contains(out, `"block"`) {
		t.Errorf("partial turn: %q", out)
	}
}

// Each early allow says WHY on stderr; the reason is what tells the guards
// apart, since every one of them ends in the same "{}".
func TestHookAllowReasons(t *testing.T) {
	isolate(t)
	tr := writeFile(t, "t.jsonl", user(t, "u1", "go")+assistant(t, "a1", offerText))
	cases := []struct{ name, in, want string }{
		{"not json", "garbage", "not JSON"},
		{"no transcript", `{"session_id":"s"}`, "names no transcript"},
		{"missing transcript", payload("s", filepath.Join(t.TempDir(), "absent.jsonl")), "no such file"},
	}
	for _, c := range cases {
		out, e, code := run(t, c.in, "--hook")
		if code != 0 || strings.TrimSpace(out) != "{}" || !strings.Contains(e, c.want) {
			t.Errorf("%s: %d %q %q", c.name, code, out, e)
		}
	}
	// the same payload does block, so the cases above stop for their reason
	if out, _, _ := run(t, payload("s", tr), "--hook"); !strings.Contains(out, `"block"`) {
		t.Errorf("control: %q", out)
	}
}

func TestTranscriptMissingFileMessage(t *testing.T) {
	_, e, code := run(t, "", "--transcript", filepath.Join(t.TempDir(), "absent.jsonl"))
	if code == 0 || !strings.Contains(e, "no such file") {
		t.Errorf("%d %q", code, e)
	}
}

func TestHelpRequestedIgnoresStdin(t *testing.T) {
	isolate(t)
	tr := writeFile(t, "t.jsonl", user(t, "u1", "go")+assistant(t, "a1", offerText))
	root := RootCmd()
	root.InitDefaultHelpFlag()
	if err := root.Flags().Set("help", "true"); err != nil {
		t.Fatal(err)
	}
	var out, e bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&e)
	root.SetIn(strings.NewReader(payload("s", tr)))
	if err := root.RunE(root, nil); err != nil || out.Len() != 0 || e.Len() != 0 {
		t.Errorf("%v %q %q", err, out.String(), e.String())
	}
}

func TestNoDenyLogWithoutStateDir(t *testing.T) {
	t.Chdir(t.TempDir())
	old := stateDir
	defer func() { stateDir = old }()
	stateDir = func() (string, error) { return "", errors.New("none") }
	oldLog := appendLog
	defer func() { appendLog = oldLog }()
	calls := 0
	appendLog = func(string, []byte) error { calls++; return nil }
	recordDeny("s", "/t", "u", "p")
	if _, err := os.Stat("denials.jsonl"); err == nil || calls != 0 {
		t.Errorf("a log was written without a state directory (%d calls)", calls)
	}
	stateDir = func() (string, error) { return t.TempDir(), nil }
	recordDeny("s", "/t", "u", "p")
	if calls != 1 {
		t.Errorf("a record was not written: %d calls", calls)
	}
}
