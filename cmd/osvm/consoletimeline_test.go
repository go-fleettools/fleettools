package main

import (
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestSanitizeConsoleLine(t *testing.T) {
	for name, c := range map[string]struct{ in, want string }{
		"plain":      {"OSVM: specialize begin", "OSVM: specialize begin"},
		"escape":     {"\x1b[2JOSVM: x", "[2JOSVM: x"},
		"cr and nul": {"a\r\x00b\r", "ab"},
		"c1":         {"a\u009bb", "ab"},
		"tab":        {"a\tb", "a b"},
		"blank":      {" \t\r", ""},
		"bad utf8":   {"a\xffb", "ab"},
	} {
		if got := sanitizeConsoleLine(c.in); got != c.want {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
	}
	long := sanitizeConsoleLine(strings.Repeat("é", 5000))
	if utf8.RuneCountInString(long) != consoleLineRunes {
		t.Errorf("long line kept %d runes, want %d", utf8.RuneCountInString(long), consoleLineRunes)
	}
}

func TestNewLines(t *testing.T) {
	for name, c := range map[string]struct{ prev, cur, want []string }{
		"first":        {nil, []string{"a", "b"}, []string{"a", "b"}},
		"unchanged":    {[]string{"a", "b"}, []string{"a", "b"}, nil},
		"appended":     {[]string{"a", "b"}, []string{"a", "b", "c"}, []string{"c"}},
		"window slid":  {[]string{"a", "b", "c"}, []string{"b", "c", "d", "e"}, []string{"d", "e"}},
		"slid past":    {[]string{"a", "b"}, []string{"x", "y"}, []string{"x", "y"}},
		"repeat lines": {[]string{"x", "x"}, []string{"x", "x", "x"}, []string{"x"}},
		"empty cur":    {[]string{"a"}, nil, nil},
	} {
		if got := newLines(c.prev, c.cur); !reflect.DeepEqual(got, c.want) && (len(got) != 0 || len(c.want) != 0) {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
	}
}

func TestStamp(t *testing.T) {
	for d, want := range map[time.Duration]string{0: "t+00:00", 61 * time.Second: "t+01:01", 125 * time.Minute: "t+125:00", -time.Second: "t+00:00"} {
		if got := stamp(d); got != want {
			t.Errorf("stamp(%s) = %s, want %s", d, got, want)
		}
	}
}

func TestConsoleTimelinePrintsStampedLinesUntilMatch(t *testing.T) {
	f := newFake(t)
	f.console = "boot\r\n\x1b[2Jcolor\nOSVM: specialize begin\nOSVM: runner-ready\nafter\n"
	out, err := run(cloudArg, "console-timeline", "--server=vm", "--until=runner-ready", "--interval=1ms")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"[status ACTIVE]", "  boot\n", "  [2Jcolor\n", "OSVM: specialize begin", "OSVM: runner-ready"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "after") {
		t.Errorf("output goes past the --until match:\n%s", out)
	}
	if strings.Contains(out, "\x1b") {
		t.Errorf("output keeps an escape character: %q", out)
	}
	if !strings.Contains(out, "t+00:00  boot") {
		t.Errorf("lines are not stamped:\n%s", out)
	}
}

func TestConsoleTimelineByID(t *testing.T) {
	f := newFake(t)
	f.console = "one\ntwo\n"
	if _, err := run(cloudArg, "console-timeline", "--server=s1", "--until=two", "--interval=1ms"); err != nil {
		t.Fatal(err)
	}
}

func TestConsoleTimelineTimeout(t *testing.T) {
	f := newFake(t)
	f.console = "only\n"
	if _, err := run(cloudArg, "console-timeline", "--server=vm", "--timeout=30ms", "--interval=5ms"); err != nil {
		t.Errorf("a timeout without --until is the normal end: %v", err)
	}
	if _, err := run(cloudArg, "console-timeline", "--server=vm", "--until=never", "--timeout=30ms", "--interval=5ms"); err == nil || !strings.Contains(err.Error(), "before a line matched") {
		t.Errorf("timeout with --until: err = %v", err)
	}
}

func TestConsoleTimelineRefusals(t *testing.T) {
	f := newFake(t)
	f.console = "x\n"
	for name, c := range map[string]struct {
		args []string
		want string
	}{
		"no cloud":     {[]string{"console-timeline", "--server=vm"}, "--cloud is required"},
		"no server":    {[]string{cloudArg, "console-timeline"}, "--server is required"},
		"bad regex":    {[]string{cloudArg, "console-timeline", "--server=vm", "--until=("}, "--until"},
		"zero timeout": {[]string{cloudArg, "console-timeline", "--server=vm", "--timeout=0s"}, "must be positive"},
		"zero poll":    {[]string{cloudArg, "console-timeline", "--server=vm", "--interval=0s"}, "must be positive"},
		"unknown":      {[]string{cloudArg, "console-timeline", "--server=nope"}, "want exactly one, got 0"},
	} {
		if _, err := run(c.args...); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", name, err, c.want)
		}
	}
}

func FuzzSanitizeConsoleLine(f *testing.F) {
	f.Add("\x1b[31mred\x1b[0m")
	f.Add("a\xffb")
	f.Fuzz(func(t *testing.T, s string) {
		got := sanitizeConsoleLine(s)
		if utf8.RuneCountInString(got) > consoleLineRunes {
			t.Fatalf("line of %d runes", utf8.RuneCountInString(got))
		}
		for _, r := range got {
			if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
				t.Fatalf("control character %U survived in %q", r, got)
			}
		}
	})
}
