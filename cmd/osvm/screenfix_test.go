package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Tests of the fixes of the defect review of the screen-timeline PR: each one
// fails when its fix is reverted (the measured failure is in the commit).

// countConn counts the bytes the client reads from the proxy.
type countConn struct {
	net.Conn
	read *atomic.Int64
}

func (c countConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.read.Add(int64(n))
	return n, err
}

// The response headers are a server's: refuse past wsMaxHdrBytes, and measure
// the bytes read, not only the error.
func TestDialWSRefusesOversizedResponseHeaders(t *testing.T) {
	u := wsRawServer(t, func(c net.Conn, r *http.Request) {
		_, _ = io.WriteString(c, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n")
		line := "X-Pad: " + strings.Repeat("a", 1000) + "\r\n"
		for i := 0; i < 8<<10; i++ { // 8 MiB, were it read to the end
			if _, err := io.WriteString(c, line); err != nil {
				return
			}
		}
	})
	var read atomic.Int64
	orig := wsDialConn
	t.Cleanup(func() { wsDialConn = orig })
	wsDialConn = func(ctx context.Context, u *url.URL, addr string) (net.Conn, error) {
		c, err := orig(ctx, u, addr)
		return countConn{c, &read}, err
	}
	_, err := dialCatch(t, context.Background(), u, "")
	if err == nil || !strings.Contains(err.Error(), "headers exceed") || strings.Contains(err.Error(), "SECRETTOKEN") {
		t.Fatalf("err = %v, want a refusal naming the header bound", err)
	}
	if got := read.Load(); got > 2*wsMaxHdrBytes {
		t.Fatalf("read %d bytes of headers, bound %d", got, wsMaxHdrBytes)
	}
}

// The header bound ends with the header block: frames past it still flow.
func TestDialWSHeaderBoundDoesNotLimitTheFrames(t *testing.T) {
	const frame = 1 << 10
	n := 3*wsMaxHdrBytes/frame + 1
	u := wsRawServer(t, func(c net.Conn, r *http.Request) {
		_, _ = io.WriteString(c, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"+
			"Sec-WebSocket-Accept: "+wsAccept(r)+"\r\nSec-WebSocket-Protocol: binary\r\n\r\n")
		pay := bytes.Repeat([]byte{'x'}, frame)
		for i := 0; i < n; i++ {
			if _, err := c.Write(srvFrame(wsOpBinary, true, pay)); err != nil {
				return
			}
		}
		_, _ = c.Write(srvFrame(wsOpClose, true, nil))
	})
	w, err := dialCatch(t, context.Background(), u, "")
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	got, err := io.ReadAll(w)
	if err != nil || len(got) != n*frame {
		t.Fatalf("read %d of %d bytes, err %v", len(got), n*frame, err)
	}
}

// RFC 6455 §4.1: the response must carry Connection: Upgrade, as a token of a
// list, in any case.
func TestDialWSChecksTheConnectionHeader(t *testing.T) {
	reply := func(conn string) func(net.Conn, *http.Request) {
		return func(c net.Conn, r *http.Request) {
			s := "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\n" + conn +
				"Sec-WebSocket-Accept: " + wsAccept(r) + "\r\nSec-WebSocket-Protocol: binary\r\n\r\n"
			_, _ = io.WriteString(c, s)
			time.Sleep(50 * time.Millisecond)
		}
	}
	for name, conn := range map[string]string{"absent": "", "other token": "Connection: keep-alive\r\n", "substring only": "Connection: notupgrade\r\n"} {
		_, err := dialCatch(t, context.Background(), wsRawServer(t, reply(conn)), "")
		if err == nil || !strings.Contains(err.Error(), "not a valid websocket handshake") {
			t.Errorf("%s: err = %v, want a refusal", name, err)
		}
	}
	for name, conn := range map[string]string{"lower case": "Connection: upgrade\r\n", "in a list": "Connection: keep-alive, UPGRADE\r\n", "two lines": "Connection: keep-alive\r\nConnection: Upgrade\r\n"} {
		w, err := dialCatch(t, context.Background(), wsRawServer(t, reply(conn)), "")
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		w.Close()
	}
}

// RFC 6455 §5.4 fragmentation order.
func TestWSConnFragmentOrder(t *testing.T) {
	cat := func(fs ...[]byte) []byte { return bytes.Join(fs, nil) }
	bad := map[string][]byte{
		"continuation without a start": srvFrame(wsOpContinue, true, []byte("x")),
		"new message mid-message":      cat(srvFrame(wsOpBinary, false, []byte("a")), srvFrame(wsOpBinary, true, []byte("b"))),
		"text mid-message":             cat(srvFrame(wsOpBinary, false, []byte("a")), srvFrame(wsOpText, true, []byte("b"))),
		"continuation after the end":   cat(srvFrame(wsOpBinary, true, []byte("a")), srvFrame(wsOpContinue, true, []byte("b"))),
	}
	for name, stream := range bad {
		w, _ := newTestWS(stream)
		_, err := io.ReadAll(w)
		if err == nil || !strings.Contains(err.Error(), "out of order") {
			t.Errorf("%s: err = %v, want a protocol error", name, err)
		}
	}
	// a fragmented message with a ping between its fragments is in order
	w, _ := newTestWS(cat(
		srvFrame(wsOpBinary, false, []byte("ab")), srvFrame(wsOpPing, true, []byte("p")),
		srvFrame(wsOpContinue, false, []byte("cd")), srvFrame(wsOpContinue, true, []byte("ef")),
		srvFrame(wsOpBinary, true, []byte("gh")), srvFrame(wsOpClose, true, nil)))
	if got, err := io.ReadAll(w); err != nil || string(got) != "abcdefgh" {
		t.Fatalf("ReadAll = %q, %v", got, err)
	}
}

// Read (the serve goroutine) sets closed on a close frame while Close (the
// caller) reads it: run under -race, it must not be a data race.
func TestWSConnCloseRacesWithReadOfACloseFrame(t *testing.T) {
	for i := 0; i < 200; i++ {
		w, _ := newTestWS(srvFrame(wsOpClose, true, nil))
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = w.Read(make([]byte, 1))
		}()
		_ = w.Close()
		<-done
	}
}

