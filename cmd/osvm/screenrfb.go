package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"io"
	"sort"
	"strings"
	"sync"
)

// A minimal RFB (VNC) client for screen capture: RFC 6143 §7.1 (version),
// §7.2 (security, None only), §7.3 (ClientInit/ServerInit), §7.4 (pixel
// format), §7.5 (client messages), §7.6 (server messages), §7.7 Raw and
// CopyRect, §7.8 DesktopSize pseudo-encoding.
// https://www.rfc-editor.org/rfc/rfc6143
//
// Every size a server supplies is bounded before it allocates anything.
const (
	rfbMaxDim         = 8192
	rfbMaxRects       = 16384   // rectangles in one FramebufferUpdate
	rfbMaxResizeBytes = 1 << 30 // screen buffers one connection's DesktopSize may allocate in all
	rfbMaxCutText     = 1 << 20 // ServerCutText
	rfbMaxColourMap   = 256     // SetColourMapEntries count
	rfbMaxName        = 64 << 10
	rfbMaxReason      = 4 << 10
	rfbMaxSecTypes    = 255
	rfbEncRaw         = 0
	rfbEncCopyRect    = 1
	rfbEncDesktopSz   = -223
	rfbSecNone        = 1
	rfbMsgFBUpdate    = 0
	rfbMsgColourMap   = 1
	rfbMsgBell        = 2
	rfbMsgCutText     = 3
	rfbClientVersion  = "RFB 003.008\n"
)

// errRFBFatal marks a refusal that a reconnect cannot cure.
type errRFBFatal struct{ msg string }

func (e *errRFBFatal) Error() string { return e.msg }

func fatalf(format string, a ...any) error { return &errRFBFatal{fmt.Sprintf(format, a...)} }

// framebuffer is the guest screen as RGBA, guarded by mu.
type framebuffer struct {
	mu      sync.Mutex
	img     *image.RGBA
	updates int // FramebufferUpdates applied
}

func (f *framebuffer) resize(w, h int) {
	f.img = image.NewRGBA(image.Rect(0, 0, w, h))
	for i := 3; i < len(f.img.Pix); i += 4 {
		f.img.Pix[i] = 0xff
	}
}

// snapshot copies the pixels and size (nil before the first update).
func (f *framebuffer) snapshot() (pix []byte, w, h int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.updates == 0 || f.img == nil {
		return nil, 0, 0
	}
	b := f.img.Bounds()
	return append([]byte(nil), f.img.Pix...), b.Dx(), b.Dy()
}

// rfbSession is one RFB connection over rw.
type rfbSession struct {
	rw   io.ReadWriter
	fb   *framebuffer
	name string
	rowb []byte
	// resized is the bytes of screen buffers DesktopSize has had allocated on
	// this connection.
	resized int64
}

func readU16(r io.Reader) (int, error) {
	var b [2]byte
	if _, err := io.ReadFull(r, b[:]); err != nil {
		return 0, err
	}
	return int(binary.BigEndian.Uint16(b[:])), nil
}

func readU32(r io.Reader) (uint32, error) {
	var b [4]byte
	if _, err := io.ReadFull(r, b[:]); err != nil {
		return 0, err
	}
	return binary.BigEndian.Uint32(b[:]), nil
}

