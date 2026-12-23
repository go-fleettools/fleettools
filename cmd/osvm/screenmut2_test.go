package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Tests that pin the error paths of screen-timeline (see screenmut_test.go).

// failCreate makes the n-th frame file creation fail (1-based).
func failCreate(t *testing.T, n int) {
	t.Helper()
	orig := screenCreate
	calls := 0
	screenCreate = func(p string) (io.WriteCloser, error) {
		calls++
		if calls == n {
			return nil, errInj
		}
		return orig(p)
	}
	t.Cleanup(func() { screenCreate = orig })
}

func tl(args ...string) (string, error) {
	return run(append([]string{cloudArg, "server", "screen", "capture", "--server=vm"}, args...)...)
}

func holdOpen(t *testing.T, s *fakeWSServer, w, h int) {
	t.Helper()
	rfbHello(t, s, []byte{1}, w, h)
	s.sendStream(update(rawRect(0, 0, w, h, 1, 2, 3)))
	time.Sleep(3 * time.Second)
}

func TestScreenOutDirAbsFailureIsReturned(t *testing.T) {
	orig := screenAbs
	t.Cleanup(func() { screenAbs = orig })
	screenAbs = func(string) (string, error) { return "", errInj }
	if _, err := checkScreenOutDir("x"); !errors.Is(err, errInj) {
		t.Errorf("err = %v", err)
	}
}

func TestScreenTimelineChecksTheOutDirBeforeConnecting(t *testing.T) {
	t.Setenv("OS_CLIENT_CONFIG_FILE", filepath.Join(t.TempDir(), "missing.yaml"))
	curT = t
	bad := filepath.Join(t.TempDir(), "repo", ".git", "frames")
	if _, err := tl("--out=" + bad); err == nil || !strings.Contains(err.Error(), ".git directory") {
		t.Errorf("a .git --out: err = %v", err)
	}
	if out, err := tl("--out=" + t.TempDir()); err == nil {
		t.Errorf("a missing cloud configuration was ignored:\n%s", out)
	}
}

func TestScreenTimelineServerLookupFailureIsReturned(t *testing.T) {
	fc := newFakeConsole(t)
	fc.fail["GET /compute/v2.1/servers/detail"] = 0
	_, err := tl("--out=" + t.TempDir())
	if err == nil || strings.Contains(err.Error(), "want exactly one") {
		t.Errorf("err = %v, want the listing's own failure", err)
	}
}

