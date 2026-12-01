package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-fleettools/fleettools/internal/cli"
	"golang.org/x/mod/module"
)

// TestMain turns the test binary into a fake `go` when SUMWAIT_FAKEGO is set:
// the tests point goCmd at themselves, so the whole path (process group,
// environment, JSON decoding, kill on the hard end) runs for real.
func TestMain(m *testing.M) {
	if os.Getenv("SUMWAIT_FAKEGO") != "" {
		fakeGo()
		return
	}
	os.Exit(m.Run())
}

// step is one canned reply of the fake go; the last one repeats.
type step struct {
	Stdout  string
	Stderr  string
	Exit    int
	SleepMS int
}

// callLog is what the fake go saw, one line per call.
type callLog struct {
	Args      []string
	Dir       string
	ModCache  string
	GoFlags   string
	Toolchain string
	GoWork    string
	GoSumDB   string
	GoProxy   string
	HadGoSum  bool
	HadGoMod  bool
}

func fakeGo() {
	script := os.Getenv("SUMWAIT_FAKEGO_SCRIPT")
	var steps []step
	raw, err := os.ReadFile(script)
	if err == nil {
		err = json.Unmarshal(raw, &steps)
	}
	if err != nil || len(steps) == 0 {
		fmt.Fprintln(os.Stderr, "fake go: no script:", err)
		os.Exit(99)
	}
	n := 0
	if b, err := os.ReadFile(script + ".n"); err == nil {
		n, _ = strconv.Atoi(string(b))
	}
	os.WriteFile(script+".n", []byte(strconv.Itoa(n+1)), 0o600)
	wd, _ := os.Getwd()
	_, goSum := os.Stat("go.sum")
	_, goMod := os.Stat("go.mod")
	l, _ := json.Marshal(callLog{os.Args[1:], wd, os.Getenv("GOMODCACHE"), os.Getenv("GOFLAGS"), os.Getenv("GOTOOLCHAIN"),
		os.Getenv("GOWORK"), os.Getenv("GOSUMDB"), os.Getenv("GOPROXY"), goSum == nil, goMod == nil})
	f, _ := os.OpenFile(script+".log", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	f.Write(append(l, '\n'))
	f.Close()
	s := steps[min(n, len(steps)-1)]
	time.Sleep(time.Duration(s.SleepMS) * time.Millisecond)
	os.Stdout.WriteString(s.Stdout)
	os.Stderr.WriteString(s.Stderr)
	os.Exit(s.Exit)
}

const mod = "example.com/Mod"

var t0 = time.Date(2026, 11, 29, 21, 0, 0, 0, time.UTC)

// verified, absent and the other canned stdout of `go mod download -json`.
func dlJSON(m string, fields map[string]string) string {
	path, ver, _ := strings.Cut(m, "@")
	fields["Path"], fields["Version"] = path, ver
	b, _ := json.Marshal(fields)
	return string(b) + "\n"
}

func verifiedOut(m string) step {
	return step{Stdout: dlJSON(m, map[string]string{"Sum": "h1:aaaa=", "GoModSum": "h1:bbbb="})}
}

func errOut(m, msg string) step {
	return step{Stdout: dlJSON(m, map[string]string{"Error": msg}), Exit: 1}
}

// sumdb404 is the message go prints when the checksum database says 404 about
// example.com/Mod@v1.0.0 (captured from the real toolchain by
// TestRealGoSumdbLagIsAbsent, which asserts the same shape).
const sumdb404 = "example.com/Mod@v1.0.0: verifying module: reading https://sum.golang.org/lookup/example.com/!mod@v1.0.0: 404 Not Found"

// rig installs a clock whose sleeps advance it, the go environment, a fake go
// replaying steps and a durable (per-test) cache directory.
func rig(t *testing.T, cfg config, steps ...step) (*time.Duration, func() []callLog) {
	t.Helper()
	clock := t0
	var total time.Duration
	oldNow, oldSleep, oldEnv, oldJit, oldCmd, oldCache := now, sleep, goEnv, jitter, goCmd, cacheDir
	oldGoTimeout, oldKill := goTimeout, killMargin
	t.Cleanup(func() {
		now, sleep, goEnv, jitter, goCmd, cacheDir = oldNow, oldSleep, oldEnv, oldJit, oldCmd, oldCache
		goTimeout, killMargin = oldGoTimeout, oldKill
	})
	jitter = func(d time.Duration) time.Duration { return d }
	now = func() time.Time { return clock }
	var sleeps int
	sleep = func(d time.Duration) {
		clock = clock.Add(d)
		total += d
		sleeps++
		// A loop that outlives every bound a test sets is the defect, and it
		// must fail at once, as an assertion, rather than run to the suite's
		// timeout (the drive is on the test goroutine, so Fatalf unwinds it).
		if total > 30*time.Hour || sleeps > 150 || d < 0 {
			t.Fatalf("sumwait slept past every bound: %d sleeps, %s, last %s", sleeps, total, d)
		}
	}
	goEnv = func() (config, error) { return cfg, nil }
	dir := t.TempDir()
	cacheDir = func() (string, error) { return dir, nil }
	return &total, fakeGoOf(t, dir, steps)
}

// fakeGoOf points goCmd at this test binary replaying steps.
func fakeGoOf(t *testing.T, dir string, steps []step) func() []callLog {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if len(steps) == 0 {
		steps = []step{{Exit: 98, Stderr: "fake go was not expected to run"}}
	}
	script := filepath.Join(dir, "script.json")
	b, _ := json.Marshal(steps)
	if err := os.WriteFile(script, b, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SUMWAIT_FAKEGO", "1")
	t.Setenv("SUMWAIT_FAKEGO_SCRIPT", script)
	goCmd = exe
	return func() []callLog {
		var out []callLog
		raw, _ := os.ReadFile(script + ".log")
		for _, l := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
			var c callLog
			if json.Unmarshal([]byte(l), &c) == nil {
				out = append(out, c)
			}
		}
		return out
	}
}

func drive(args ...string) (int, string, string) {
	var o, e bytes.Buffer
	code := cli.Drive(RootCmd(), args, &o, &e)
	return code, o.String(), e.String()
}

func cfgOK() config { return config{sumdb: "sum.golang.org"} }

func TestVerifiedAtOnceRunsGoOnAThrowawayModule(t *testing.T) {
	slept, calls := rig(t, cfgOK(), verifiedOut(mod+"@v1.0.0"))
	code, out, _ := drive(mod + "@v1.0.0")
	if code != 0 || *slept != 0 {
		t.Fatalf("code %d slept %s out %q", code, *slept, out)
	}
	if want := "sumwait: example.com/Mod@v1.0.0 verified after 0s\n"; out != want {
		t.Fatalf("out %q", out)
	}
	c := calls()
	if len(c) != 1 || strings.Join(c[0].Args, " ") != "mod download -json example.com/Mod@v1.0.0" {
		t.Fatalf("calls %+v", c)
	}
	if !c[0].HadGoMod || c[0].HadGoSum || c[0].GoWork != "off" || c[0].Toolchain != "local" || !strings.Contains(c[0].GoFlags, "-modcacherw") {
		t.Fatalf("the go call must run in a module with no go.sum, off a workspace and a toolchain switch: %+v", c[0])
	}
	if !strings.Contains(c[0].Dir, filepath.Join("sumwait", "run-")) || c[0].ModCache == "" {
		t.Fatalf("durable run directory and own module cache expected: %+v", c[0])
	}
}

// Every call has a FRESH module cache and no go.sum, or a cached zip / a
// go.sum line could answer for the database (fetch.go:884).
func TestEveryRoundGetsAFreshModuleCache(t *testing.T) {
	_, calls := rig(t, cfgOK(), errOut(mod+"@v1.0.0", sumdb404), errOut(mod+"@v1.0.0", sumdb404), verifiedOut(mod+"@v1.0.0"))
	if code, out, _ := drive("--interval", "20s", mod+"@v1.0.0"); code != 0 {
		t.Fatalf("code %d out %q", code, out)
	}
	c := calls()
	if len(c) != 3 || c[0].ModCache == c[1].ModCache || c[1].ModCache == c[2].ModCache || c[0].ModCache == c[2].ModCache {
		t.Fatalf("each round needs its own GOMODCACHE: %+v", c)
	}
	if _, err := os.Stat(c[0].ModCache); err == nil {
		t.Fatalf("the cache %s was left behind", c[0].ModCache)
	}
	if _, err := os.Stat(c[0].Dir); err == nil {
		t.Fatalf("the run directory %s was left behind", c[0].Dir)
	}
}

func TestAbsentThenVerified(t *testing.T) {
	slept, _ := rig(t, cfgOK(), errOut(mod+"@v1.0.0", sumdb404), errOut(mod+"@v1.0.0", sumdb404), verifiedOut(mod+"@v1.0.0"))
	code, out, _ := drive("--interval", "20s", mod+"@v1.0.0")
	if code != 0 || *slept != 60*time.Second { // 20s then doubled to 40s
		t.Fatalf("code %d slept %s out %q", code, *slept, out)
	}
	if !strings.Contains(out, "verified after 1m0s") {
		t.Fatalf("out %q", out)
	}
}

func TestUnreadIsReportedAndRetried(t *testing.T) {
	_, calls := rig(t, cfgOK(), errOut(mod+"@v1.0.0", "example.com/Mod@v1.0.0: Get x: connection refused"), verifiedOut(mod+"@v1.0.0"))
	code, out, _ := drive(mod + "@v1.0.0")
	if code != 0 || len(calls()) != 2 {
		t.Fatalf("code %d calls %d out %q", code, len(calls()), out)
	}
}

func TestUnreadAtTheEndExits2NotAbsent(t *testing.T) {
	rig(t, cfgOK(), errOut(mod+"@v1.0.0", sumdb404), errOut(mod+"@v1.0.0", "example.com/Mod@v1.0.0: reading https://p/x: 500 Internal Server Error"))
	code, out, errs := drive("--deadline", "1m", "--interval", "30s", mod+"@v1.0.0")
	if code != 2 || !strings.Contains(out, "UNREAD") || !strings.Contains(errs, "unread is not absent") || !strings.Contains(out, "500 Internal Server Error") {
		t.Fatalf("code %d out %q err %q", code, out, errs)
	}
}

func TestDeadlineNamesTheAbsentModule(t *testing.T) {
	msg := sumdb404 + "\n\tserver response: Failed to connect \x1b[31m" + strings.Repeat("x", 500)
	slept, calls := rig(t, cfgOK(), errOut(mod+"@v1.0.0", msg))
	code, out, _ := drive("--deadline", "2m", "--interval", "1m", mod+"@v1.0.0")
	if code != 1 || !strings.Contains(out, "example.com/Mod@v1.0.0 still absent") {
		t.Fatalf("code %d out %q", code, out)
	}
	// round 1, 1m, round 2, then one last round 5s before the deadline.
	if len(calls()) != 3 || *slept != 2*time.Minute-finalMargin {
		t.Fatalf("calls %d slept %s", len(calls()), *slept)
	}
	if strings.Contains(out, "\x1b") || len(out) > 1500 {
		t.Fatalf("go's message must be sanitised and bounded: %q", out)
	}
	if want := "blocked until at least " + t0.Add(2*time.Minute-finalMargin).Format(time.RFC3339); !strings.Contains(out, want) {
		t.Fatalf("want %q in %q", want, out)
	}
}

// A deadline under the interval is used: the last wait is shortened to what
// remains and a last round runs shortly before the deadline.
func TestDeadlineUnderIntervalIsUsed(t *testing.T) {
	slept, calls := rig(t, cfgOK(), errOut(mod+"@v1.0.0", sumdb404))
	code, out, _ := drive("--deadline", "50s", "--interval", "1m", mod+"@v1.0.0")
	if *slept != 45*time.Second || len(calls()) != 2 || code != 1 {
		t.Fatalf("deadline 50s: slept %s, code %d calls %d out %q", *slept, code, len(calls()), out)
	}
}

func TestSeveralModulesEachReportedOnce(t *testing.T) {
	_, calls := rig(t, cfgOK(), verifiedOut(mod+"@v1.0.0"))
	code, out, _ := drive(mod+"@v1.0.0", mod+"@v1.0.0")
	if code != 0 || strings.Count(out, "verified") != 2 || len(calls()) != 2 {
		t.Fatalf("code %d out %q", code, out)
	}
}

func TestIndexedModuleIsNotAskedAgain(t *testing.T) {
	a, b := "example.com/A@v1.0.0", "example.com/B@v1.0.0"
	_, calls := rig(t, cfgOK(), verifiedOut(a), errOut(b, "example.com/B@v1.0.0: boom"), verifiedOut(b))
	if code, out, _ := drive(a, b); code != 0 {
		t.Fatalf("code %d out %q", code, out)
	}
	c := calls()
	if len(c) != 3 || c[2].Args[len(c[2].Args)-1] != b {
		t.Fatalf("A is verified in round 1 and not asked again: %+v", c)
	}
}

// What go prints is what is judged: a result that is not a result is UNREAD.
func TestNoUsableResultIsUnread(t *testing.T) {
	for name, s := range map[string]step{
		"garbage":       {Stdout: "not json", Exit: 1, Stderr: "go: boom\x1b[0m"},
		"empty":         {Exit: 2},
		"other module":  {Stdout: dlJSON("example.com/Other@v1.0.0", map[string]string{"Sum": "h1:a=", "GoModSum": "h1:b="})},
		"no checksums":  {Stdout: dlJSON(mod+"@v1.0.0", map[string]string{})},
		"sum, exit 1":   {Stdout: dlJSON(mod+"@v1.0.0", map[string]string{"Sum": "h1:a=", "GoModSum": "h1:b="}), Exit: 1},
		"only the zip":  {Stdout: dlJSON(mod+"@v1.0.0", map[string]string{"Sum": "h1:a="})},
		"only the mod":  {Stdout: dlJSON(mod+"@v1.0.0", map[string]string{"GoModSum": "h1:b="})},
		"wrong version": {Stdout: dlJSON(mod+"@v1.0.1", map[string]string{"Sum": "h1:a=", "GoModSum": "h1:b="})},
	} {
		rig(t, cfgOK(), s)
		code, out, _ := drive("--deadline", "15s", mod+"@v1.0.0")
		if code != 2 || !strings.Contains(out, "UNREAD") {
			t.Errorf("%s: code %d out %q", name, code, out)
		}
	}
}

// go cannot be run at all: nothing to wait for, said at once.
func TestGoMissingEndsTheRun(t *testing.T) {
	slept, _ := rig(t, cfgOK(), verifiedOut(mod+"@v1.0.0"))
	goCmd = filepath.Join(t.TempDir(), "no-such-go")
	code, _, errs := drive(mod + "@v1.0.0")
	if code != 2 || *slept != 0 || !strings.Contains(errs, "nothing to wait for") {
		t.Fatalf("code %d slept %s err %q", code, *slept, errs)
	}
}

// A configuration error go names is the same every round: the run ends at
// once instead of retrying for the whole deadline.
func TestPermanentConfigurationErrorsEndTheRunAtOnce(t *testing.T) {
	for _, msg := range permanent {
		slept, calls := rig(t, cfgOK(), errOut(mod+"@v1.0.0", "example.com/Mod@v1.0.0: "+msg+": x"))
		code, _, errs := drive(mod + "@v1.0.0")
		if code != 2 || *slept != 0 || len(calls()) != 1 || !strings.Contains(errs, msg) {
			t.Errorf("%q: code %d slept %s calls %d err %q", msg, code, *slept, len(calls()), errs)
		}
	}
}

func TestRefusals(t *testing.T) {
	cases := []struct {
		cfg  config
		want string
	}{
		{config{sumdb: "off"}, "GOSUMDB=off"},
		{config{sumdb: "off https://x"}, "GOSUMDB=off"},
		{config{sumdb: ""}, "GOSUMDB is empty"},
		{config{sumdb: "  "}, "GOSUMDB is empty"},
		{config{sumdb: "sum.golang.org", nosumdb: "example.com"}, "matches GONOSUMDB"},
		{config{sumdb: "sum.golang.org", nosumdb: "foo.org,example.com/Mod"}, "matches GONOSUMDB"},
		{config{sumdb: "sum.golang.org", flags: "-mod=mod -insecure"}, "-insecure"},
		{config{sumdb: "sum.golang.org", flags: "-modfile=x.mod"}, "-modfile"},
		{config{sumdb: "sum.golang.org", flags: "--modfile=x.mod"}, "-modfile"},
		{config{sumdb: "sum.golang.org", flags: "-mod=mod -modfile"}, "-modfile"},
		{config{sumdb: "sum.golang.org", flags: "--modfile"}, "-modfile"},
		{config{sumdb: "sum.golang.org", flags: "--insecure"}, "-insecure"},
		{config{sumdb: "sum.golang.org", flags: "-insecure=true"}, "-insecure"},
		{config{sumdb: "sum.golang.org", flags: "--insecure=1"}, "-insecure"},
		{config{sumdb: "sum.golang.org", flags: "-overlay=o.json"}, "-overlay"},
		{config{sumdb: "sum.golang.org", flags: "-insecurely"}, "-insecurely"},
	}
	for _, c := range cases {
		rig(t, c.cfg) // the fake go fails the test if it is run (exit 98)
		code, out, errs := drive(mod + "@v1.0.0")
		if code != 2 || !strings.Contains(errs, c.want) || out != "" {
			t.Errorf("%+v: code %d out %q err %q, want %q", c.cfg, code, out, errs, c.want)
		}
	}
	// Patterns that do not match, and flags that merely look alike, do not refuse.
	for _, cfg := range []config{
		{sumdb: "sum.golang.org", nosumdb: "example.org", flags: "-mod=mod -modcacherw"},
		{sumdb: "sum.golang.org", nosumdb: "example.com/Mo"},
	} {
		rig(t, cfg, verifiedOut(mod+"@v1.0.0"))
		if code, out, errs := drive(mod + "@v1.0.0"); code != 0 {
			t.Errorf("%+v: code %d out %q err %q", cfg, code, out, errs)
		}
	}
}

func TestGoEnvFailureIsAnUnreadEnvironment(t *testing.T) {
	rig(t, config{})
	goEnv = func() (config, error) { return config{}, errors.New("fake") }
	code, _, errs := drive(mod + "@v1.0.0")
	if code != 2 || !strings.Contains(errs, "cannot read the go environment") {
		t.Fatalf("code %d err %q", code, errs)
	}
}

func TestNoDurableDirectoryIsRefused(t *testing.T) {
	rig(t, cfgOK())
	cacheDir = func() (string, error) { return "", errors.New("no HOME") }
	if code, _, errs := drive(mod + "@v1.0.0"); code != 2 || !strings.Contains(errs, "no durable directory") {
		t.Fatalf("code %d err %q", code, errs)
	}
	// A cache directory that cannot be created (a file is in the way).
	d := t.TempDir()
	if err := os.WriteFile(filepath.Join(d, "sumwait"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cacheDir = func() (string, error) { return d, nil }
	if code, _, _ := drive(mod + "@v1.0.0"); code != 2 {
		t.Fatalf("code %d", code)
	}
}

func TestServerFlagSetsGOSUMDBForGoAndForTheRefusals(t *testing.T) {
	_, calls := rig(t, config{sumdb: "off"}, verifiedOut(mod+"@v1.0.0"))
	code, out, _ := drive("--server", "https://sumdb.example", mod+"@v1.0.0")
	if code != 0 {
		t.Fatalf("--server replaces the environment's GOSUMDB: code %d out %q", code, out)
	}
	if c := calls(); len(c) != 1 || c[0].GoSumDB != "sum.golang.org https://sumdb.example" {
		t.Fatalf("%+v", c)
	}
	// Without --server, go's own GOSUMDB is left alone.
	_, calls = rig(t, cfgOK(), verifiedOut(mod+"@v1.0.0"))
	t.Setenv("GOSUMDB", "from-the-environment")
	drive(mod + "@v1.0.0")
	if c := calls(); len(c) != 1 || c[0].GoSumDB != "from-the-environment" {
		t.Fatalf("%+v", c)
	}
}

// The environment reaches go untouched: sumwait does not read GOPROXY (a bare
// host, a "|" list, an http entry are go's to interpret, not sumwait's).
func TestGOPROXYIsNotInterpretedBySumwait(t *testing.T) {
	for _, p := range []string{"proxy.example.com", "http://corp.internal|https://b", "https://a|https://b", "file:///srv/p,direct", "off", ","} {
		_, calls := rig(t, cfgOK(), verifiedOut(mod+"@v1.0.0"))
		t.Setenv("GOPROXY", p)
		if code, out, errs := drive(mod + "@v1.0.0"); code != 0 {
			t.Fatalf("GOPROXY=%q: code %d out %q err %q", p, code, out, errs)
		}
		if c := calls(); len(c) != 1 || c[0].GoProxy != p {
			t.Fatalf("GOPROXY=%q: go saw %+v", p, c)
		}
	}
}

func TestUserFlagsAreKept(t *testing.T) {
	_, calls := rig(t, config{sumdb: "sum.golang.org", flags: "-mod=mod -x"}, verifiedOut(mod+"@v1.0.0"))
	drive(mod + "@v1.0.0")
	if c := calls(); len(c) != 1 || c[0].GoFlags != "-mod=mod -x -modcacherw" {
		t.Fatalf("%+v", c)
	}
}

func TestIsAbsentOnlyForTheShapesGoEmits(t *testing.T) {
	m := module.Version{Path: "example.com/Mod", Version: "v1.0.0"}
	const pre = "example.com/Mod@v1.0.0: "
	for msg, want := range map[string]bool{
		// the checksum database, direct and through a proxy
		pre + "verifying module: reading https://sum.golang.org/lookup/example.com/!mod@v1.0.0: 404 Not Found":                                  true,
		pre + "verifying module: reading https://p.example/sumdb/sum.golang.org/lookup/example.com/!mod@v1.0.0: 410 Gone":                       true,
		pre + "verifying go.mod: reading https://sum.golang.org/lookup/example.com/!mod@v1.0.0: 404 Not Found\n\tserver response: x":            true,
		pre + "verifying go.mod: example.com/Mod@v1.0.0/go.mod: reading https://sum.golang.org/lookup/example.com/!mod@v1.0.0: 404 Not Found":   true,
		pre + "verifying go.mod: example.com/Other@v1.0.0/go.mod: reading https://sum.golang.org/lookup/example.com/!mod@v1.0.0: 404 Not Found": false,
		// the proxy
		pre + "reading https://proxy.golang.org/example.com/!mod/@v/v1.0.0.info: 404 Not Found":              true,
		pre + "reading http://127.0.0.1:1/example.com/!mod/@v/v1.0.0.zip: 410 Gone\n\tserver response:\n\tx": true,
		pre + "invalid version: unknown revision v1.0.0":                                                     true,
		// not absent: another status, another module, another version, another
		// verb, a message that merely mentions a 404
		pre + "verifying module: reading https://sum.golang.org/lookup/example.com/!mod@v1.0.0: 500 Internal Server Error": false,
		pre + "verifying module: reading https://sum.golang.org/lookup/example.com/!mod@v1.0.0: 403 Forbidden":             false,
		pre + "verifying module: reading https://sum.golang.org/lookup/example.com/other@v1.0.0: 404 Not Found":            false,
		pre + "verifying module: reading https://sum.golang.org/lookup/example.com/!mod@v1.0.1: 404 Not Found":             false,
		pre + "verifying module: checksum mismatch":                                                                        false,
		pre + "verifying something: reading https://sum.golang.org/lookup/example.com/!mod@v1.0.0: 404 Not Found":          false,
		pre + "reading https://proxy.golang.org/example.com/other/@v/v1.0.0.info: 404 Not Found":                           false,
		pre + "reading https://proxy.golang.org/example.com/!mod/@v/v1.0.0.info: 404 Not Found extra":                      false,
		pre + "reading https://proxy.golang.org/example.com/!mod/@v/v1.0.0.info: 500 Internal Server Error":                false,
		pre + "Get https://x: 404 Not Found":                                                             false,
		pre + "reading a b/lookup/example.com/!mod@v1.0.0: 404 Not Found":                                false,
		pre + "invalid version: unknown revision v1.0.1":                                                 false,
		pre + "invalid version: unknown revision v1.0.0 and more":                                        false,
		"example.com/Other@v1.0.0: invalid version: unknown revision v1.0.0":                             false,
		"invalid version: unknown revision v1.0.0":                                                       false,
		"verifying module: reading https://sum.golang.org/lookup/example.com/!mod@v1.0.0: 404 Not Found": false,
		"": false,
	} {
		if got := isAbsent(m, msg); got != want {
			t.Errorf("isAbsent(%q) = %v, want %v", msg, got, want)
		}
	}
}

func TestBackoffDoublesAndCaps(t *testing.T) {
	old := jitter
	jitter = func(d time.Duration) time.Duration { return d }
	defer func() { jitter = old }()
	for n, want := range map[int]time.Duration{1: time.Minute, 2: 2 * time.Minute, 3: 4 * time.Minute, 4: 8 * time.Minute, 5: maxBackoff, 30: maxBackoff} {
		if got := backoff(time.Minute, n); got != want {
			t.Errorf("round %d: %s, want %s", n, got, want)
		}
	}
	if got := backoff(time.Hour, 1); got != time.Hour {
		t.Errorf("an interval over the cap is kept: %s", got)
	}
}

func TestJitterOnlyLengthens(t *testing.T) {
	for i := 0; i < 1000; i++ {
		if d := jitter(time.Minute); d < time.Minute || d > time.Minute+time.Minute/4 {
			t.Fatalf("jitter %s out of [1m, 1m15s]", d)
		}
	}
}

func TestExcerptIsBoundedAndPrintable(t *testing.T) {
	if got := excerpt([]byte("a\nb\t\x00\xffc ")); got != "a b ??c" {
		t.Fatalf("%q", got)
	}
	if got := excerpt(bytes.Repeat([]byte("x"), 5000)); len(got) != excerptLen {
		t.Fatalf("%d", len(got))
	}
}

func TestCappedKeepsTheFirstBytes(t *testing.T) {
	c := &capped{max: 5}
	for _, s := range []string{"ab", "cdef", "gh"} {
		if n, err := c.Write([]byte(s)); n != len(s) || err != nil {
			t.Fatalf("write %q: %d %v", s, n, err)
		}
	}
	if got := c.buf.String(); got != "abcde" {
		t.Fatalf("%q", got)
	}
}

func TestHelpDoesNotRun(t *testing.T) {
	rig(t, config{})
	goEnv = func() (config, error) { t.Fatal("go env read for --help"); return config{}, nil }
	code, out, errs := drive("--help")
	if code != 0 || !strings.Contains(out+errs, "sumwait") {
		t.Fatalf("code %d out %q err %q", code, out, errs)
	}
}

func TestHelpFlagReturnsBeforeAnyWork(t *testing.T) {
	rig(t, config{})
	goEnv = func() (config, error) { t.Fatal("go env read for --help"); return config{}, nil }
	c := RootCmd()
	c.InitDefaultHelpFlag()
	if err := c.Flags().Set("help", "true"); err != nil {
		t.Fatal(err)
	}
	if err := c.RunE(c, nil); err != nil {
		t.Fatalf("RunE with --help: %v", err)
	}
}

func TestUseLineNamesTheRealFlag(t *testing.T) {
	if u := RootCmd().Use; strings.Contains(u, "--timeout") || !strings.Contains(u, "--deadline") {
		t.Fatalf("Use %q must advertise --deadline", u)
	}
}

func TestReadGoEnvAsksGo(t *testing.T) {
	t.Setenv("GOSUMDB", "sum.example")
	t.Setenv("GONOSUMDB", "a.com")
	t.Setenv("GOPRIVATE", "b.com")
	t.Setenv("GOINSECURE", "c.com")
	t.Setenv("GOFLAGS", "-mod=mod")
	cfg, err := readGoEnv()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.goroot == "" {
		t.Fatalf("go env GOROOT not read: %+v", cfg)
	}
	if _, err := os.Stat(filepath.Join(cfg.goroot, "bin", "go"+exeSuffix())); err != nil {
		t.Fatalf("the resolved GOROOT has no go: %v", err)
	}
	if want := (config{sumdb: "sum.example", nosumdb: "a.com,b.com", flags: "-mod=mod", goroot: cfg.goroot, pinned: cfg.pinned}); cfg != want {
		t.Fatalf("%+v", cfg)
	}
	t.Setenv("GONOSUMDB", "")
	cfg, _ = readGoEnv()
	if cfg.nosumdb != "b.com" {
		t.Fatalf("nosumdb %q", cfg.nosumdb)
	}
	t.Setenv("GOPRIVATE", "a.com")
	t.Setenv("GONOSUMDB", "a.com")
	if cfg, _ = readGoEnv(); cfg.nosumdb != "a.com" {
		t.Fatalf("an identical GOPRIVATE is not repeated: %q", cfg.nosumdb)
	}
	t.Setenv("PATH", "")
	if _, err := readGoEnv(); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("no go on PATH: %v", err)
	}
	if _, err := parseGoEnv([]byte("not json")); err == nil || !strings.Contains(err.Error(), "go env") || strings.Contains(err.Error(), "no GOROOT") {
		t.Fatalf("garbage: %v", err)
	}
	if _, err := parseGoEnv([]byte(`{"GOSUMDB":"sum.golang.org"}`)); err == nil || !strings.Contains(err.Error(), "no GOROOT") {
		t.Fatalf("a go env without GOROOT must be refused, not run through the PATH go: %v", err)
	}
	if cfg, err := parseGoEnv([]byte(`{"GOROOT":"/r"}`)); err != nil || cfg.goroot != "/r" {
		t.Fatalf("%+v %v", cfg, err)
	}
}

func TestUsageErrors(t *testing.T) {
	rig(t, config{})
	goEnv = func() (config, error) { t.Fatal("go env read for a usage error"); return config{}, nil }
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{}, "at least one module@version"},
		{[]string{"nover"}, "is not module@version"},
		{[]string{"@v1.0.0"}, "is not module@version"},
		{[]string{"x.com/y@"}, "is not module@version"},
		{[]string{"x.com/y@latest"}, "x.com/y@latest"},
		{[]string{"x.com/y@v1"}, "x.com/y@v1"},
		{[]string{"--interval", "14s", mod + "@v1.0.0"}, "floor"},
		{[]string{"--deadline", "0s", mod + "@v1.0.0"}, "--deadline"},
		{[]string{"--deadline", "25h", mod + "@v1.0.0"}, "--deadline"},
		{[]string{"--server", "http://x.example", mod + "@v1.0.0"}, "--server"},
		{[]string{"--server", "https://", mod + "@v1.0.0"}, "--server"},
		{[]string{"--server", "https://x.example?q=1", mod + "@v1.0.0"}, "--server"},
		{[]string{"--server", "https://x.example#f", mod + "@v1.0.0"}, "--server"},
		{[]string{"--server", "https://x.example/a b", mod + "@v1.0.0"}, "--server"},
	} {
		code, _, errs := drive(c.args...)
		if code != 2 || !strings.Contains(errs, c.want) {
			t.Errorf("%v: code %d err %q, want %q", c.args, code, errs, c.want)
		}
	}
}

