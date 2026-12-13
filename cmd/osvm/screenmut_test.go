package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha1" //nolint:gosec // RFC 6455 handshake
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// Tests that pin each refusal guard of the RFB and websocket code: a guard
// deleted must turn one of them red (found by mutsweep, which deletes them).

var errInj = errors.New("injected fault")

const faultMaxReads = 5000

// faultRW is a server stream that fails the failRead-th Read and the
// failWrite-th Write (1-based, 0 = never) once with errInj, then carries on.
// A session that ignores the error and spins on the stream is cut off after
// faultMaxReads reads (runaway is closed, the Read blocks).
type faultRW struct {
	r                   io.Reader
	w                   bytes.Buffer
	failRead, failWrite int
	nr, nw              int
	onRead              func(n int) // called before the n-th Read
	runaway             chan struct{}
	once                sync.Once
}

func newFaultRW(in []byte) *faultRW {
	return &faultRW{r: bytes.NewReader(in), runaway: make(chan struct{})}
}

func (f *faultRW) Read(p []byte) (int, error) {
	f.nr++
	if f.nr > faultMaxReads {
		f.once.Do(func() { close(f.runaway) })
		select {}
	}
	if f.onRead != nil {
		f.onRead(f.nr)
	}
	if f.nr == f.failRead {
		return 0, errInj
	}
	return f.r.Read(p)
}

func (f *faultRW) Write(p []byte) (int, error) {
	f.nw++
	if f.nw == f.failWrite {
		return 0, errInj
	}
	return f.w.Write(p)
}

// runBounded runs fn and fails the test when it spins on the stream.
func runBounded(t *testing.T, f *faultRW, fn func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- fn() }()
	select {
	case err := <-done:
		return err
	case <-f.runaway:
		t.Fatalf("the session kept reading after %d reads: an error was ignored", faultMaxReads)
	case <-time.After(20 * time.Second):
		t.Fatal("the session did not end")
	}
	return nil
}

func hsScript(version string, sec []byte) []byte {
	b := []byte("RFB 003." + version + "\n")
	b = append(b, sec...)
	return append(b, serverInit(8, 8, "fake")...)
}

func TestRFBHandshakeEveryReadAndWriteFailureIsReturned(t *testing.T) {
	scripts := map[string][]byte{
		"3.8": hsScript("008", append([]byte{1, 1}, u32(0)...)),
		"3.7": hsScript("007", []byte{1, 1}),
		"3.3": hsScript("003", u32(1)),
	}
	for name, in := range scripts {
		try := func(failRead, failWrite int) (error, int, int) {
			f := newFaultRW(in)
			f.failRead, f.failWrite = failRead, failWrite
			s := &rfbSession{rw: f, fb: &framebuffer{}}
			err := runBounded(t, f, s.handshake)
			return err, f.nr, f.nw
		}
		err, reads, writes := try(0, 0)
		if err != nil {
			t.Fatalf("%s: a valid handshake failed: %v", name, err)
		}
		for n := 1; n <= reads; n++ {
			if err, _, _ := try(n, 0); !errors.Is(err, errInj) {
				t.Errorf("%s: read %d of %d failed, handshake returned %v", name, n, reads, err)
			}
		}
		for n := 1; n <= writes; n++ {
			if err, _, _ := try(0, n); !errors.Is(err, errInj) {
				t.Errorf("%s: write %d of %d failed, handshake returned %v", name, n, writes, err)
			}
		}
	}
}

// serveScript holds every server message the session understands.
func serveScript() []byte {
	var b []byte
	b = append(b, rfbMsgBell)
	b = append(b, append([]byte{rfbMsgColourMap, 0, 0, 0}, append(u16(2), make([]byte, 12)...)...)...)
	b = append(b, append(append([]byte{rfbMsgCutText, 0, 0, 0}, u32(2)...), 'h', 'i')...)
	cp := append(hdrRect(8, 0, 4, 4, rfbEncCopyRect), append(u16(0), u16(0)...)...)
	b = append(b, update(rawRect(0, 0, 4, 4, 1, 2, 3), cp)...)
	b = append(b, update(hdrRect(0, 0, 12, 12, rfbEncDesktopSz))...)
	return b
}

