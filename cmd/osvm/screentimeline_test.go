package main

import (
	"bufio"
	"bytes"
	"crypto/sha1" //nolint:gosec // RFC 6455 handshake
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"image/png"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// ---- a fake RFB server behind a fake websocket proxy -----------------------

type fakeWSServer struct {
	c    net.Conn
	br   *bufio.Reader
	have []byte
}

func wsServerAccept(t *testing.T, w http.ResponseWriter, r *http.Request) *fakeWSServer {
	t.Helper()
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") || r.Header.Get("Sec-WebSocket-Protocol") != "binary" {
		http.Error(w, "no", 400)
		return nil
	}
	sum := sha1.Sum([]byte(r.Header.Get("Sec-WebSocket-Key") + wsGUID)) //nolint:gosec
	c, rw, err := w.(http.Hijacker).Hijack()
	if err != nil {
		t.Errorf("hijack: %v", err)
		return nil
	}
	fmt.Fprintf(c, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\nSec-WebSocket-Protocol: binary\r\n\r\n",
		base64.StdEncoding.EncodeToString(sum[:]))
	return &fakeWSServer{c: c, br: rw.Reader}
}

func (s *fakeWSServer) send(op byte, p []byte) {
	h := []byte{0x80 | op}
	switch n := len(p); {
	case n < 126:
		h = append(h, byte(n))
	case n <= 0xffff:
		h = append(h, 126, byte(n>>8), byte(n))
	default:
		h = append(h, 127, 0, 0, 0, 0, byte(n>>24), byte(n>>16), byte(n>>8), byte(n))
	}
	_, _ = s.c.Write(append(h, p...))
}

// sendStream sends p as binary frames cut in two, with a ping between them.
func (s *fakeWSServer) sendStream(p []byte) {
	if len(p) < 4 {
		s.send(wsOpBinary, p)
		return
	}
	s.send(wsOpBinary, p[:3])
	s.send(wsOpPing, []byte("hi"))
	s.send(wsOpBinary, p[3:])
}

// need returns the next n bytes the client sent (unmasking its frames).
func (s *fakeWSServer) need(t *testing.T, n int) []byte {
	t.Helper()
	for len(s.have) < n {
		var h [2]byte
		if _, err := io.ReadFull(s.br, h[:]); err != nil {
			t.Errorf("fake server read: %v", err)
			return make([]byte, n)
		}
		if h[1]&0x80 == 0 {
			t.Errorf("client frame is not masked")
		}
		l := int(h[1] & 0x7f)
		if l == 126 {
			var b [2]byte
			_, _ = io.ReadFull(s.br, b[:])
			l = int(binary.BigEndian.Uint16(b[:]))
		}
		var key [4]byte
		_, _ = io.ReadFull(s.br, key[:])
		buf := make([]byte, l)
		_, _ = io.ReadFull(s.br, buf)
		if h[0]&0x0f == wsOpPong || h[0]&0x0f == wsOpClose {
			continue
		}
		for i := range buf {
			buf[i] ^= key[i&3]
		}
		s.have = append(s.have, buf...)
	}
	out := s.have[:n]
	s.have = s.have[n:]
	return out
}

func u16(v int) []byte { return binary.BigEndian.AppendUint16(nil, uint16(v)) }
func u32(v int) []byte { return binary.BigEndian.AppendUint32(nil, uint32(v)) }

func serverInit(w, h int, name string) []byte {
	b := append(u16(w), u16(h)...)
	b = append(b, make([]byte, 16)...)
	b = append(b, u32(len(name))...)
	return append(b, name...)
}

// rawRect is a Raw rectangle filled with one colour (r,g,b).
func rawRect(x, y, w, h int, r, g, b byte) []byte {
	m := append(append(u16(x), u16(y)...), append(u16(w), u16(h)...)...)
	m = append(m, u32(rfbEncRaw)...)
	for i := 0; i < w*h; i++ {
		m = append(m, b, g, r, 0) // pixel bytes B G R X
	}
	return m
}

func hdrRect(x, y, w, h int, enc int32) []byte {
	m := append(append(u16(x), u16(y)...), append(u16(w), u16(h)...)...)
	return append(m, u32(int(enc))...)
}

func update(rects ...[]byte) []byte {
	m := append([]byte{0, 0}, u16(len(rects))...)
	for _, r := range rects {
		m = append(m, r...)
	}
	return m
}

