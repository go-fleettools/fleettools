package main

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

// postHandshake builds a session as it is after the handshake: a 16x16 screen.
func postHandshake(in []byte) (*rfbSession, *bytes.Buffer) {
	out := &bytes.Buffer{}
	fb := &framebuffer{}
	fb.resize(16, 16)
	return &rfbSession{rw: struct {
		io.Reader
		io.Writer
	}{&cappedReader{r: bytes.NewReader(in), left: 1000}, &cappedWriter{w: out, left: 1000}}, fb: fb}, out
}

// cappedReader turns the 1000th read after the end of the input into an error
// that is not io.EOF, so a session that carries on after EOF fails instead of
// spinning.
type cappedReader struct {
	r    io.Reader
	left int
}

func (c *cappedReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if err == io.EOF {
		if c.left--; c.left < 0 {
			return 0, errors.New("read cap reached: the session spins at EOF")
		}
	}
	return n, err
}

// cappedWriter refuses writes after left of them, so a session that ignores
// the end of its input fails (and stops) instead of spinning on a buffer.
type cappedWriter struct {
	w    io.Writer
	left int
}

func (c *cappedWriter) Write(p []byte) (int, error) {
	if c.left--; c.left < 0 {
		return 0, errors.New("write cap reached: the session spins")
	}
	return c.w.Write(p)
}

func isFatal(err error) bool {
	var f *errRFBFatal
	return errors.As(err, &f)
}

func TestRFBBoundsAreRefusedBeforeAllocating(t *testing.T) {
	huge := hdrRect(0, 0, 8193, 8193, rfbEncRaw)
	cases := map[string][]byte{
		"too many rectangles": append([]byte{0, 0}, u16(0xffff)...),
		"cut text too long":   append([]byte{3, 0, 0, 0}, u32(rfbMaxCutText+1)...),
		"raw beyond screen":   append(append([]byte{0, 0}, u16(1)...), hdrRect(0, 0, 17, 16, rfbEncRaw)...),
		"raw huge":            append(append([]byte{0, 0}, u16(1)...), huge...),
		"desktop size huge":   append(append([]byte{0, 0}, u16(1)...), hdrRect(0, 0, 8193, 10, rfbEncDesktopSz)...),
		"desktop size zero":   append(append([]byte{0, 0}, u16(1)...), hdrRect(0, 0, 0, 10, rfbEncDesktopSz)...),
		"copyrect outside":    append(append(append([]byte{0, 0}, u16(1)...), hdrRect(10, 10, 10, 10, rfbEncCopyRect)...), append(u16(0), u16(0)...)...),
		"copyrect source out": append(append(append([]byte{0, 0}, u16(1)...), hdrRect(0, 0, 10, 10, rfbEncCopyRect)...), append(u16(10), u16(10)...)...),
		"unknown encoding":    append(append([]byte{0, 0}, u16(1)...), hdrRect(0, 0, 1, 1, 7)...),
		"unknown message":     {200},
	}
	for name, in := range cases {
		s, _ := postHandshake(in)
		_, err := s.readMessage()
		if !isFatal(err) {
			t.Errorf("%s: err = %v, want a fatal refusal", name, err)
		}
	}
	// colour map: 257 entries refused, 2 skipped exactly
	s, _ := postHandshake(append([]byte{1, 0, 0, 0}, u16(rfbMaxColourMap+1)...))
	if _, err := s.readMessage(); !isFatal(err) {
		t.Errorf("colour map: %v", err)
	}
}

func TestRFBTruncatedStreamIsNotFatal(t *testing.T) {
	s, _ := postHandshake(append([]byte{0, 0}, u16(2)...))
	_, err := s.readMessage()
	if err == nil || isFatal(err) {
		t.Fatalf("err = %v, want a plain read error (reconnect)", err)
	}
}

func TestRFBServeAnswersEachUpdate(t *testing.T) {
	in := append(update(rawRect(0, 0, 2, 2, 1, 2, 3)), 2) // update, then bell
	s, out := postHandshake(in)
	n := 0
	var err error
	within(t, 3*time.Second, func() { err = s.serve(func() { n++ }) })
	if !errors.Is(err, io.EOF) || n != 1 {
		t.Fatalf("err %v updates %d", err, n)
	}
	if out.Len() != 10 || out.Bytes()[0] != 3 || out.Bytes()[1] != 1 {
		t.Fatalf("expected one incremental request, got %v", out.Bytes())
	}
}

