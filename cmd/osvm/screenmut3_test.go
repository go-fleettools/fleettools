package main

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Tests that turn a crash into an assertion: a guard removed from these paths
// made the suite fail by a panic, not by a failed check.

// catching runs fn and reports a panic as a test failure.
func catching(t *testing.T, name string, fn func()) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("%s: the guard is missing, the code crashed on %v", name, r)
		}
	}()
	fn()
}

// dialCatch is dialWS, reporting a panic as a failure.
func dialCatch(t *testing.T, ctx context.Context, u *url.URL, origin string) (w *wsConn, err error) {
	t.Helper()
	catching(t, "dialWS", func() { w, err = dialWS(ctx, u, origin) })
	return w, err
}

func TestFramebufferSnapshotWithoutUpdateIsNil(t *testing.T) {
	fb := &framebuffer{}
	fb.resize(2, 2)
	catching(t, "snapshot", func() {
		if pix, _, _ := fb.snapshot(); pix != nil {
			t.Errorf("a screen no update has drawn on was snapshotted")
		}
	})
}

func TestFramebufferSnapshotWithoutScreenIsNil(t *testing.T) {
	fb := &framebuffer{updates: 1}
	catching(t, "snapshot", func() {
		if pix, _, _ := fb.snapshot(); pix != nil {
			t.Errorf("a missing screen was snapshotted")
		}
	})
}

func TestRFBRawRectangleOnAMissingScreenIsAnErrorNotACrash(t *testing.T) {
	f := newFaultRW(update(rawRect(0, 0, 4, 4, 1, 2, 3)))
	fb := &framebuffer{}
	fb.resize(16, 16)
	f.onRead = func(n int) {
		if n == 6 {
			fb.mu.Lock()
			fb.img = nil
			fb.mu.Unlock()
		}
	}
	s := &rfbSession{rw: f, fb: fb}
	catching(t, "readRaw", func() {
		if _, err := s.readMessage(); err == nil || !strings.Contains(err.Error(), "screen changed under a rectangle") {
			t.Errorf("err = %v", err)
		}
	})
}

func TestRFBCopyRectOutsideTheScreenIsRefused(t *testing.T) {
	cases := map[string][6]int{
		"destination": {6, 6, 4, 4, 0, 0},
		"source":      {0, 0, 4, 4, 6, 6},
	}
	for name, a := range cases {
		fb := &framebuffer{}
		fb.resize(8, 8)
		s := &rfbSession{fb: fb}
		catching(t, name, func() {
			err := s.copyRect(a[0], a[1], a[2], a[3], a[4], a[5])
			if err == nil || !strings.Contains(err.Error(), "outside the screen") {
				t.Errorf("%s: err = %v", name, err)
			}
		})
	}
	fb := &framebuffer{}
	fb.resize(8, 8)
	s := &rfbSession{fb: fb}
	catching(t, "inside", func() {
		if err := s.copyRect(0, 0, 4, 4, 2, 2); err != nil {
			t.Errorf("a CopyRect inside the screen: %v", err)
		}
	})
}

func TestParseConsoleURLRefusals(t *testing.T) {
	for name, raw := range map[string]string{
		"unparsable": "%zz",
		"no host":    "/vnc?token=a",
	} {
		catching(t, name, func() {
			if _, _, err := parseConsoleURL(raw); err == nil {
				t.Errorf("%s: %q was accepted", name, raw)
			}
		})
	}
}

func TestOpenScreenDialFailureIsReturned(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	fc := newFakeConsole(t)
	fc.consoleURL = "http://" + addr + "/vnc_auto.html?token=SECRETTOKEN"
	c, err := connect(context.Background(), "test")
	if err != nil {
		t.Fatal(err)
	}
	catching(t, "openScreen", func() {
		sc, err := openScreen(context.Background(), c, "s1", &framebuffer{})
		if err == nil || sc != nil {
			t.Errorf("sc = %v, err = %v", sc, err)
		}
		if err != nil && strings.Contains(err.Error(), "SECRETTOKEN") {
			t.Errorf("the token leaked: %v", err)
		}
	})
}

func TestDialWSOverTLSVerifiesTheCertificate(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no", 403)
	}))
	t.Cleanup(srv.Close)
	u, err := url.Parse(strings.Replace(srv.URL, "https://", "wss://", 1) + "/?token=SECRETTOKEN")
	if err != nil {
		t.Fatal(err)
	}
	_, err = dialCatch(t, context.Background(), u, "")
	if err == nil || !strings.Contains(err.Error(), "connect to the console proxy") || strings.Contains(err.Error(), "SECRETTOKEN") {
		t.Errorf("err = %v, want a TLS verification failure at connect and no token", err)
	}
}

// spinGuardConn ends the process when a session keeps reading a connection that
// has already failed: a serve loop that ignores its read errors would otherwise
// spin forever and hang the whole suite instead of failing it.
type spinGuardConn struct {
	net.Conn
	fails atomic.Int32
	since atomic.Int64 // unix nanoseconds of the first failure of the streak
}

func (c *spinGuardConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if err == nil {
		c.fails.Store(0)
	} else if c.fails.Add(1) == 1 {
		c.since.Store(time.Now().UnixNano())
	} else if c.fails.Load() > 200 && time.Since(time.Unix(0, c.since.Load())) > 15*time.Second {
		panic("a session keeps reading a connection that failed: " + err.Error())
	}
	return n, err
}

func init() {
	dial := wsDialConn
	wsDialConn = func(ctx context.Context, u *url.URL, addr string) (net.Conn, error) {
		c, err := dial(ctx, u, addr)
		if err != nil {
			return c, err
		}
		return &spinGuardConn{Conn: c}, nil
	}
}