// rfbHello runs the server side of the handshake and returns the client's
// messages for checking.
func rfbHello(t *testing.T, s *fakeWSServer, secTypes []byte, w, h int) (setPF, setEnc, req []byte) {
	t.Helper()
	s.sendStream([]byte("RFB 003.008\n"))
	if got := string(s.need(t, 12)); got != "RFB 003.008\n" {
		t.Errorf("client version %q", got)
	}
	s.send(wsOpBinary, append([]byte{byte(len(secTypes))}, secTypes...))
	if got := s.need(t, 1); got[0] != 1 {
		t.Errorf("client chose security %d", got[0])
	}
	s.send(wsOpBinary, u32(0))
	if got := s.need(t, 1); got[0] != 1 {
		t.Errorf("ClientInit shared = %d", got[0])
	}
	s.send(wsOpBinary, serverInit(w, h, "fake"))
	setPF = append([]byte(nil), s.need(t, 20)...)
	setEnc = append([]byte(nil), s.need(t, 16)...)
	req = append([]byte(nil), s.need(t, 10)...)
	return
}

type fakeConsoleCloud struct {
	*fakeCloud
	tokens   atomic.Int32
	status   atomic.Value // string
	conns    atomic.Int32
	paramURL bool // advertise ?path=%3Ftoken%3D (else ?token=)
	script   func(t *testing.T, n int, s *fakeWSServer)
	noURL    bool
	denyWS   bool
	// notReady is how many console requests still answer 409 "is not ready"
	// (a server in BUILD) before one succeeds.
	notReady atomic.Int32
	// postDelay and getDelay slow the console request and the status read;
	// consoleURL, when set, is the console URL Nova returns.
	postDelay, getDelay time.Duration
	consoleURL          string
	mu                  sync.Mutex
	seen                []string
}