func TestRFBServeEveryReadAndWriteFailureEndsTheStream(t *testing.T) {
	in := serveScript()
	try := func(failRead, failWrite int) (error, int, int) {
		f := newFaultRW(in)
		f.failRead, f.failWrite = failRead, failWrite
		fb := &framebuffer{}
		fb.resize(16, 16)
		s := &rfbSession{rw: f, fb: fb}
		err := runBounded(t, f, func() error { return s.serve(nil) })
		return err, f.nr, f.nw
	}
	err, reads, writes := try(0, 0)
	if !errors.Is(err, io.EOF) || writes != 2 {
		t.Fatalf("a clean run ended with %v after %d writes", err, writes)
	}
	for n := 1; n <= reads; n++ {
		if err, _, _ := try(n, 0); !errors.Is(err, errInj) {
			t.Errorf("read %d of %d failed, serve returned %v", n, reads, err)
		}
	}
	for n := 1; n <= writes; n++ {
		if err, _, _ := try(0, n); !errors.Is(err, errInj) {
			t.Errorf("write %d of %d failed, serve returned %v", n, writes, err)
		}
	}
}

func TestRFBShortReadsAreErrors(t *testing.T) {
	if v, err := readU16(bytes.NewReader([]byte{1})); err == nil {
		t.Errorf("readU16 of one byte = %d, nil", v)
	}
	if v, err := readU32(bytes.NewReader([]byte{1, 2, 3})); err == nil {
		t.Errorf("readU32 of three bytes = %d, nil", v)
	}
	if v, err := readU16(bytes.NewReader([]byte{1, 2})); err != nil || v != 0x0102 {
		t.Errorf("readU16 = %d, %v", v, err)
	}
	if v, err := readU32(bytes.NewReader([]byte{1, 2, 3, 4})); err != nil || v != 0x01020304 {
		t.Errorf("readU32 = %d, %v", v, err)
	}
}