func allocated() uint64 {
	var m runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m)
	return m.TotalAlloc
}

const maxSizeUpdate = 8192 * 8192 * 4 // one buffer of the largest screen

// Many DesktopSize rectangles in ONE update: one resize, then a refusal. The
// effect is the allocated bytes, not only the error.
func TestRFBManyDesktopSizeRectsInOneUpdateAllocateOnce(t *testing.T) {
	var rects [][]byte
	for i := 0; i < 6; i++ {
		rects = append(rects, hdrRect(0, 0, 8192, 8192, rfbEncDesktopSz))
	}
	s, _ := postHandshake(update(rects...))
	before := allocated()
	_, err := s.readMessage()
	got := allocated() - before
	if !isFatal(err) || !strings.Contains(err.Error(), "more than one DesktopSize") {
		t.Fatalf("err = %v, want a fatal refusal", err)
	}
	if got > maxSizeUpdate+maxSizeUpdate/4 {
		t.Fatalf("allocated %d bytes, bound %d (one buffer)", got, maxSizeUpdate)
	}
}

// The same size again allocates nothing; alternating sizes spend a budget.
func TestRFBDesktopSizeSameSizeIsFreeAndSizesAreBudgeted(t *testing.T) {
	const w, h = 4096, 4096
	var in []byte
	for i := 0; i < 30; i++ {
		in = append(in, update(hdrRect(0, 0, w, h, rfbEncDesktopSz))...)
	}
	s, _ := postHandshake(in)
	before := allocated()
	for i := 0; i < 30; i++ {
		if _, err := s.readMessage(); err != nil {
			t.Fatalf("update %d: %v", i, err)
		}
	}
	if got := allocated() - before; got > 2*w*h*4 {
		t.Fatalf("30 updates of one size allocated %d bytes, bound %d (one buffer, with slack)", got, 2*w*h*4)
	}

	// 8192x8192 and 8192x8191 in turn: every update is a new buffer.
	in = nil
	for i := 0; i < 8; i++ {
		in = append(in, update(hdrRect(0, 0, 8192, 8192-i%2, rfbEncDesktopSz))...)
	}
	s, _ = postHandshake(in)
	before = allocated()
	var err error
	n := 0
	for ; n < 8 && err == nil; n++ {
		_, err = s.readMessage()
	}
	got := allocated() - before
	if !isFatal(err) || !strings.Contains(err.Error(), "past") {
		t.Fatalf("after %d updates: err = %v, want the budget refusal", n, err)
	}
	if got > rfbMaxResizeBytes+rfbMaxResizeBytes/4 {
		t.Fatalf("allocated %d bytes, budget %d", got, int64(rfbMaxResizeBytes))
	}
}