func TestRFBHandshakeRefusals(t *testing.T) {
	cases := map[string]struct {
		in   []byte
		want string
	}{
		"not rfb":      {[]byte("HTTP/1.1 200 OK\r\n"), "RFB"},
		"no security":  {append([]byte("RFB 003.008\n"), 0, 0, 0, 0, 4, 'n', 'o', 'p', 'e'), "nope"},
		"only vnc":     {append([]byte("RFB 003.008\n"), 1, 2), "2 (VNC Authentication)"},
		"huge screen":  {append(append([]byte("RFB 003.008\n"), 1, 1, 0, 0, 0, 0), serverInit(9000, 10, "x")...), "9000"},
		"huge name":    {append(append([]byte("RFB 003.008\n"), 1, 1, 0, 0, 0, 0), append(append(u16(8), u16(8)...), append(make([]byte, 16), u32(1<<30)...)...)...), "name"},
		"failed reply": {append([]byte("RFB 003.008\n"), 1, 1, 0, 0, 0, 1, 0, 0, 0, 3, 'b', 'a', 'd'), "bad"},
	}
	for name, tc := range cases {
		out := &bytes.Buffer{}
		s := &rfbSession{rw: struct {
			io.Reader
			io.Writer
		}{bytes.NewReader(tc.in), out}, fb: &framebuffer{}}
		err := s.handshake()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
	}
}

func seedMessages() [][]byte {
	return [][]byte{
		update(rawRect(0, 0, 4, 4, 9, 8, 7)),
		update(hdrRect(0, 0, 8, 8, rfbEncDesktopSz)),
		update(append(hdrRect(8, 8, 4, 4, rfbEncCopyRect), append(u16(0), u16(0)...)...)),
		append([]byte{1, 0, 0, 0}, append(u16(1), make([]byte, 6)...)...),
		{2},
		append(append([]byte{3, 0, 0, 0}, u32(2)...), 'h', 'i'),
		{0xff, 0xff, 0xff, 0xff},
	}
}

func FuzzRFBServerMessages(f *testing.F) {
	for _, m := range seedMessages() {
		f.Add(m)
	}
	f.Fuzz(func(t *testing.T, in []byte) {
		s, _ := postHandshake(in)
		_ = s.serve(nil) // must terminate, never panic or allocate beyond the bounds
	})
}

func FuzzRFBHandshake(f *testing.F) {
	f.Add(append([]byte("RFB 003.008\n"), 1, 1, 0, 0, 0, 0))
	f.Add(append(append([]byte("RFB 003.008\n"), 1, 1, 0, 0, 0, 0), serverInit(8, 8, "x")...))
	f.Add([]byte("RFB 003.003\n\x00\x00\x00\x01"))
	f.Fuzz(func(t *testing.T, in []byte) {
		s := &rfbSession{rw: struct {
			io.Reader
			io.Writer
		}{bytes.NewReader(in), io.Discard}, fb: &framebuffer{}}
		_ = s.handshake()
	})
}

func FuzzWSFrameHeader(f *testing.F) {
	f.Add([]byte{0x82, 0x03, 1, 2, 3})
	f.Add([]byte{0x89, 0x00})
	f.Add([]byte{0x82, 0x7f, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff})
	f.Add([]byte{0x82, 0x80, 1, 2, 3, 4})
	f.Fuzz(func(t *testing.T, in []byte) {
		fr, err := readWSFrameHeader(bytes.NewReader(in))
		if err == nil && fr.length > wsMaxFrame {
			t.Fatalf("accepted a %d byte frame", fr.length)
		}
	})
}

func FuzzParseConsoleURL(f *testing.F) {
	f.Add("http://h:6080/vnc_auto.html?path=%3Ftoken%3Dabc")
	f.Add("https://h/vnc_auto.html?token=abc")
	f.Add("http://h/?path=%3Ftoken%3D")
	f.Fuzz(func(t *testing.T, in string) {
		_, _, err := parseConsoleURL(in)
		if err != nil && len(in) > 12 && strings.Contains(err.Error(), in[len(in)-8:]) {
			t.Fatalf("the error echoes the URL: %v", err)
		}
	})
}