func TestParseArgFuzzSeedsAreStable(t *testing.T) {
	m, err := parseArg("a.b/c@v1.2.3")
	if err != nil || m.Path != "a.b/c" || m.Version != "v1.2.3" {
		t.Fatalf("%v %v", m, err)
	}
}

func FuzzParseArg(f *testing.F) {
	for _, s := range []string{"a.b/c@v1.2.3", "x.com/y@latest", "@", "a@b@c", "example.com/Mod@v1.0.0", "é.com/x@v0.0.0-20200101000000-abcdefabcdef", "a.b/c@v1.2.3+incompatible"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		m, err := parseArg(s)
		if err != nil {
			return
		}
		// An accepted pair is one the lookup URL can be built from, and splits
		// back into the argument.
		if m.Path+"@"+m.Version != s {
			t.Fatalf("%q split to %q %q", s, m.Path, m.Version)
		}
		if _, err := module.EscapePath(m.Path); err != nil {
			t.Fatalf("%q accepted but its path cannot be escaped: %v", s, err)
		}
		if _, err := module.EscapeVersion(m.Version); err != nil {
			t.Fatalf("%q accepted but its version cannot be escaped: %v", s, err)
		}
	})
}

// ---- the hard bound (finding 4) and the budgets (finding 3) ----

