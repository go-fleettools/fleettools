package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
)

func runErr(t *testing.T, in string, args ...string) (string, string, error) {
	return run(t, in, args...)
}

func TestHookSaysWhyItAllows(t *testing.T) {
	redirectState(t)
	good := write(t, t.TempDir(), user(t, "u1", "go"), assistant(t, "a1", claim))
	for name, c := range map[string]struct{ in, msg string }{
		"not json":      {"nope", "not JSON"},
		"no transcript": {`{"session_id":"s"}`, "names no transcript"},
		"subagent":      {`{"transcript_path":"` + good + `","session_id":"s","agent_id":"a"}`, "subagent"},
		"unreadable":    {`{"transcript_path":"/does/not/exist","session_id":"s"}`, "no such file"},
		"bad session":   {payload(good, "../x"), "cannot keep state"},
	} {
		_, stderr, err := run(t, c.in, "--hook")
		if err != nil || !strings.Contains(stderr, c.msg) {
			t.Errorf("%s: stderr=%q err=%v want %q", name, stderr, err, c.msg)
		}
	}
	// a bad session without a claim is silent, and so is an excused one
	clean := write(t, t.TempDir(), user(t, "u1", "go"), assistant(t, "a1", "all green"))
	if _, stderr, _ := run(t, payload(clean, "../x"), "--hook"); stderr != "" {
		t.Errorf("clean reply, bad session: %q", stderr)
	}
	ev := write(t, t.TempDir(), user(t, "u1", "go"), toolUse(t, "a0", "Agent", "x"),
		toolResultErr(t, "r0", "tua0", "429 usage_limit_reached"), assistant(t, "a1", claim))
	if _, stderr, _ := run(t, payload(ev, "../x"), "--hook"); stderr != "" {
		t.Errorf("excused reply, bad session: %q", stderr)
	}
}

func TestHookReadError(t *testing.T) {
	var out, errb bytes.Buffer
	c := RootCmd()
	c.SetArgs([]string{"--hook"})
	c.SetOut(&out)
	c.SetErr(&errb)
	c.SetIn(iotest.ErrReader(errors.New("boom")))
	if err := c.Execute(); err != nil || !strings.Contains(errb.String(), "cannot read the hook payload") {
		t.Fatalf("%q %v", errb.String(), err)
	}
}

func TestHookCleanReplyWritesNothing(t *testing.T) {
	state := redirectState(t)
	p := write(t, t.TempDir(), user(t, "u1", "go"), assistant(t, "a1", "all green"))
	out, stderr, _ := run(t, payload(p, "s9"), "--hook")
	if strings.TrimSpace(out) != "{}" || stderr != "" {
		t.Fatalf("%q %q", out, stderr)
	}
	if _, err := os.Stat(filepath.Join(state, "denials.jsonl")); err == nil {
		t.Fatal("a clean reply must not be logged")
	}
}

func TestHookStandsDownMessage(t *testing.T) {
	redirectState(t)
	d := t.TempDir()
	ls := []string{user(t, "u1", "go")}
	var last string
	for i := 0; i < 3; i++ {
		ls = append(ls, assistant(t, "a"+string(rune('0'+i)), claim+strings.Repeat(" ", i)))
		p := write(t, d, ls...)
		_, last, _ = run(t, payload(p, "s7"), "--hook")
	}
	if !strings.Contains(last, "standing down") {
		t.Fatalf("%q", last)
	}
}

func TestHelpAndUsage(t *testing.T) {
	out, errs, err := run(t, "", "--help")
	if err != nil || !strings.Contains(out+errs, "quotaclaim") {
		t.Fatalf("%q %q %v", out, errs, err)
	}
	_, _, err = run(t, "")
	if err == nil || !strings.Contains(err.Error(), "no transcript") {
		t.Fatalf("%v", err)
	}
}