func TestScreenTimelineConsoleURLWithoutTokenIsFatal(t *testing.T) {
	for name, u := range map[string]string{"no token": "/vnc_auto.html", "bad scheme": "ftp://x/y?token=a"} {
		fc := newFakeConsole(t)
		if !strings.Contains(u, "://") {
			u = fc.srv.URL + u
		}
		fc.consoleURL = u
		fc.script = func(*testing.T, int, *fakeWSServer) { t.Error("connected") }
		_, err := tl("--out="+t.TempDir(), "--timeout=5s")
		var fatal *errRFBFatal
		if !errors.As(err, &fatal) {
			t.Errorf("%s: err = %v, want a fatal refusal", name, err)
		}
		if name == "no token" && (err == nil || !strings.Contains(err.Error(), "no token")) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestFrameWriterNeverOverwritesAndBoundsItsRetries(t *testing.T) {
	start := time.Now()
	orig := screenNow
	t.Cleanup(func() { screenNow = orig })
	screenNow = func() time.Time { return start }
	fb := &framebuffer{}
	fb.resize(4, 4)
	fb.updates = 1

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "t+0000.png"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	fw := &frameWriter{dir: dir, start: start, out: &out}
	if err := fw.save(fb); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "t+0000.png")); string(b) != "old" {
		t.Error("an existing frame was overwritten")
	}
	if _, err := os.Stat(filepath.Join(dir, "t+0000-2.png")); err != nil || !strings.Contains(out.String(), "t+0000-2.png") {
		t.Errorf("no -2 frame: %v\n%s", err, out.String())
	}

	// a directory that is not there: the error ends the loop at once
	done := make(chan error, 1)
	go func() {
		fw := &frameWriter{dir: filepath.Join(dir, "absent"), start: start, out: io.Discard}
		done <- fw.save(fb)
	}()
	select {
	case err := <-done:
		if err == nil || errors.Is(err, os.ErrExist) {
			t.Errorf("missing directory: err = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("save kept retrying on an error that is not 'exists'")
	}

	// 1001 names taken: give up with the exists error
	dir = t.TempDir()
	for i := 1; i <= 1001; i++ {
		name := "t+0000.png"
		if i > 1 {
			name = fmt.Sprintf("t+0000-%d.png", i)
		}
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	fw = &frameWriter{dir: dir, start: start, out: io.Discard}
	if err := fw.save(fb); !errors.Is(err, os.ErrExist) {
		t.Errorf("err = %v, want the exists error after 1000 tries", err)
	}
}

type badFile struct{ failWrite, failClose bool }

func (b badFile) Write(p []byte) (int, error) {
	if b.failWrite {
		return 0, errInj
	}
	return len(p), nil
}

func (b badFile) Close() error {
	if b.failClose {
		return errInj
	}
	return nil
}

func TestFrameWriterWriteAndCloseFailuresAreReturned(t *testing.T) {
	orig := screenCreate
	t.Cleanup(func() { screenCreate = orig })
	fb := &framebuffer{}
	fb.resize(4, 4)
	fb.updates = 1
	for name, bf := range map[string]badFile{"write": {failWrite: true}, "close": {failClose: true}} {
		screenCreate = func(string) (io.WriteCloser, error) { return bf, nil }
		var out bytes.Buffer
		fw := &frameWriter{dir: t.TempDir(), start: time.Now(), out: &out}
		if err := fw.save(fb); !errors.Is(err, errInj) {
			t.Errorf("%s: err = %v", name, err)
		}
		if out.Len() != 0 || fw.savedCount != 0 {
			t.Errorf("%s: a failed frame was reported: %q", name, out.String())
		}
	}
}

func TestScreenTimelineWithoutADefaultOutDir(t *testing.T) {
	fc := newFakeConsole(t)
	fc.script = func(*testing.T, int, *fakeWSServer) { t.Error("connected") }
	t.Chdir(t.TempDir())
	t.Setenv("HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	if _, err := tl("--timeout=2s"); err == nil || !strings.Contains(err.Error(), "no default --out") {
		t.Errorf("err = %v", err)
	}
}

func TestScreenTimelineDefaultOutDirUnderGitIsRefused(t *testing.T) {
	fc := newFakeConsole(t)
	fc.script = func(*testing.T, int, *fakeWSServer) { t.Error("connected") }
	home := filepath.Join(t.TempDir(), ".git", "home")
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "cfg"))
	if _, err := tl("--timeout=2s"); err == nil || !strings.Contains(err.Error(), ".git directory") {
		t.Errorf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, "cfg")); err == nil {
		t.Error("frames directory was created under .git")
	}
}