// realClock undoes rig's fake clock: these tests measure elapsed time.
func realClock(t *testing.T) {
	t.Helper()
	// Real time, but a loop that outlives its bound (a negative or endless
	// delay after the hard end) fails at once instead of spinning to the
	// suite's timeout.
	sleeps := 0
	now = time.Now
	sleep = func(d time.Duration) {
		if sleeps++; d < 0 || sleeps > 100 {
			t.Fatalf("sumwait slept past every bound: %d sleeps, last %s", sleeps, d)
		}
		time.Sleep(d)
	}
	jitter = func(d time.Duration) time.Duration { return d }
}

func hardBound(timeout time.Duration) time.Duration { return timeout + killMargin + waitDelay }

// A go call that never returns is killed at --deadline + killMargin, and the
// run ends by --deadline + killMargin + waitDelay (it used to be 67 s for a
// 16 s deadline: the last round plus proxyNote's background requests).
func TestHungGoIsKilledAtTheHardBound(t *testing.T) {
	rig(t, cfgOK(), step{SleepMS: 60000, Stdout: dlJSON(mod+"@v1.0.0", map[string]string{"Sum": "h1:a=", "GoModSum": "h1:b="})})
	realClock(t)
	killMargin = time.Second
	timeout := 2 * time.Second
	start := time.Now()
	code, out, _ := drive0(t, timeout, time.Second, mod+"@v1.0.0")
	el := time.Since(start)
	if el > hardBound(timeout)+500*time.Millisecond || el < timeout {
		t.Fatalf("deadline %s, ran %s (bound %s)", timeout, el, hardBound(timeout))
	}
	if code != 2 || !strings.Contains(out, "UNREAD") || !strings.Contains(out, "killed at the run's hard end") {
		t.Fatalf("a killed call is unread, not a pass: code %d out %q", code, out)
	}
}