func TestRunEStopsOnAHelpFlag(t *testing.T) {
	c := RootCmd()
	c.InitDefaultHelpFlag()
	if err := c.Flags().Set("help", "true"); err != nil {
		t.Fatal(err)
	}
	if err := c.RunE(c, nil); err != nil {
		t.Fatalf("help requested must not run the gate: %v", err)
	}
}

func TestClip(t *testing.T) {
	if clip("abc", 3) != "abc" || clip("abcd", 3) != "abc…" || clip("é", 1) != "é" {
		t.Fatal("clip")
	}
}

func TestReasonTruncatesThePlural(t *testing.T) {
	var fs []finding
	for _, s := range []string{"one", "two", "three", "four", "five"} {
		fs = append(fs, finding{uuid: s})
		fs[len(fs)-1].Sentence = s
	}
	r := reason(fs)
	if !strings.Contains(r, "and 2 more") || strings.Contains(r, `"four"`) || !strings.Contains(r, `"three"`) {
		t.Fatal(r)
	}
	if strings.Contains(reason(fs[:3]), "more") {
		t.Fatal("exactly three is not more")
	}
}

func TestStatePath(t *testing.T) {
	redirectState(t)
	if _, ok := statePath("../x"); ok {
		t.Fatal("path traversal")
	}
	if _, ok := statePath(""); ok {
		t.Fatal("empty")
	}
	if p, ok := statePath("abc-1"); !ok || !strings.HasSuffix(p, filepath.Join("sessions", "abc-1.json")) {
		t.Fatal(p)
	}
	stateDir = func() (string, error) { return "", errors.New("none") }
	if _, ok := statePath("abc"); ok {
		t.Fatal("no state dir")
	}
}

func TestDefaultStateDir(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	if _, err := stateDir(); err == nil {
		t.Fatal("no HOME, no config dir: the error must reach the caller")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if d, err := stateDir(); err != nil || !strings.HasSuffix(d, filepath.Join("fleettools", "quotaclaim")) {
		t.Fatalf("%q %v", d, err)
	}
}

func TestWhyNeedsAStateDir(t *testing.T) {
	old := stateDir
	stateDir = func() (string, error) { return "", errors.New("none") }
	defer func() { stateDir = old }()
	_, _, err := run(t, "", "why")
	if err == nil || !strings.Contains(err.Error(), "no state directory") {
		t.Fatalf("%v", err)
	}
}

func TestWhyShowsTheLastNAndBadRecords(t *testing.T) {
	state := redirectState(t)
	log := `{"time":"t1","session":"s","uuid":"u1","sentences":["first"]}
not json
{"time":"t3","session":"s","uuid":"u3","sentences":["third"]}
`
	if err := os.WriteFile(filepath.Join(state, "denials.jsonl"), []byte(log), 0o600); err != nil {
		t.Fatal(err)
	}
	out, _, err := run(t, "", "why", "-n", "2")
	if err != nil || strings.Contains(out, "first") || !strings.Contains(out, "unreadable record") || !strings.Contains(out, "third") {
		t.Fatalf("%q %v", out, err)
	}
	out, _, _ = run(t, "", "why", "-n", "9")
	if !strings.Contains(out, "first") {
		t.Fatalf("%q", out)
	}
}

func TestAppendLine(t *testing.T) {
	d := t.TempDir()
	p := filepath.Join(d, "sub", "log.jsonl")
	if err := appendLine(p, []byte("a\n")); err != nil {
		t.Fatal(err)
	}
	if err := appendLine(p, []byte("b\n")); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); string(b) != "a\nb\n" {
		t.Fatalf("%q", b)
	}
	// rotation at the size bound
	big := bytes.Repeat([]byte("x"), maxLogBytes)
	if err := os.WriteFile(p, big, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := appendLine(p, []byte("c\n")); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); string(b) != "c\n" {
		t.Fatalf("not rotated: %d bytes", len(b))
	}
	if b, _ := os.ReadFile(p + ".1"); len(b) != maxLogBytes {
		t.Fatalf("rotated copy %d", len(b))
	}
	// just under the bound is not rotated
	if err := os.WriteFile(p, big[:maxLogBytes-1], 0o600); err != nil {
		t.Fatal(err)
	}
	_ = appendLine(p, []byte("d\n"))
	if b, _ := os.ReadFile(p); len(b) != maxLogBytes+1 {
		t.Fatalf("rotated too early: %d", len(b))
	}
	// the directory cannot be created: a file is in the way
	if err := appendLine(filepath.Join(p, "x", "y"), nil); err == nil {
		t.Fatal("mkdir must fail")
	}
	// the log is a directory: the error is the open's, not a write on nothing
	if err := appendLine(d, []byte("x")); err == nil || !strings.Contains(err.Error(), "directory") {
		t.Fatalf("open must fail: %v", err)
	}
}