func TestRFBReadReasonIsBounded(t *testing.T) {
	const bad = "(unreadable reason)"
	long := append(u32(rfbMaxReason+1), bytes.Repeat([]byte("a"), rfbMaxReason+1)...)
	cases := map[string]struct {
		in   []byte
		want string
	}{
		"nothing":        {nil, bad},
		"short prefix":   {[]byte{0, 0}, bad},
		"over the bound": {long, bad},
		"short body":     {append(u32(5), 'a', 'b'), bad},
		"ok":             {append(u32(3), 'b', 'a', 'd'), "bad"},
		"cleaned":        {append(u32(4), 'o', 0x1b, 'k', '\n'), "ok"},
	}
	for name, tc := range cases {
		if got := readReason(bytes.NewReader(tc.in)); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}

func TestFramebufferSnapshotNeedsAnUpdateAndAScreen(t *testing.T) {
	fb := &framebuffer{}
	if pix, w, h := fb.snapshot(); pix != nil || w != 0 || h != 0 {
		t.Errorf("empty framebuffer: %d bytes %dx%d", len(pix), w, h)
	}
	fb.resize(2, 2)
	if pix, _, _ := fb.snapshot(); pix != nil {
		t.Errorf("a screen no update has drawn on was snapshotted (%d bytes)", len(pix))
	}
	fb.updates = 1
	if pix, w, h := fb.snapshot(); len(pix) != 16 || w != 2 || h != 2 {
		t.Errorf("snapshot %d bytes %dx%d", len(pix), w, h)
	}
	fb.img = nil
	if pix, _, _ := fb.snapshot(); pix != nil {
		t.Errorf("a missing screen was snapshotted")
	}
}

func TestRFBRawRectangleOnAScreenThatChangedUnderIt(t *testing.T) {
	mutations := map[string]func(fb *framebuffer){
		"shrunk": func(fb *framebuffer) { fb.resize(2, 2) },
		"gone":   func(fb *framebuffer) { fb.img = nil },
	}
	for name, mutate := range mutations {
		f := newFaultRW(update(rawRect(0, 0, 4, 4, 1, 2, 3)))
		fb := &framebuffer{}
		fb.resize(16, 16)
		// reads: type, pad, count, header, then one per row: change the
		// screen before the second row arrives.
		f.onRead = func(n int) {
			if n == 6 {
				fb.mu.Lock()
				mutate(fb)
				fb.mu.Unlock()
			}
		}
		s := &rfbSession{rw: f, fb: fb}
		_, err := s.readMessage()
		if err == nil || !strings.Contains(err.Error(), "screen changed under a rectangle") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

// ---- websocket framing ------------------------------------------------------

// srvFrame is an unmasked server frame.
func srvFrame(op byte, fin bool, p []byte) []byte {
	b0 := op
	if fin {
		b0 |= 0x80
	}
	h := []byte{b0}
	switch n := len(p); {
	case n < 126:
		h = append(h, byte(n))
	case n <= 0xffff:
		h = append(h, 126, byte(n>>8), byte(n))
	default:
		h = append(h, 127, 0, 0, 0, 0, byte(n>>24), byte(n>>16), byte(n>>8), byte(n))
	}
	return append(h, p...)
}

func TestWSFrameHeaderRefusals(t *testing.T) {
	big := func(n uint64) []byte {
		return []byte{0x82, 127, byte(n >> 56), byte(n >> 48), byte(n >> 40), byte(n >> 32), byte(n >> 24), byte(n >> 16), byte(n >> 8), byte(n)}
	}
	cases := map[string]struct {
		in   []byte
		want string
	}{
		"rsv1":                {[]byte{0xc2, 0}, "reserved"},
		"rsv2":                {[]byte{0xa2, 0}, "reserved"},
		"rsv3":                {[]byte{0x92, 0}, "reserved"},
		"masked":              {[]byte{0x82, 0x81}, "masked"},
		"truncated 16-bit":    {[]byte{0x82, 126, 1}, "unexpected EOF"},
		"truncated 64-bit":    {[]byte{0x82, 127, 0, 0, 0}, "unexpected EOF"},
		"high bit":            {big(1 << 63), "most significant bit"},
		"all ones":            {big(1<<64 - 1), "most significant bit"},
		"one over the bound":  {big(wsMaxFrame + 1), "bound"},
		"fragmented ping":     {[]byte{0x09, 0}, "control"},
		"fragmented close":    {[]byte{0x08, 0}, "control"},
		"long ping":           {[]byte{0x89, 126, 0, 126}, "control"},
		"long close":          {[]byte{0x88, 126, 0, 200}, "control"},
		"unknown opcode":      {[]byte{0x83, 0}, "opcode"},
		"empty":               {nil, "EOF"},
		"truncated first two": {[]byte{0x82}, "unexpected EOF"},
	}
	for name, tc := range cases {
		f, err := readWSFrameHeader(bytes.NewReader(tc.in))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %+v, %v; want an error with %q", name, f, err, tc.want)
		}
	}
	ok := map[string]struct {
		in   []byte
		want wsFrame
	}{
		"7-bit":          {[]byte{0x82, 5}, wsFrame{op: wsOpBinary, fin: true, length: 5}},
		"16-bit":         {[]byte{0x82, 126, 0x01, 0x00}, wsFrame{op: wsOpBinary, fin: true, length: 256}},
		"at the bound":   {big(wsMaxFrame), wsFrame{op: wsOpBinary, fin: true, length: wsMaxFrame}},
		"continuation":   {[]byte{0x00, 3}, wsFrame{op: wsOpContinue, length: 3}},
		"longest ping":   {[]byte{0x89, 125}, wsFrame{op: wsOpPing, fin: true, length: 125}},
		"empty close":    {[]byte{0x88, 0}, wsFrame{op: wsOpClose, fin: true}},
		"pong with data": {[]byte{0x8a, 2}, wsFrame{op: wsOpPong, fin: true, length: 2}},
	}
	for name, tc := range ok {
		got, err := readWSFrameHeader(bytes.NewReader(tc.in))
		if err != nil || got != tc.want {
			t.Errorf("%s: %+v, %v; want %+v", name, got, err, tc.want)
		}
	}
}

// recConn records the frames a wsConn writes; the failNth-th Write fails.
type recConn struct {
	net.Conn // nil: only the methods below are used
	mu       sync.Mutex
	n        int
	failNth  int
	wrote    [][]byte
	closed   bool
}

func (c *recConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n++
	if c.n == c.failNth {
		return 0, errInj
	}
	c.wrote = append(c.wrote, append([]byte(nil), p...))
	return len(p), nil
}
func (c *recConn) SetWriteDeadline(time.Time) error { return nil }
func (c *recConn) Close() error                     { c.closed = true; return nil }

type clientFrame struct {
	op      byte
	fin     bool
	masked  bool
	payload []byte
}

// decodeClientFrame parses one client frame, unmasking it.
func decodeClientFrame(t *testing.T, b []byte) clientFrame {
	t.Helper()
	cf := clientFrame{op: b[0] & 0x0f, fin: b[0]&0x80 != 0, masked: b[1]&0x80 != 0}
	n, rest := int(b[1]&0x7f), b[2:]
	switch n {
	case 126:
		n, rest = int(rest[0])<<8|int(rest[1]), rest[2:]
	case 127:
		n = 0
		for _, c := range rest[:8] {
			n = n<<8 | int(c)
		}
		rest = rest[8:]
	}
	if !cf.masked || len(rest) != 4+n {
		t.Fatalf("client frame: masked %v, %d bytes after the length, want 4+%d", cf.masked, len(rest), n)
	}
	key, body := rest[:4], rest[4:]
	cf.payload = make([]byte, n)
	for i := range body {
		cf.payload[i] = body[i] ^ key[i&3]
	}
	return cf
}

func newTestWS(stream []byte) (*wsConn, *recConn) {
	rc := &recConn{}
	return &wsConn{c: rc, br: bufio.NewReader(bytes.NewReader(stream))}, rc
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errInj }

func TestWSConnReadEmptyBufferTouchesNothing(t *testing.T) {
	w := &wsConn{c: &recConn{}, br: bufio.NewReader(errReader{})}
	if n, err := w.Read(nil); n != 0 || err != nil {
		t.Fatalf("Read(nil) = %d, %v", n, err)
	}
}

func TestWSConnReadFramesPingsAndClose(t *testing.T) {
	stream := append(srvFrame(wsOpBinary, true, []byte("abc")), srvFrame(wsOpPing, true, []byte("xy"))...)
	stream = append(stream, srvFrame(wsOpPong, true, []byte("zz"))...)
	stream = append(stream, srvFrame(wsOpBinary, true, []byte("de"))...)
	stream = append(stream, srvFrame(wsOpClose, true, nil)...)
	w, rc := newTestWS(stream)
	var got []byte
	buf := make([]byte, 2)
	within(t, 10*time.Second, func() {
		for {
			n, err := w.Read(buf)
			got = append(got, buf[:n]...)
			if err != nil {
				if err != io.EOF {
					t.Errorf("err = %v", err)
				}
				return
			}
		}
	})
	if string(got) != "abcde" {
		t.Errorf("stream %q", got)
	}
	if len(rc.wrote) != 2 {
		t.Fatalf("wrote %d frames, want a pong and a close", len(rc.wrote))
	}
	if f := decodeClientFrame(t, rc.wrote[0]); f.op != wsOpPong || string(f.payload) != "xy" || !f.fin {
		t.Errorf("answer to the ping: %+v", f)
	}
	if f := decodeClientFrame(t, rc.wrote[1]); f.op != wsOpClose {
		t.Errorf("answer to the close: %+v", f)
	}
	within(t, 10*time.Second, func() {
		if _, err := w.Read(buf); err == nil {
			t.Errorf("a read after the end of the stream succeeded")
		}
	})
}

// within fails the test when fn does not return in d (a guard removed from a
// read loop makes it spin instead of failing).
func within(t *testing.T, d time.Duration, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); fn() }()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("still running after %v", d)
	}
}

