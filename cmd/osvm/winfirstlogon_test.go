package main

import (
	"regexp"
	"strings"
	"testing"
)

// The launcher is batch text that no lane here can execute; these tests pin
// what a silent guest (runs 50608423628 and 51979237833) taught.

func launcherLines(t *testing.T) []string {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(string(firstLogonLauncherFile()), "\r\n"), "\r\n")
	if len(lines) < 20 {
		t.Fatalf("only %d launcher lines: the test reads nothing", len(lines))
	}
	return lines
}

func TestLauncherIsASCIIWithCRLF(t *testing.T) {
	for i, l := range launcherLines(t) {
		if strings.ContainsAny(l, "\r\n") {
			t.Errorf("line %d has a bare CR or LF", i+1)
		}
		for _, r := range l {
			if r > 126 {
				t.Errorf("line %d has the non-ASCII character %q", i+1, r)
			}
		}
	}
}

// Every console line puts the redirection first ("echo x 1>\\.\COM1" would
// read the 1 as a handle, and a trailing space would join the message), and
// none may look like the provisioning script's own start line.
func TestLauncherConsoleLines(t *testing.T) {
	n := 0
	for i, l := range launcherLines(t) {
		if strings.HasPrefix(l, "rem ") || !strings.Contains(l, "OSVM:") {
			continue
		}
		n++
		if !strings.Contains(l, `>\\.\COM1 echo OSVM: `) || strings.Count(l, "COM1") != 1 {
			t.Errorf("line %d does not redirect to COM1 before echo: %s", i+1, l)
		}
		if strings.Contains(l, provisionLine) {
			t.Errorf("line %d reads as the provisioning script's start: %s", i+1, l)
		}
	}
	if n < 7 {
		t.Fatalf("only %d console lines found", n)
	}
}

func TestLauncherStepsInOrder(t *testing.T) {
	ordered(t, "launcher", firstLogonLauncher,
		`if "%~1"=="watch" goto watch`,
		"OSVM: firstlogon launcher found",
		"powercfg /change standby-timeout-ac 0",
		"powercfg /change monitor-timeout-ac 0",
		`copy /y "%~dp0`+provisionName+`" C:\`+provisionName,
		"if errorlevel 1 goto nocopy",
		`copy /y "%~dp0`+firstLogonName+`" C:\`+firstLogonName,
		"if errorlevel 1 goto nocopy",
		"OSVM: firstlogon scripts copied",
		`cmd.exe /c "%~f0" watch`,
		`-File C:\`+firstLogonName,
		"set rc=%errorlevel%",
		`if exist C:\`+firstLogonName+" goto nostart",
	)
}

// A goto or call to a label that is not there ends the batch file silently.
func TestLauncherLabelsExist(t *testing.T) {
	refs := regexp.MustCompile(`(?:goto |call :)(\w+)`).FindAllStringSubmatch(firstLogonLauncher, -1)
	if len(refs) < 5 {
		t.Fatalf("only %d label references found", len(refs))
	}
	for _, r := range refs {
		if !strings.Contains(firstLogonLauncher, "\n:"+r[1]+"\n") {
			t.Errorf("no label :%s", r[1])
		}
	}
}

// Each certain failure says FAILED, which ends the build.
func TestLauncherReportsEveryFailure(t *testing.T) {
	for _, want := range []string{
		"FAILED: the first-logon scripts could not be copied",
		"FAILED: PowerShell ended with code %rc% without running",
	} {
		if !strings.Contains(firstLogonLauncher, want) {
			t.Errorf("the launcher lacks %q", want)
		}
	}
	if !strings.Contains(firstLogonScript, "FAILED: the wrapper could not delete") {
		t.Error("the wrapper does not say that it could not delete its copy")
	}
}

// Slow is not failed: a healthy guest under --no-kvm may need longer than the
// watcher waits, so the watcher reports and leaves the verdict to the host. It
// checks before each line that the wrapper, the next COM1 writer, is not up.
func TestWatcherNeverFailsTheBuild(t *testing.T) {
	_, watcher, ok := strings.Cut(firstLogonLauncher, "\n:watch\n")
	if !ok {
		t.Fatal("no watcher in the launcher")
	}
	n := 0
	for _, l := range strings.Split(watcher, "\n") {
		if !strings.Contains(l, "OSVM:") {
			continue
		}
		n++
		if strings.Contains(l, "FAILED") {
			t.Errorf("the watcher fails the build: %s", l)
		}
		if !strings.HasPrefix(strings.TrimSpace(l), `if exist C:\`+firstLogonName+" (") {
			t.Errorf("the watcher writes without checking the wrapper: %s", l)
		}
	}
	if n != 3 {
		t.Fatalf("%d watcher console lines, want 3", n)
	}
	if !strings.Contains(watcher, processLine) {
		t.Errorf("the process list lines do not start with %q", processLine)
	}
}

// Window titles are guest text: they must not pass or fail a build.
func TestProcessLinesCarryNoVerdict(t *testing.T) {
	var w strings.Builder
	in := processLine + "3 min: a.exe FAILED: x\n" + processLine + "3 min: b.exe " + buildMarker + "\n"
	m, f := consoleProgress(in, map[string]bool{}, &w)
	if m || f != "" {
		t.Fatalf("marker=%v failure=%q", m, f)
	}
	if strings.Count(w.String(), "guest: process at 3 min") != 2 {
		t.Fatalf("the process lines are not printed: %q", w.String())
	}
}

// The launcher reads the missing file as "the wrapper has started", so the
// deletion must be the wrapper's first statement.
func TestWrapperDeletesItselfFirst(t *testing.T) {
	for _, l := range strings.Split(firstLogonScript, "\n") {
		if strings.HasPrefix(l, "#") || strings.TrimSpace(l) == "" {
			continue
		}
		if l != "Remove-Item -Force $PSCommandPath" {
			t.Fatalf("the wrapper's first statement is %q", l)
		}
		return
	}
	t.Fatal("the wrapper has no statement")
}

func TestLauncherFileKeepsExistingCRLF(t *testing.T) {
	old := firstLogonLauncher
	defer func() { firstLogonLauncher = old }()
	firstLogonLauncher = "a\r\nb\n"
	if got := string(firstLogonLauncherFile()); got != "a\r\nb\r\n" {
		t.Fatalf("got %q", got)
	}
}