func TestRecordDenyWithoutStateDirIsSilent(t *testing.T) {
	old := stateDir
	stateDir = func() (string, error) { return "", errors.New("none") }
	defer func() { stateDir = old }()
	recordDeny("s", "t", []finding{{uuid: "u"}})
	if denyLogPath() != "" {
		t.Fatal("no state dir, no path")
	}
}

func TestTurnsOfReaderError(t *testing.T) {
	if _, err := turnsOf(iotest.ErrReader(errors.New("boom"))); err == nil {
		t.Fatal("a failing reader must be reported")
	}
}

func TestLastTurnOfFileErrors(t *testing.T) {
	if _, err := lastTurnOfFile(filepath.Join(t.TempDir(), "none")); err == nil || !strings.Contains(err.Error(), "no such file") {
		t.Fatalf("%v", err)
	}
	f := write(t, t.TempDir(), user(t, "u1", "x"))
	old := fstat
	fstat = func(f *os.File) (os.FileInfo, error) {
		st, _ := old(f)
		return st, errors.New("stat failed")
	}
	_, err := lastTurnOfFile(f)
	fstat = old
	if err == nil || !strings.Contains(err.Error(), "stat failed") {
		t.Fatalf("%v", err)
	}
	if _, err := lastTurnOfFile(t.TempDir()); err == nil || strings.Contains(err.Error(), "no turn") {
		t.Fatalf("reading a directory must report the read error: %v", err)
	}
}

type failAt struct{ err error }

func (f failAt) ReadAt([]byte, int64) (int, error) { return 0, f.err }

func TestLastTurnReadError(t *testing.T) {
	if _, err := lastTurn(failAt{errors.New("disk")}, 10); err == nil || !strings.Contains(err.Error(), "disk") {
		t.Fatalf("%v", err)
	}
}