func TestWSConnReadHeaderErrorIsReturned(t *testing.T) {
	w, _ := newTestWS(nil)
	done := make(chan error, 1)
	go func() { _, err := w.Read(make([]byte, 4)); done <- err }()
	select {
	case err := <-done:
		if !errors.Is(err, io.EOF) {
			t.Errorf("err = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Read spun on an unreadable header")
	}
}

func TestWSConnReadTruncatedControlFrameIsAnErrorAndGetsNoAnswer(t *testing.T) {
	w, rc := newTestWS([]byte{0x89, 5, 'a', 'b'})
	var err error
	within(t, 10*time.Second, func() { _, err = w.Read(make([]byte, 4)) })
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("err = %v", err)
	}
	if len(rc.wrote) != 0 {
		t.Errorf("a half-read ping was answered: %d frames", len(rc.wrote))
	}
}

func TestWSConnReadPongWriteFailureIsReturned(t *testing.T) {
	w, rc := newTestWS(append(srvFrame(wsOpPing, true, []byte("xy")), srvFrame(wsOpBinary, true, []byte("z"))...))
	rc.failNth = 1
	var n int
	var err error
	within(t, 10*time.Second, func() { n, err = w.Read(make([]byte, 4)) })
	if !errors.Is(err, errInj) {
		t.Errorf("Read = %d, %v; want the pong's write error", n, err)
	}
}