func TestScreenTimelineOutDirThatCannotBeCreated(t *testing.T) {
	fc := newFakeConsole(t)
	fc.script = func(*testing.T, int, *fakeWSServer) { t.Error("connected") }
	f := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(f, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := tl("--out="+filepath.Join(f, "sub"), "--timeout=2s"); err == nil {
		t.Error("an uncreatable --out was accepted")
	}
	if fc.conns.Load() != 0 {
		t.Error("connected despite the error")
	}
}

func TestScreenTimelineTimeoutWhileAskingForTheConsoleIsNotAnError(t *testing.T) {
	fc := newFakeConsole(t)
	fc.postDelay = 400 * time.Millisecond
	fc.script = func(*testing.T, int, *fakeWSServer) {}
	if out, err := tl("--out="+t.TempDir(), "--timeout=100ms"); err != nil {
		t.Errorf("err = %v\n%s", err, out)
	}
}

func TestScreenTimelineFrameWriteFailuresAreReturned(t *testing.T) {
	t.Run("first frame", func(t *testing.T) {
		fc := newFakeConsole(t)
		fc.script = func(t *testing.T, n int, s *fakeWSServer) { holdOpen(t, s, 8, 8) }
		failCreate(t, 1)
		if _, err := tl("--out="+t.TempDir(), "--interval=10s", "--timeout=2s"); !errors.Is(err, errInj) {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("on a tick", func(t *testing.T) {
		fc := newFakeConsole(t)
		fc.script = func(t *testing.T, n int, s *fakeWSServer) {
			rfbHello(t, s, []byte{1}, 8, 8)
			s.sendStream(update(rawRect(0, 0, 8, 8, 255, 0, 0)))
			time.Sleep(150 * time.Millisecond)
			s.sendStream(update(rawRect(0, 0, 8, 8, 0, 0, 255)))
			time.Sleep(2 * time.Second)
		}
		failCreate(t, 2)
		if _, err := tl("--out="+t.TempDir(), "--interval=20ms", "--timeout=3s"); !errors.Is(err, errInj) {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("on a dropped connection", func(t *testing.T) {
		fc := newFakeConsole(t)
		fc.script = func(t *testing.T, n int, s *fakeWSServer) {
			rfbHello(t, s, []byte{1}, 8, 8)
			s.sendStream(update(rawRect(0, 0, 8, 8, 255, 0, 0)))
			time.Sleep(100 * time.Millisecond)
			s.sendStream(update(rawRect(0, 0, 8, 8, 0, 0, 255)))
			time.Sleep(50 * time.Millisecond)
		}
		failCreate(t, 2)
		if _, err := tl("--out="+t.TempDir(), "--interval=10s", "--timeout=2s"); !errors.Is(err, errInj) {
			t.Errorf("err = %v", err)
		}
	})
}

func TestScreenTimelineUnknownServerMessageEndsTheRun(t *testing.T) {
	fc := newFakeConsole(t)
	fc.script = func(t *testing.T, n int, s *fakeWSServer) {
		rfbHello(t, s, []byte{1}, 8, 8)
		s.sendStream([]byte{200})
		time.Sleep(2 * time.Second)
	}
	start := time.Now()
	_, err := tl("--out="+t.TempDir(), "--interval=10s", "--timeout=10s")
	if err == nil || !strings.Contains(err.Error(), "unknown server message") || time.Since(start) > 5*time.Second {
		t.Errorf("err = %v after %v", err, time.Since(start))
	}
}

func TestScreenTimelineStatusErrorEndsTheRunWithAnError(t *testing.T) {
	fc := newFakeConsole(t)
	fc.status.Store("ERROR")
	fc.script = func(t *testing.T, n int, s *fakeWSServer) { holdOpen(t, s, 8, 8) }
	_, err := tl("--out="+t.TempDir(), "--interval=20ms", "--timeout=2s")
	if err == nil || !strings.Contains(err.Error(), "status ERROR") {
		t.Errorf("err = %v", err)
	}
}

func TestScreenTimelineShutoffEndsTheRunAtOnce(t *testing.T) {
	fc := newFakeConsole(t)
	fc.status.Store("SHUTOFF")
	fc.script = func(t *testing.T, n int, s *fakeWSServer) { holdOpen(t, s, 8, 8) }
	start := time.Now()
	if out, err := tl("--out="+t.TempDir(), "--interval=20ms", "--timeout=20s"); err != nil || time.Since(start) > 3*time.Second {
		t.Errorf("err = %v after %v\n%s", err, time.Since(start), out)
	}
}

func TestScreenTimelineStatusIsFollowedAfterADrop(t *testing.T) {
	drop := func(t *testing.T, n int, s *fakeWSServer) {
		rfbHello(t, s, []byte{1}, 8, 8)
		s.sendStream(update(rawRect(0, 0, 8, 8, 1, 2, 3)))
	}
	t.Run("shutoff", func(t *testing.T) {
		fc := newFakeConsole(t)
		fc.status.Store("SHUTOFF")
		fc.script = drop
		start := time.Now()
		out, err := tl("--out="+t.TempDir(), "--interval=300ms", "--timeout=20s")
		if err != nil || time.Since(start) > 4*time.Second || !strings.Contains(out, "[status SHUTOFF]") {
			t.Errorf("err = %v after %v\n%s", err, time.Since(start), out)
		}
	})
	t.Run("error", func(t *testing.T) {
		fc := newFakeConsole(t)
		fc.status.Store("ERROR")
		fc.script = drop
		_, err := tl("--out="+t.TempDir(), "--interval=200ms", "--timeout=5s")
		if err == nil || !strings.Contains(err.Error(), "status ERROR") {
			t.Errorf("err = %v", err)
		}
	})
}

func TestScreenTimelineTimeoutDuringAStatusReadDoesNotReconnect(t *testing.T) {
	for i := 0; i < 12; i++ {
		fc := newFakeConsole(t)
		fc.getDelay = 150 * time.Millisecond
		fc.script = func(t *testing.T, n int, s *fakeWSServer) {
			rfbHello(t, s, []byte{1}, 8, 8)
			time.Sleep(60 * time.Millisecond)
		}
		out, err := tl("--out="+t.TempDir(), "--interval=20ms", "--timeout=100ms")
		if err != nil || strings.Contains(out, "[reconnect]") {
			t.Fatalf("round %d: err = %v\n%s", i, err, out)
		}
	}
}

func TestScreenTimelineReconnectToANonRFBPeerIsFatal(t *testing.T) {
	fc := newFakeConsole(t)
	fc.script = func(t *testing.T, n int, s *fakeWSServer) {
		if n == 1 {
			rfbHello(t, s, []byte{1}, 8, 8)
			return
		}
		s.sendStream([]byte("HTTP/1.1 400 Bad Request\r\n\r\n"))
		time.Sleep(time.Second)
	}
	_, err := tl("--out="+t.TempDir(), "--interval=50ms", "--timeout=5s")
	if err == nil || !strings.Contains(err.Error(), "not an RFB server") {
		t.Errorf("err = %v", err)
	}
}