// A Nova status is an API value: a control character is shown escaped.
func TestScreenTimelineStatusIsCleanedBeforePrinting(t *testing.T) {
	fc := newFakeConsole(t)
	fc.status.Store("ACTIVE\u009b[31m X")
	fc.script = func(t *testing.T, n int, s *fakeWSServer) {
		rfbHello(t, s, []byte{1}, 8, 8)
		s.sendStream(update(rawRect(0, 0, 8, 8, 1, 2, 3)))
		time.Sleep(300 * time.Millisecond)
	}
	out, err := run(cloudArg, "server", "screen", "capture", "--server=vm", "--interval=20ms", "--timeout=250ms", "--out="+t.TempDir())
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if strings.ContainsRune(out, '\u009b') || strings.ContainsRune(out, ' ') {
		t.Fatalf("status printed raw:\n%q", out)
	}
	if !strings.Contains(out, "[status ACTIVE\\u009b[31m\\u2028X]") {
		t.Fatalf("status lost:\n%q", out)
	}
}

// Nova's listing is bounded in pages and in bytes, like the other bounded verbs.
func TestScreenTimelineListingIsBounded(t *testing.T) {
	fc := newFakeConsole(t)
	inner := fc.srv.Config.Handler
	var pages atomic.Int32
	fc.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && r.URL.Path == "/compute/v2.1/servers/detail" {
			n := pages.Add(1)
			w.Header().Set("Content-Type", "application/json")
			if n > 500 { // an end, so a reverted fix terminates
				fmt.Fprint(w, `{"servers":[]}`)
				return
			}
			fmt.Fprintf(w, `{"servers":[{"id":"o%[2]d","name":"other","status":"ACTIVE"}],"servers_links":[{"rel":"next","href":"%[1]s/compute/v2.1/servers/detail?marker=%[2]d"}]}`, fc.srv.URL, n)
			return
		}
		inner.ServeHTTP(w, r)
	})
	_, err := run(cloudArg, "server", "screen", "capture", "--server=vm", "--timeout=30s", "--out="+t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "pages") {
		t.Fatalf("err = %v, want the page bound", err)
	}
	if got := pages.Load(); got > maxListPages+2 {
		t.Fatalf("followed %d pages, bound %d", got, maxListPages)
	}

	fc = newFakeConsole(t)
	inner = fc.srv.Config.Handler
	fc.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && r.URL.Path == "/compute/v2.1/servers/detail" {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"servers":[],"pad":"%s"}`, strings.Repeat("a", maxAPIBody+1))
			return
		}
		inner.ServeHTTP(w, r)
	})
	_, err = run(cloudArg, "server", "screen", "capture", "--server=vm", "--timeout=30s", "--out="+t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "larger than the bound") {
		t.Fatalf("err = %v, want the body bound", err)
	}
}