// readReason reads a u32-prefixed failure reason, bounded, and cleans it.
func readReason(r io.Reader) string {
	n, err := readU32(r)
	if err != nil || n > rfbMaxReason {
		return "(unreadable reason)"
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err != nil {
		return "(unreadable reason)"
	}
	return printableASCII(string(b))
}

// printableASCII keeps printable ASCII only: the text is a server's.
func printableASCII(s string) string {
	var sb strings.Builder
	for _, r := range s {
		if r >= 0x20 && r < 0x7f {
			sb.WriteRune(r)
		}
	}
	return sb.String()
}

var secTypeNames = map[byte]string{1: "None", 2: "VNC Authentication", 5: "RA2", 6: "RA2ne", 16: "Tight", 18: "TLS", 19: "VeNCrypt", 20: "SASL", 21: "MSLogon", 22: "Colin Dean xvp", 30: "Diffie-Hellman", 129: "Tight (unix login)"}

func secTypeList(ts []byte) string {
	var s []string
	for _, t := range ts {
		if n, ok := secTypeNames[t]; ok {
			s = append(s, fmt.Sprintf("%d (%s)", t, n))
		} else {
			s = append(s, fmt.Sprintf("%d", t))
		}
	}
	sort.Strings(s)
	return strings.Join(s, ", ")
}

// handshake runs version, security (None only) and init, then sends
// SetPixelFormat and SetEncodings.
func (s *rfbSession) handshake() error {
	var ver [12]byte
	if _, err := io.ReadFull(s.rw, ver[:]); err != nil {
		return fmt.Errorf("rfb: read the server version: %w", err)
	}
	if !bytes.HasPrefix(ver[:], []byte("RFB 003.")) || ver[11] != '\n' {
		return fatalf("rfb: not an RFB server (version greeting %q)", printableASCII(string(ver[:])))
	}
	minor := string(ver[8:11])
	use := "RFB 003.008\n"
	switch {
	case minor >= "008":
	case minor >= "007":
		use = "RFB 003.007\n"
	case minor >= "003":
		use = "RFB 003.003\n"
	default:
		return fatalf("rfb: server version 3.%s is not supported", minor)
	}
	if _, err := io.WriteString(s.rw, use); err != nil {
		return err
	}
	if use == "RFB 003.003\n" {
		t, err := readU32(s.rw)
		if err != nil {
			return err
		}
		switch t {
		case 0:
			return fatalf("rfb: the server refused the connection: %s", readReason(s.rw))
		case rfbSecNone:
		default:
			return fatalf("rfb: the server demands security type %d; only None (1) is supported", t)
		}
	} else {
		var n [1]byte
		if _, err := io.ReadFull(s.rw, n[:]); err != nil {
			return err
		}
		if n[0] == 0 {
			return fatalf("rfb: the server refused the connection: %s", readReason(s.rw))
		}
		ts := make([]byte, n[0])
		if _, err := io.ReadFull(s.rw, ts); err != nil {
			return err
		}
		if !bytes.Contains(ts, []byte{rfbSecNone}) {
			return fatalf("rfb: the server offers no None security type; it offers: %s (the console proxy should authenticate by token)", secTypeList(ts))
		}
		if _, err := s.rw.Write([]byte{rfbSecNone}); err != nil {
			return err
		}
		if use == "RFB 003.008\n" {
			r, err := readU32(s.rw)
			if err != nil {
				return err
			}
			if r != 0 {
				return fatalf("rfb: security failed: %s", readReason(s.rw))
			}
		}
	}
	if _, err := s.rw.Write([]byte{1}); err != nil { // ClientInit: shared
		return err
	}
	w, err := readU16(s.rw)
	if err != nil {
		return err
	}
	h, err := readU16(s.rw)
	if err != nil {
		return err
	}
	if w == 0 || h == 0 || w > rfbMaxDim || h > rfbMaxDim {
		return fatalf("rfb: the server announces a %dx%d screen (limit %d)", w, h, rfbMaxDim)
	}
	var pf [16]byte
	if _, err := io.ReadFull(s.rw, pf[:]); err != nil {
		return err
	}
	nl, err := readU32(s.rw)
	if err != nil {
		return err
	}
	if nl > rfbMaxName {
		return fatalf("rfb: desktop name of %d bytes exceeds %d", nl, rfbMaxName)
	}
	name := make([]byte, nl)
	if _, err := io.ReadFull(s.rw, name); err != nil {
		return err
	}
	s.name = printableASCII(string(name))
	s.fb.mu.Lock()
	s.fb.resize(w, h)
	s.fb.updates = 0 // a new connection has shown nothing yet
	s.fb.mu.Unlock()

	// SetPixelFormat: 32 bpp, depth 24, little-endian, true colour, 8 bits each,
	// red shift 16, green 8, blue 0, so a pixel is the bytes B G R X.
	spf := []byte{0, 0, 0, 0, 32, 24, 0, 1, 0, 255, 0, 255, 0, 255, 16, 8, 0, 0, 0, 0}
	// SetEncodings: Raw, CopyRect, DesktopSize.
	enc := []byte{2, 0, 0, 3}
	for _, e := range []int32{rfbEncRaw, rfbEncCopyRect, rfbEncDesktopSz} {
		enc = binary.BigEndian.AppendUint32(enc, uint32(e))
	}
	if _, err := s.rw.Write(append(spf, enc...)); err != nil {
		return err
	}
	return s.request(false)
}

// request sends a FramebufferUpdateRequest for the whole screen.
func (s *rfbSession) request(incremental bool) error {
	s.fb.mu.Lock()
	b := s.fb.img.Bounds()
	s.fb.mu.Unlock()
	m := []byte{3, 0}
	if incremental {
		m[1] = 1
	}
	m = binary.BigEndian.AppendUint16(m, 0)
	m = binary.BigEndian.AppendUint16(m, 0)
	m = binary.BigEndian.AppendUint16(m, uint16(b.Dx()))
	m = binary.BigEndian.AppendUint16(m, uint16(b.Dy()))
	_, err := s.rw.Write(m)
	return err
}

// serve reads server messages until an error, asking for the next update after
// each FramebufferUpdate. It returns the error that ended the stream.
func (s *rfbSession) serve(onUpdate func()) error {
	for {
		resized, err := s.readMessage()
		if err != nil {
			return err
		}
		if onUpdate != nil && resized >= 0 {
			onUpdate()
		}
		if resized < 0 { // not an update
			continue
		}
		if err := s.request(resized == 0); err != nil {
			return err
		}
	}
}

// readMessage reads one server message. It returns -1 for a message that is
// not a FramebufferUpdate, 0 for an update, 1 for an update that resized the
// screen (serve then asks for the whole screen, not for the increment).
func (s *rfbSession) readMessage() (int, error) {
	var t [1]byte
	if _, err := io.ReadFull(s.rw, t[:]); err != nil {
		return -1, err
	}
	switch t[0] {
	case rfbMsgFBUpdate:
		return s.readUpdate()
	case rfbMsgColourMap:
		if _, err := io.CopyN(io.Discard, s.rw, 3); err != nil { // pad, first colour
			return -1, err
		}
		n, err := readU16(s.rw)
		if err != nil {
			return -1, err
		}
		if n > rfbMaxColourMap {
			return -1, fatalf("rfb: colour map of %d entries exceeds %d", n, rfbMaxColourMap)
		}
		_, err = io.CopyN(io.Discard, s.rw, int64(n)*6)
		return -1, err
	case rfbMsgBell:
		return -1, nil
	case rfbMsgCutText:
		if _, err := io.CopyN(io.Discard, s.rw, 3); err != nil {
			return -1, err
		}
		n, err := readU32(s.rw)
		if err != nil {
			return -1, err
		}
		if n > rfbMaxCutText {
			return -1, fatalf("rfb: cut text of %d bytes exceeds %d", n, rfbMaxCutText)
		}
		_, err = io.CopyN(io.Discard, s.rw, int64(n))
		return -1, err
	}
	return -1, fatalf("rfb: unknown server message type %d", t[0])
}

// readUpdate applies one FramebufferUpdate. The result is 1 when a DesktopSize
// rectangle changed the screen (the content is gone: ask for all of it), else 0.
func (s *rfbSession) readUpdate() (int, error) {
	if _, err := io.CopyN(io.Discard, s.rw, 1); err != nil {
		return -1, err
	}
	n, err := readU16(s.rw)
	if err != nil {
		return -1, err
	}
	if n > rfbMaxRects {
		return -1, fatalf("rfb: %d rectangles in one update exceeds %d", n, rfbMaxRects)
	}
	res := 0
	for i := 0; i < n; i++ {
		var hd [12]byte
		if _, err := io.ReadFull(s.rw, hd[:]); err != nil {
			return -1, err
		}
		x, y := int(binary.BigEndian.Uint16(hd[0:])), int(binary.BigEndian.Uint16(hd[2:]))
		w, h := int(binary.BigEndian.Uint16(hd[4:])), int(binary.BigEndian.Uint16(hd[6:]))
		enc := int32(binary.BigEndian.Uint32(hd[8:]))
		switch enc {
		case rfbEncDesktopSz:
			if w == 0 || h == 0 || w > rfbMaxDim || h > rfbMaxDim {
				return -1, fatalf("rfb: DesktopSize %dx%d outside 1..%d", w, h, rfbMaxDim)
			}
			// RFC 6143 §7.8.2 sends one new size per update; a second one in
			// the same update only costs an allocation.
			if res == 1 {
				return -1, fatalf("rfb: more than one DesktopSize rectangle in one update")
			}
			s.fb.mu.Lock()
			err := s.resizeBudgeted(w, h)
			s.fb.mu.Unlock()
			if err != nil {
				return -1, err
			}
			res = 1
		case rfbEncRaw:
			if err := s.readRaw(x, y, w, h); err != nil {
				return -1, err
			}
		case rfbEncCopyRect:
			sx, err := readU16(s.rw)
			if err != nil {
				return -1, err
			}
			sy, err := readU16(s.rw)
			if err != nil {
				return -1, err
			}
			if err := s.copyRect(x, y, w, h, sx, sy); err != nil {
				return -1, err
			}
		default:
			return -1, fatalf("rfb: the server used encoding %d, which was not requested", enc)
		}
	}
	s.fb.mu.Lock()
	s.fb.updates++
	s.fb.mu.Unlock()
	return res, nil
}

// resizeBudgeted applies a server's DesktopSize with the lock held. The same
// size is no new buffer. Peak memory of a screen of the largest size: the
// buffer, the copy a snapshot takes, and the frame writer's last frame (3 x 256
// MiB), plus the old buffer while a resize replaces it (4 x in all). The
// buffers a connection may allocate in total are bounded by rfbMaxResizeBytes.
func (s *rfbSession) resizeBudgeted(w, h int) error {
	if s.fb.img != nil && s.fb.img.Bounds().Dx() == w && s.fb.img.Bounds().Dy() == h {
		return nil
	}
	if s.resized += int64(w) * int64(h) * 4; s.resized > rfbMaxResizeBytes {
		return fatalf("rfb: the server resized the screen past %d bytes of buffers", int64(rfbMaxResizeBytes))
	}
	s.fb.resize(w, h)
	return nil
}

func (s *rfbSession) inBounds(x, y, w, h int) bool {
	b := s.fb.img.Bounds()
	return x+w <= b.Dx() && y+h <= b.Dy()
}

// readRaw reads a Raw rectangle row by row: memory stays one row, however
// large the rectangle the server claims.
func (s *rfbSession) readRaw(x, y, w, h int) error {
	s.fb.mu.Lock()
	ok := s.inBounds(x, y, w, h)
	s.fb.mu.Unlock()
	if !ok {
		return fatalf("rfb: Raw rectangle %dx%d at %d,%d is outside the screen", w, h, x, y)
	}
	if cap(s.rowb) < w*4 {
		s.rowb = make([]byte, w*4)
	}
	row := s.rowb[:w*4]
	for r := 0; r < h; r++ {
		if _, err := io.ReadFull(s.rw, row); err != nil {
			return err
		}
		s.fb.mu.Lock()
		if s.fb.img == nil || !s.inBounds(x, y, w, h) { // never: the screen only changes in this goroutine
			s.fb.mu.Unlock()
			return errors.New("rfb: screen changed under a rectangle")
		}
		off := s.fb.img.PixOffset(x, y+r)
		dst := s.fb.img.Pix[off : off+w*4]
		for i := 0; i < w; i++ {
			dst[i*4], dst[i*4+1], dst[i*4+2], dst[i*4+3] = row[i*4+2], row[i*4+1], row[i*4], 0xff
		}
		s.fb.mu.Unlock()
	}
	return nil
}

func (s *rfbSession) copyRect(x, y, w, h, sx, sy int) error {
	s.fb.mu.Lock()
	defer s.fb.mu.Unlock()
	if !s.inBounds(x, y, w, h) || !s.inBounds(sx, sy, w, h) {
		return fatalf("rfb: CopyRect %dx%d from %d,%d to %d,%d is outside the screen", w, h, sx, sy, x, y)
	}
	img := s.fb.img
	// Rows are moved in the order that never reads a row already overwritten
	// (bottom-up when the source is above the destination); copy itself handles
	// the overlap within one row.
	move := func(r int) {
		so, do := img.PixOffset(sx, sy+r), img.PixOffset(x, y+r)
		copy(img.Pix[do:do+w*4], img.Pix[so:so+w*4])
	}
	if sy < y {
		for r := h - 1; r >= 0; r-- {
			move(r)
		}
	} else {
		for r := 0; r < h; r++ {
			move(r)
		}
	}
	return nil
}