func TestWSConnWrite(t *testing.T) {
	// failure on the first frame
	w, rc := newTestWS(nil)
	rc.failNth = 1
	if n, err := w.Write([]byte("hi")); n != 0 || !errors.Is(err, errInj) {
		t.Errorf("Write = %d, %v", n, err)
	}
	// failure on the second chunk: the first is counted
	w, rc = newTestWS(nil)
	rc.failNth = 2
	if n, err := w.Write(make([]byte, wsWriteChunk+10)); n != wsWriteChunk || !errors.Is(err, errInj) {
		t.Errorf("Write = %d, %v; want %d and the write error", n, err, wsWriteChunk)
	}
	// success: chunks of every length class, masked, reassembling to the input
	in := make([]byte, wsWriteChunk+4464)
	for i := range in {
		in[i] = byte(i * 7)
	}
	w, rc = newTestWS(nil)
	if n, err := w.Write(in); n != len(in) || err != nil {
		t.Fatalf("Write = %d, %v", n, err)
	}
	if len(rc.wrote) != 2 || rc.wrote[0][1]&0x7f != 127 || rc.wrote[1][1]&0x7f != 126 {
		t.Fatalf("frames: %d, length codes %v", len(rc.wrote), len(rc.wrote))
	}
	var got []byte
	for _, b := range rc.wrote {
		f := decodeClientFrame(t, b)
		if f.op != wsOpBinary || !f.fin {
			t.Errorf("frame %+v", f)
		}
		got = append(got, f.payload...)
	}
	if !bytes.Equal(got, in) {
		t.Error("the frames do not reassemble to the input")
	}
	if n, err := w.Write(nil); n != 0 || err != nil || len(rc.wrote) != 2 {
		t.Errorf("an empty Write sent something: %d, %v", n, err)
	}
	// a short payload uses the 7-bit length
	w, rc = newTestWS(nil)
	if _, err := w.Write([]byte("hello")); err != nil || rc.wrote[0][1]&0x7f != 5 {
		t.Errorf("short frame %v, %v", rc.wrote, err)
	}
}

func TestWSWriteFrameFailures(t *testing.T) {
	w, rc := newTestWS(nil)
	rc.failNth = 1
	if err := w.writeFrame(wsOpBinary, []byte("x")); !errors.Is(err, errInj) {
		t.Errorf("a failed write returned %v", err)
	}
	orig := wsRandRead
	t.Cleanup(func() { wsRandRead = orig })
	wsRandRead = func([]byte) error { return errInj }
	w, rc = newTestWS(nil)
	if err := w.writeFrame(wsOpBinary, []byte("x")); !errors.Is(err, errInj) || len(rc.wrote) != 0 {
		t.Errorf("without a mask: err %v, %d frames written", err, len(rc.wrote))
	}
}

// ---- websocket handshake ----------------------------------------------------

// wsRawServer answers each connection with handler after reading the request.
func wsRawServer(t *testing.T, handler func(c net.Conn, req *http.Request)) *url.URL {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				req, err := http.ReadRequest(bufio.NewReader(c))
				if err != nil {
					return
				}
				handler(c, req)
			}()
		}
	}()
	return &url.URL{Scheme: "ws", Host: ln.Addr().String(), Path: "/websockify", RawQuery: "token=SECRETTOKEN"}
}

func wsAccept(req *http.Request) string {
	sum := sha1.Sum([]byte(req.Header.Get("Sec-WebSocket-Key") + wsGUID)) //nolint:gosec
	return base64.StdEncoding.EncodeToString(sum[:])
}