func newFakeConsole(t *testing.T) *fakeConsoleCloud {
	t.Helper()
	f := newFake(t)
	fc := &fakeConsoleCloud{fakeCloud: f, paramURL: true}
	fc.status.Store("ACTIVE")
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST" && r.URL.Path == "/compute/v2.1/servers/s1/remote-consoles":
			body, _ := io.ReadAll(r.Body)
			fc.mu.Lock()
			fc.seen = append(fc.seen, r.Header.Get("X-OpenStack-Nova-API-Version")+" "+string(body))
			fc.mu.Unlock()
			if fc.noURL {
				w.WriteHeader(400)
				fmt.Fprint(w, `{"badRequest":{"message":"no console","code":400}}`)
				return
			}
			if fc.notReady.Add(-1) >= 0 {
				w.WriteHeader(409)
				fmt.Fprint(w, `{"conflictingRequest":{"code":409,"message":"Instance s1 is not ready"}}`)
				return
			}
			select {
			case <-time.After(fc.postDelay):
			case <-r.Context().Done():
				return
			}
			n := fc.tokens.Add(1)
			var u string
			if fc.consoleURL != "" {
				u = fc.consoleURL
			} else if fc.paramURL {
				u = fmt.Sprintf("%s/vnc_auto.html?path=%%3Ftoken%%3DSECRETTOKEN%d", f.srv.URL, n)
			} else {
				u = fmt.Sprintf("%s/vnc_auto.html?token=SECRETTOKEN%d", f.srv.URL, n)
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(200)
			fmt.Fprintf(w, `{"remote_console":{"protocol":"vnc","type":"novnc","url":%q}}`, u)
		case r.Method == "GET" && r.URL.Path == "/compute/v2.1/servers/s1":
			select {
			case <-time.After(fc.getDelay):
			case <-r.Context().Done():
				return
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"server":{"id":"s1","name":"vm","status":%q}}`, fc.status.Load().(string))
		case r.Header.Get("Upgrade") != "" && (r.URL.Path == "/" || r.URL.Path == "/websockify"):
			if fc.denyWS || !strings.HasPrefix(r.URL.Query().Get("token"), "SECRETTOKEN") {
				http.Error(w, "denied", 403)
				return
			}
			if r.URL.Path == "/websockify" == fc.paramURL {
				t.Errorf("path %q does not match the URL style", r.URL.Path)
			}
			s := wsServerAccept(t, w, r)
			if s == nil {
				return
			}
			defer s.c.Close()
			fc.script(t, int(fc.conns.Add(1)), s)
		default:
			f.handle(w, r)
		}
	})
	return fc
}

func readPNG(t *testing.T, path string) (w, h int, px func(x, y int) [3]byte) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	img, err := png.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	b := img.Bounds()
	return b.Dx(), b.Dy(), func(x, y int) [3]byte {
		r, g, bb, _ := img.At(x, y).RGBA()
		return [3]byte{byte(r >> 8), byte(g >> 8), byte(bb >> 8)}
	}
}

func TestScreenTimelineFramesResizeCopyRectAndReconnect(t *testing.T) {
	fc := newFakeConsole(t)
	delivered := make(chan struct{})
	fc.script = func(t *testing.T, n int, s *fakeWSServer) {
		if n == 1 {
			setPF, setEnc, req := rfbHello(t, s, []byte{2, 1, 19}, 64, 48)
			if !bytes.Equal(setPF[4:8], []byte{32, 24, 0, 1}) {
				t.Errorf("pixel format %v", setPF)
			}
			if !bytes.Equal(setEnc, append([]byte{2, 0, 0, 3}, append(append(u32(0), u32(1)...), u32(-223&0xffffffff)...)...)) {
				t.Errorf("encodings %v", setEnc)
			}
			if req[1] != 0 || !bytes.Equal(req[6:10], append(u16(64), u16(48)...)) {
				t.Errorf("first request %v", req)
			}
			// skipped messages, then DesktopSize 32x24 + red rect + CopyRect.
			s.sendStream([]byte{2})                                                         // Bell
			s.sendStream(append([]byte{1, 0, 0, 0, 0, 2}, make([]byte, 12)...))             // colour map, 2 entries
			s.sendStream(append(append([]byte{3, 0, 0, 0}, u32(5)...), []byte("hello")...)) // cut text
			cp := append(hdrRect(16, 0, 8, 8, rfbEncCopyRect), append(u16(0), u16(0)...)...)
			s.sendStream(update(hdrRect(0, 0, 32, 24, rfbEncDesktopSz), rawRect(0, 0, 8, 8, 255, 0, 0), cp))
			// the next request must be NON-incremental (the screen was resized)
			r := s.need(t, 10)
			if r[0] != 3 || r[1] != 0 || !bytes.Equal(r[6:10], append(u16(32), u16(24)...)) {
				t.Errorf("request after resize %v", r)
			}
			time.Sleep(80 * time.Millisecond) // let the timeline tick and save
			return                            // drop: the guest rebooted
		}
		rfbHello(t, s, []byte{1}, 16, 16)
		s.sendStream(update(rawRect(0, 0, 16, 16, 0, 0, 255)))
		close(delivered)
		_ = s.need(t, 10) // incremental request
		time.Sleep(time.Second)
	}
	go func() {
		<-delivered
		time.Sleep(100 * time.Millisecond)
		fc.status.Store("SHUTOFF")
	}()
	dir := t.TempDir()
	out, err := run(cloudArg, "server", "screen", "capture", "--server=vm", "--interval=20ms", "--timeout=20s", "--out="+dir)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if strings.Contains(out, "SECRETTOKEN") || strings.Contains(out, "token=") {
		t.Errorf("the token reached the output:\n%s", out)
	}
	for _, want := range []string{"[status ACTIVE]", "[reconnect]", " 32x24\n", " 16x16\n", "[status SHUTOFF]"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
	for i, l := range strings.Split(strings.TrimSpace(out), "\n") {
		if !strings.HasPrefix(l, "t+00:0") {
			t.Errorf("line %d lacks the t+MM:SS stamp: %q", i, l)
		}
	}
	if fc.tokens.Load() != 2 || fc.conns.Load() != 2 {
		t.Errorf("tokens %d conns %d, want a fresh token per connection", fc.tokens.Load(), fc.conns.Load())
	}
	if len(fc.seen) == 0 || !strings.Contains(fc.seen[0], "2.6") || !strings.Contains(fc.seen[0], `"protocol":"vnc"`) || !strings.Contains(fc.seen[0], `"type":"novnc"`) {
		t.Errorf("console request %v", fc.seen)
	}
	files, _ := filepath.Glob(filepath.Join(dir, "t+*.png"))
	if len(files) != 2 {
		t.Fatalf("frames %v\n%s", files, out)
	}
	if w, _, _ := readPNG(t, files[0]); w == 16 { // "-1" suffix sorts before ".png"
		files[0], files[1] = files[1], files[0]
	}
	w, h, px := readPNG(t, files[0])
	if w != 32 || h != 24 {
		t.Fatalf("first frame %dx%d", w, h)
	}
	if px(3, 3) != [3]byte{255, 0, 0} || px(19, 3) != [3]byte{255, 0, 0} || px(12, 12) != [3]byte{0, 0, 0} {
		t.Errorf("pixels: raw %v copy %v bg %v", px(3, 3), px(19, 3), px(12, 12))
	}
	w, h, px = readPNG(t, files[1])
	if w != 16 || h != 16 || px(8, 8) != [3]byte{0, 0, 255} {
		t.Errorf("second frame %dx%d %v", w, h, px(8, 8))
	}
}

// A server GARM has just created is in BUILD and Nova refuses its console with
// 409: the command waits for it (measured 2026-12-13) and stops on ERROR.
func TestScreenTimelineWaitsWhileTheServerBuilds(t *testing.T) {
	fc := newFakeConsole(t)
	fc.status.Store("BUILD")
	fc.notReady.Store(2)
	fc.script = func(t *testing.T, n int, s *fakeWSServer) {
		rfbHello(t, s, []byte{1}, 8, 8)
		s.sendStream(update(rawRect(0, 0, 8, 8, 1, 2, 3)))
		time.Sleep(300 * time.Millisecond)
	}
	out, err := run(cloudArg, "server", "screen", "capture", "--server=vm", "--interval=20ms", "--timeout=250ms", "--out="+t.TempDir())
	if err != nil || !strings.Contains(out, "[status BUILD]") || !strings.Contains(out, " 8x8\n") {
		t.Fatalf("%v\n%s", err, out)
	}
	if got := fc.tokens.Load(); got != 1 {
		t.Errorf("tokens %d, want 1 after two 409", got)
	}

	fc = newFakeConsole(t)
	fc.status.Store("ERROR")
	fc.notReady.Store(1000)
	if _, err := run(cloudArg, "server", "screen", "capture", "--server=vm", "--interval=20ms", "--timeout=2s", "--out="+t.TempDir()); err == nil || !strings.Contains(err.Error(), "status ERROR") {
		t.Fatalf("a server in ERROR while its console is refused: %v", err)
	}

	fc = newFakeConsole(t)
	fc.notReady.Store(1000)
	if out, err := run(cloudArg, "server", "screen", "capture", "--server=vm", "--interval=20ms", "--timeout=100ms", "--out="+t.TempDir()); err != nil {
		t.Fatalf("--timeout while waiting must end cleanly: %v\n%s", err, out)
	}

	fc = newFakeConsole(t)
	fc.noURL = true
	if _, err := run(cloudArg, "server", "screen", "capture", "--server=vm", "--interval=20ms", "--timeout=2s", "--out="+t.TempDir()); err == nil || !strings.Contains(err.Error(), "noVNC console") {
		t.Fatalf("a 400 must not be waited on: %v", err)
	}
}

func TestScreenTimelineTokenQueryStyleUsesWebsockify(t *testing.T) {
	fc := newFakeConsole(t)
	fc.paramURL = false
	fc.script = func(t *testing.T, n int, s *fakeWSServer) {
		rfbHello(t, s, []byte{1}, 8, 8)
		s.sendStream(update(rawRect(0, 0, 8, 8, 1, 2, 3)))
		time.Sleep(300 * time.Millisecond)
	}
	dir := t.TempDir()
	out, err := run(cloudArg, "server", "screen", "capture", "--server=s1", "--interval=20ms", "--timeout=200ms", "--out="+dir)
	if err != nil || !strings.Contains(out, " 8x8\n") {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestScreenTimelineUnchangedScreenWritesOneFrame(t *testing.T) {
	fc := newFakeConsole(t)
	fc.script = func(t *testing.T, n int, s *fakeWSServer) {
		rfbHello(t, s, []byte{1}, 8, 8)
		s.sendStream(update(rawRect(0, 0, 8, 8, 9, 9, 9)))
		time.Sleep(400 * time.Millisecond)
	}
	dir := t.TempDir()
	out, err := run(cloudArg, "server", "screen", "capture", "--server=vm", "--interval=20ms", "--timeout=300ms", "--out="+dir)
	if err != nil || strings.Count(out, " frame ") != 1 {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestScreenTimelineRefusals(t *testing.T) {
	cases := map[string]struct {
		args []string
		want string
	}{
		"no cloud":     {[]string{"server", "screen", "capture", "--server=vm"}, "--cloud is required"},
		"no server":    {[]string{cloudArg, "server", "screen", "capture"}, "--server is required"},
		"zero timeout": {[]string{cloudArg, "server", "screen", "capture", "--server=vm", "--timeout=0s"}, "must be positive"},
		"zero poll":    {[]string{cloudArg, "server", "screen", "capture", "--server=vm", "--interval=0s"}, "must be positive"},
		"out in .git":  {[]string{cloudArg, "server", "screen", "capture", "--server=vm", "--out=" + filepath.Join(t.TempDir(), "repo", ".git", "frames")}, "under a .git directory"},
		"unknown":      {[]string{cloudArg, "server", "screen", "capture", "--server=nope"}, "want exactly one, got 0"},
	}
	for name, tc := range cases {
		newFakeConsole(t)
		if _, err := run(tc.args...); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
	}
}

func TestScreenTimelineOutSymlinkIntoGitRefused(t *testing.T) {
	base := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(base, ".git"), filepath.Join(base, "link")); err != nil {
		t.Skip("no symlinks")
	}
	if _, err := checkScreenOutDir(filepath.Join(base, "link", "frames")); err == nil {
		t.Fatal("a symlink into .git was accepted")
	}
}

func TestScreenTimelineProxyRefusalAndNoConsoleAreNamed(t *testing.T) {
	fc := newFakeConsole(t)
	fc.denyWS = true
	_, err := run(cloudArg, "server", "screen", "capture", "--server=vm", "--out="+t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "refused the upgrade: HTTP 403") || strings.Contains(err.Error(), "SECRETTOKEN") {
		t.Fatalf("err = %v", err)
	}
	fc.noURL = true
	_, err = run(cloudArg, "server", "screen", "capture", "--server=vm", "--out="+t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "remote console") && !strings.Contains(err.Error(), "noVNC") {
		t.Fatalf("err = %v", err)
	}
}

func TestScreenTimelineSecurityTypesNamed(t *testing.T) {
	fc := newFakeConsole(t)
	fc.script = func(t *testing.T, n int, s *fakeWSServer) {
		s.sendStream([]byte("RFB 003.008\n"))
		s.need(t, 12)
		s.send(wsOpBinary, []byte{2, 19, 2})
		time.Sleep(200 * time.Millisecond)
	}
	// A short --timeout: were the refusal ignored, the command would reconnect
	// until the timeout and return nil instead of hanging for the default 40 min.
	_, err := run(cloudArg, "server", "screen", "capture", "--server=vm", "--out="+t.TempDir(), "--interval=20ms", "--timeout=3s")
	if err == nil || !strings.Contains(err.Error(), "19 (VeNCrypt)") || !strings.Contains(err.Error(), "2 (VNC Authentication)") {
		t.Fatalf("err = %v", err)
	}
}

func TestParseConsoleURL(t *testing.T) {
	ok := []struct{ in, ws, origin string }{
		{"http://h:6080/vnc_auto.html?path=%3Ftoken%3Dabc", "ws://h:6080/?token=abc", "http://h:6080"},
		{"https://h/vnc_auto.html?path=websockify%3Ftoken%3Dabc", "wss://h/websockify?token=abc", "https://h"},
		{"http://h:6080/vnc_auto.html?token=a%26b", "ws://h:6080/websockify?token=a%26b", "http://h:6080"},
		{"http://h:6080/vnc.html?token=abc&path=%2F%3Ftoken%3Dxyz", "ws://h:6080/?token=xyz", "http://h:6080"},
	}
	for _, tc := range ok {
		u, o, err := parseConsoleURL(tc.in)
		if err != nil || u.String() != tc.ws || o != tc.origin {
			t.Errorf("%s -> %v %q %v", tc.in, u, o, err)
		}
	}
	for _, bad := range []string{"", "ftp://h/?token=a", "http://h/vnc_auto.html", "://x", "http:///x?token=a", "http://h/?path=%3Fx%3D1"} {
		if _, _, err := parseConsoleURL(bad); err == nil || strings.Contains(err.Error(), "token=a") {
			t.Errorf("%q: err = %v", bad, err)
		}
	}
}

func TestScreenStamp(t *testing.T) {
	if screenStamp(-time.Second) != "t+00:00" || screenStamp(65*time.Second) != "t+01:05" || screenStamp(100*time.Minute) != "t+100:00" {
		t.Fatal(screenStamp(65 * time.Second))
	}
}