func TestLastTurnWindows(t *testing.T) {
	old := firstWindow
	firstWindow = 512
	defer func() { firstWindow = old }()

	filler := strings.Repeat("z", 300)
	var ls []string
	ls = append(ls, user(t, "u0", "earlier"), assistant(t, "a0", claim))
	ls = append(ls, user(t, "u1", "the turn"))
	for i := 0; i < 20; i++ {
		ls = append(ls, assistant(t, "f"+string(rune('a'+i)), filler))
	}
	ls = append(ls, assistant(t, "last", claim))
	p := write(t, t.TempDir(), ls...)
	got, err := lastTurnOfFile(p)
	if err != nil {
		t.Fatal(err)
	}
	// the opening entry lies far outside the first window: the window grew
	if !got.opened || got.anchor != "u1" || len(got.texts) != 21 {
		t.Fatalf("anchor %q opened %v texts %d", got.anchor, got.opened, len(got.texts))
	}
	// the claim of the EARLIER turn is not this turn's
	if n := len(got.claims(nil)); n != 1 {
		t.Fatalf("claims %d", n)
	}

	// a turn that opens inside the first window is read in one go
	p = write(t, t.TempDir(), user(t, "u1", "x"), assistant(t, "a1", claim))
	if got, err = lastTurnOfFile(p); err != nil || got.anchor != "u1" {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestLastTurnWithoutOpeningEntry(t *testing.T) {
	// text with no user turn before it: judged as a partial turn
	p := write(t, t.TempDir(), assistant(t, "a1", claim))
	got, err := lastTurnOfFile(p)
	if err != nil || got.opened || len(got.texts) != 1 {
		t.Fatalf("%+v %v", got, err)
	}
	// nothing at all
	p = write(t, t.TempDir(), toolUse(t, "a1", "Bash", "ls"))
	if _, err := lastTurnOfFile(p); err == nil || !strings.Contains(err.Error(), "no turn") {
		t.Fatalf("%v", err)
	}
}

func TestLastTurnLineTooLong(t *testing.T) {
	if testing.Short() {
		t.Skip("writes 65 MiB")
	}
	p := filepath.Join(t.TempDir(), "big.jsonl")
	body := `{"type":"user","uuid":"u","message":{"role":"user","content":"` + strings.Repeat("a", 65<<20) + `"}}` + "\n"
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	// the scanner's own bound, below the cap: raise the cap to reach it
	old := maxTailBytes
	maxTailBytes = 1 << 30
	defer func() { maxTailBytes = old }()
	if _, err := lastTurnOfFile(p); err == nil || !strings.Contains(err.Error(), "too long") {
		t.Fatalf("a line over the scanner bound must be reported, not skipped: %v", err)
	}
	// and under the real cap the same file is refused for its size
	maxTailBytes = old
	if _, err := lastTurnOfFile(p); err == nil || !strings.Contains(err.Error(), "does not open within") {
		t.Fatalf("a line over the cap must be reported, not skipped: %v", err)
	}
}

func TestSweepErrors(t *testing.T) {
	d := t.TempDir()
	if _, _, err := run(t, "", "sweep", d); err == nil || !strings.Contains(err.Error(), "no transcript") {
		t.Fatalf("empty dir: %v", err)
	}
	if _, _, err := run(t, "", "sweep", filepath.Join(d, "[")); err == nil || strings.Contains(err.Error(), "no transcript") {
		t.Fatalf("a malformed glob pattern must be reported as such: %v", err)
	}
	if _, err := newest(filepath.Join(d, "["), 1); err == nil {
		t.Fatal("newest must report a malformed pattern")
	}
	t.Setenv("HOME", "")
	if _, _, err := run(t, "", "sweep"); err == nil || strings.Contains(err.Error(), "no transcript") {
		t.Fatalf("an unknown home must be reported as such: %v", err)
	}
}

func TestSweepDefaultDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	proj := filepath.Join(home, ".claude", "projects", "p")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, proj, user(t, "u1", "go"), assistant(t, "a1", claim))
	out, _, err := run(t, "", "sweep")
	if err != nil || !strings.Contains(out, "refused 1") {
		t.Fatalf("%q %v", out, err)
	}
}

func TestSweepCountsExcusedAndUnreadable(t *testing.T) {
	d := t.TempDir()
	proj := filepath.Join(d, "p")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proj, "a.jsonl"), []byte(strings.Join([]string{
		user(t, "u1", "go"), toolUse(t, "x", "Agent", "x"),
		toolResultErr(t, "r", "tux", "429 usage_limit_reached"), assistant(t, "a1", claim)}, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// a directory named like a transcript cannot be read as one
	if err := os.Mkdir(filepath.Join(proj, "b.jsonl"), 0o755); err != nil {
		t.Fatal(err)
	}
	out, _, err := run(t, "", "sweep", d)
	if err != nil || !strings.Contains(out, "excused by a usage-limit error 1") || !strings.Contains(out, "unreadable 1") || !strings.Contains(out, "refused 0") {
		t.Fatalf("%q %v", out, err)
	}
	out, _, _ = run(t, "", "sweep", "--last", "1", d)
	if !strings.Contains(out, "transcripts 1,") {
		t.Fatalf("--last: %q", out)
	}
}