// go printing no JSON: its stderr is quoted, so the reader sees why.
func TestNoResultQuotesStderr(t *testing.T) {
	rig(t, cfgOK(), step{Stderr: "go: cannot find main module", Exit: 1})
	code, out, _ := drive("--deadline", "15s", mod+"@v1.0.0")
	if code != 2 || !strings.Contains(out, "go printed no result") || !strings.Contains(out, "cannot find main module") {
		t.Fatalf("code %d out %q", code, out)
	}
}

// The throwaway module's own file-system failures are unread, with the cause.
func TestRunnerFileSystemFailures(t *testing.T) {
	m := module.Version{Path: mod, Version: "v1.0.0"}
	// go.mod cannot be written: the run directory is gone.
	r := &runner{dir: filepath.Join(t.TempDir(), "gone")}
	if a, d, _ := r.check(context.Background(), m); a != unread || !strings.Contains(d, "go.mod") {
		t.Fatalf("%v %q", a, d)
	}
	// The cache directory cannot be made: the run directory is read-only (go.mod
	// already in it, so that write succeeds).
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o700)
	if f, err := os.CreateTemp(dir, "probe"); err == nil {
		f.Close()
		t.Skip("directory permissions are not enforced here (root?)")
	}
	r = &runner{dir: dir}
	if a, d, _ := r.check(context.Background(), m); a != unread || !strings.Contains(d, "modcache-") {
		t.Fatalf("%v %q", a, d)
	}
	// newRunner: the cache base is a file (MkdirAll), then read-only (MkdirTemp).
	rig(t, cfgOK())
	base := t.TempDir()
	if err := os.WriteFile(filepath.Join(base, "sumwait"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cacheDir = func() (string, error) { return base, nil }
	if _, err := newRunner(cfgOK(), ""); err == nil || !strings.Contains(err.Error(), "sumwait") || strings.Contains(err.Error(), "run-") {
		t.Fatalf("a file in the way: %v", err)
	}
	ro := t.TempDir()
	if err := os.Mkdir(filepath.Join(ro, "sumwait"), 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(filepath.Join(ro, "sumwait"), 0o700)
	cacheDir = func() (string, error) { return ro, nil }
	if _, err := newRunner(cfgOK(), ""); err == nil || !strings.Contains(err.Error(), "run-") {
		t.Fatalf("a read-only base: %v", err)
	}
}

// drive0 calls wait directly, so that a test can use a deadline under the
// flags' 15 s interval floor.
func drive0(t *testing.T, timeout, interval time.Duration, args ...string) (int, string, string) {
	t.Helper()
	var mods []module.Version
	for _, a := range args {
		m, err := parseArg(a)
		if err != nil {
			t.Fatal(err)
		}
		mods = append(mods, m)
	}
	c := RootCmd()
	var o, e bytes.Buffer
	c.SetOut(&o)
	c.SetErr(&e)
	err := wait(c, mods, timeout, interval, "")
	code := 0
	switch {
	case err == nil:
	case strings.Contains(err.Error(), "deadline passed"):
		code = 1
	default:
		code = 2
	}
	return code, o.String(), err2s(err)
}

func err2s(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// With the real constants and the documented flags: --deadline 16s ends by
// 16s + killMargin + waitDelay, not 67 s. About 26 s of real time.
func TestHardBoundWithTheRealConstants(t *testing.T) {
	if testing.Short() {
		t.Skip("real clock, ~26 s")
	}
	rig(t, cfgOK(), step{SleepMS: 120000})
	realClock(t)
	start := time.Now()
	code, out, _ := drive("--deadline", "16s", "--interval", "15s", mod+"@v1.0.0")
	el := time.Since(start)
	t.Logf("--deadline 16s ran %s (margin %s, bound %s)", el.Round(10*time.Millisecond), (el - 16*time.Second).Round(10*time.Millisecond), hardBound(16*time.Second))
	if el > hardBound(16*time.Second)+time.Second {
		t.Fatalf("--deadline 16s ran %s, bound %s; code %d out %q", el, hardBound(16*time.Second), code, out)
	}
	if code != 2 {
		t.Fatalf("code %d out %q", code, out)
	}
}

// A slow 404 (the database fetching from the origin) in the last round, and
// the next module's slow 404 after it, each get a budget of their own: both
// answers arrive before the hard end and are ABSENT (exit 1), not UNREAD. The
// two together outlast --deadline, so a budget shared by the round would cut
// the second.
func TestSlowAbsentAnswersInTheLastRoundAreNotCut(t *testing.T) {
	a, b := "example.com/a@v1.0.0", "example.com/b@v1.0.0"
	slowA := errOut(a, a+": verifying module: reading https://sum.golang.org/lookup/example.com/a@v1.0.0: 404 Not Found")
	slowA.SleepMS = 1500
	slowB := errOut(b, b+": verifying module: reading https://sum.golang.org/lookup/example.com/b@v1.0.0: 404 Not Found")
	slowB.SleepMS = 1500
	// The fake replays steps in call order: A then B, both slow.
	rig(t, cfgOK(), slowA, slowB)
	realClock(t)
	killMargin = 4 * time.Second
	goTimeout = 2 * time.Second
	timeout := 2 * time.Second
	code, out, errs := drive0(t, timeout, time.Second, a, b)
	if code != 1 || strings.Contains(out, "UNREAD") || !strings.Contains(out, a+" still absent") || !strings.Contains(out, b+" still absent") {
		t.Fatalf("code %d out %q err %q", code, out, errs)
	}
}

// A call longer than goTimeout is cut and unread; a shorter one is not.
func TestOneCallIsBoundedByGoTimeout(t *testing.T) {
	rig(t, cfgOK(), step{SleepMS: 30000})
	realClock(t)
	goTimeout = 300 * time.Millisecond
	killMargin = 5 * time.Second
	start := time.Now()
	code, out, _ := drive0(t, time.Second, time.Second, mod+"@v1.0.0")
	if code != 2 || !strings.Contains(out, "cut after") || time.Since(start) > hardBound(time.Second) {
		t.Fatalf("code %d out %q after %s", code, out, time.Since(start))
	}
}

// exec's own errors are surfaced, not swallowed: a go that cannot start for
// another reason than "not found" is retried and reported unread.
func TestUnrunnableGoIsUnreadAndRetried(t *testing.T) {
	rig(t, cfgOK())
	dir := t.TempDir()
	goCmd = dir // a directory: permission denied, not "not found"
	if _, err := exec.LookPath(dir); err == nil {
		t.Skip("a directory is runnable here")
	}
	code, out, _ := drive("--deadline", "15s", mod+"@v1.0.0")
	if code != 2 || !strings.Contains(out, "UNREAD") {
		t.Fatalf("code %d out %q", code, out)
	}
}