func wsReply(c net.Conn, upgrade, accept, proto string) {
	s := "HTTP/1.1 101 Switching Protocols\r\nUpgrade: " + upgrade + "\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " + accept + "\r\n"
	if proto != "" {
		s += "Sec-WebSocket-Protocol: " + proto + "\r\n"
	}
	_, _ = io.WriteString(c, s+"\r\n")
}

func TestDialWSRefusals(t *testing.T) {
	ctx := context.Background()
	cases := map[string]struct {
		handler func(c net.Conn, req *http.Request)
		want    string
	}{
		"no response":   {func(net.Conn, *http.Request) {}, "read the upgrade response"},
		"wrong accept":  {func(c net.Conn, r *http.Request) { wsReply(c, "websocket", "AAAA", "binary") }, "not a valid websocket handshake"},
		"wrong upgrade": {func(c net.Conn, r *http.Request) { wsReply(c, "h2c", wsAccept(r), "binary") }, "not a valid websocket handshake"},
		"other proto":   {func(c net.Conn, r *http.Request) { wsReply(c, "websocket", wsAccept(r), "chat") }, `subprotocol "chat"`},
		"not upgraded":  {func(c net.Conn, r *http.Request) { _, _ = io.WriteString(c, "HTTP/1.1 403 Forbidden\r\n\r\n") }, "HTTP 403"},
	}
	for name, tc := range cases {
		u := wsRawServer(t, tc.handler)
		_, err := dialCatch(t, ctx, u, "")
		if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "SECRETTOKEN") {
			t.Errorf("%s: err = %v, want %q and no token", name, err, tc.want)
		}
	}
	// connection refused
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	u := &url.URL{Scheme: "ws", Host: ln.Addr().String(), Path: "/", RawQuery: "token=SECRETTOKEN"}
	ln.Close()
	if _, err := dialCatch(t, ctx, u, ""); err == nil || !strings.Contains(err.Error(), "connect to the console proxy") || strings.Contains(err.Error(), "SECRETTOKEN") {
		t.Errorf("refused connection: err = %v", err)
	}
	if _, err := dialCatch(t, ctx, &url.URL{Scheme: "ftp", Host: "x"}, ""); err == nil {
		t.Error("an ftp scheme was accepted")
	}
}

func TestDialWSSendFailureAndNoRandomness(t *testing.T) {
	good := func(c net.Conn, r *http.Request) { wsReply(c, "websocket", wsAccept(r), "binary") }
	u := wsRawServer(t, good)

	origDial := wsDialConn
	t.Cleanup(func() { wsDialConn = origDial })
	wsDialConn = func(ctx context.Context, u *url.URL, addr string) (net.Conn, error) {
		c, err := origDial(ctx, u, addr)
		return deadWriteConn{c}, err
	}
	if _, err := dialCatch(t, context.Background(), u, ""); err == nil || !strings.Contains(err.Error(), "send the upgrade request") || strings.Contains(err.Error(), "SECRETTOKEN") {
		t.Errorf("err = %v", err)
	}
	wsDialConn = origDial

	origRand := wsRandRead
	t.Cleanup(func() { wsRandRead = origRand })
	wsRandRead = func([]byte) error { return errInj }
	if _, err := dialCatch(t, context.Background(), u, ""); !errors.Is(err, errInj) {
		t.Errorf("without a key: err = %v", err)
	}
	wsRandRead = origRand

	got := make(chan *http.Request, 1)
	u = wsRawServer(t, func(c net.Conn, r *http.Request) { got <- r; good(c, r) })
	w, err := dialWS(context.Background(), u, "http://origin.example")
	if err != nil {
		t.Fatalf("a valid handshake failed: %v", err)
	}
	defer w.Close()
	r := <-got
	if r.Header.Get("Sec-WebSocket-Protocol") != "binary" || r.Header.Get("Origin") != "http://origin.example" || r.URL.RawQuery != "token=SECRETTOKEN" || r.Header.Get("Sec-WebSocket-Version") != "13" {
		t.Errorf("request %+v", r)
	}
	if fmt.Sprint(w.remain) != "0" {
		t.Errorf("fresh connection has %d bytes pending", w.remain)
	}
}

type deadWriteConn struct{ net.Conn }

func (deadWriteConn) Write([]byte) (int, error) { return 0, errInj }
