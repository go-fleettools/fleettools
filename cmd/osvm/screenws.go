package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // RFC 6455 §4.2.2 mandates SHA-1 for Sec-WebSocket-Accept; not a security use
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// A minimal RFC 6455 client, in-tree because fleettools depends on no
// websocket library and the need is one client that carries a byte stream
// (RFB over noVNC's websockify). It negotiates no extension and no compression,
// so a reserved bit or a masked server frame is a protocol violation.
//
// https://www.rfc-editor.org/rfc/rfc6455 (§4 handshake, §5.2 framing)

const (
	wsGUID         = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
	wsMaxFrame     = 16 << 20 // a server frame longer than this is refused
	wsWriteChunk   = 64 << 10
	wsDialTimeout  = 20 * time.Second
	wsMaxHdrBytes  = 16 << 10
	wsOpContinue   = 0x0
	wsOpText       = 0x1
	wsOpBinary     = 0x2
	wsOpClose      = 0x8
	wsOpPing       = 0x9
	wsOpPong       = 0xA
	wsMaxControlLn = 125
)

// wsConn presents the data frames of a websocket as one byte stream.
type wsConn struct {
	c      net.Conn
	br     *bufio.Reader
	wmu    sync.Mutex
	remain int64       // bytes left in the current data frame
	inMsg  bool        // a fragmented data message is open (RFC 6455 §5.4); Read only
	closed atomic.Bool // Read (the serve goroutine) and Close (the caller) both set it
}

// hdrReader lets at most left bytes through until open is called: the upgrade
// response's header block is a server's, and net/textproto bounds nothing.
type hdrReader struct {
	r       io.Reader
	left    int64
	unbound bool
}

func (h *hdrReader) Read(p []byte) (int, error) {
	if h.unbound {
		return h.r.Read(p)
	}
	if h.left <= 0 {
		return 0, fmt.Errorf("websocket: the upgrade response headers exceed %d bytes", wsMaxHdrBytes)
	}
	if int64(len(p)) > h.left {
		p = p[:h.left]
	}
	n, err := h.r.Read(p)
	h.left -= int64(n)
	return n, err
}

// wsFrameHeader reads one frame header; it never allocates more than the
// bounded payload of a control frame.
type wsFrame struct {
	op     byte
	fin    bool
	length int64
}

func readWSFrameHeader(r io.Reader) (wsFrame, error) {
	var h [2]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return wsFrame{}, err
	}
	f := wsFrame{fin: h[0]&0x80 != 0, op: h[0] & 0x0f}
	if h[0]&0x70 != 0 {
		return wsFrame{}, errors.New("websocket: reserved bits set (no extension was negotiated)")
	}
	if h[1]&0x80 != 0 {
		return wsFrame{}, errors.New("websocket: server frame is masked")
	}
	n := int64(h[1] & 0x7f)
	switch n {
	case 126:
		var b [2]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return wsFrame{}, err
		}
		n = int64(binary.BigEndian.Uint16(b[:]))
	case 127:
		var b [8]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return wsFrame{}, err
		}
		u := binary.BigEndian.Uint64(b[:])
		if u>>63 != 0 { // RFC 6455 §5.2: the most significant bit must be 0
			return wsFrame{}, errors.New("websocket: frame length has its most significant bit set")
		}
		n = int64(u)
	}
	if n > wsMaxFrame {
		return wsFrame{}, fmt.Errorf("websocket: frame of %d bytes exceeds the %d bound", n, wsMaxFrame)
	}
	switch f.op {
	case wsOpClose, wsOpPing, wsOpPong:
		if !f.fin || n > wsMaxControlLn {
			return wsFrame{}, errors.New("websocket: malformed control frame")
		}
	case wsOpContinue, wsOpText, wsOpBinary:
	default:
		return wsFrame{}, fmt.Errorf("websocket: unknown opcode %#x", f.op)
	}
	f.length = n
	return f, nil
}

// Read returns the next bytes of the data frames; a close frame is io.EOF.
func (w *wsConn) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for w.remain == 0 {
		f, err := readWSFrameHeader(w.br)
		if err != nil {
			return 0, err
		}
		switch f.op {
		case wsOpClose:
			w.closed.Store(true)
			_ = w.writeFrame(wsOpClose, nil)
			return 0, io.EOF
		case wsOpPing, wsOpPong:
			buf := make([]byte, f.length)
			if _, err := io.ReadFull(w.br, buf); err != nil {
				return 0, err
			}
			if f.op == wsOpPing {
				if err := w.writeFrame(wsOpPong, buf); err != nil {
					return 0, err
				}
			}
		default:
			// RFC 6455 §5.4: a message is one frame with FIN, or a start frame
			// (text or binary) then continuations, the last with FIN.
			if (f.op == wsOpContinue) != w.inMsg {
				return 0, errors.New("websocket: fragments out of order")
			}
			w.inMsg = !f.fin
			w.remain = f.length
		}
	}
	if int64(len(p)) > w.remain {
		p = p[:w.remain]
	}
	n, err := w.br.Read(p)
	w.remain -= int64(n)
	return n, err
}

// Write sends p as masked binary frames (RFC 6455 §5.3: a client masks).
func (w *wsConn) Write(p []byte) (int, error) {
	sent := 0
	for len(p) > 0 {
		n := min(len(p), wsWriteChunk)
		if err := w.writeFrame(wsOpBinary, p[:n]); err != nil {
			return sent, err
		}
		sent += n
		p = p[n:]
	}
	return sent, nil
}

// wsRandRead fills b with random bytes (frame masks, handshake key); tests
// replace it to reach the failure paths, which crypto/rand no longer has.
var wsRandRead = func(b []byte) error {
	_, err := rand.Read(b)
	return err
}

// wsDialConn opens the transport of a websocket; tests replace it.
var wsDialConn = func(ctx context.Context, u *url.URL, addr string) (net.Conn, error) {
	if u.Scheme == "wss" {
		return (&tls.Dialer{Config: &tls.Config{ServerName: u.Hostname(), MinVersion: tls.VersionTLS12}}).DialContext(ctx, "tcp", addr)
	}
	return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
}

func (w *wsConn) writeFrame(op byte, payload []byte) error {
	var key [4]byte
	if err := wsRandRead(key[:]); err != nil {
		return err
	}
	hdr := []byte{0x80 | op}
	switch n := len(payload); {
	case n < 126:
		hdr = append(hdr, 0x80|byte(n))
	case n <= 0xffff:
		hdr = append(hdr, 0x80|126, byte(n>>8), byte(n))
	default:
		hdr = append(hdr, 0x80|127, 0, 0, 0, 0, byte(n>>24), byte(n>>16), byte(n>>8), byte(n))
	}
	hdr = append(hdr, key[:]...)
	masked := make([]byte, len(payload))
	for i, b := range payload {
		masked[i] = b ^ key[i&3]
	}
	w.wmu.Lock()
	defer w.wmu.Unlock()
	_ = w.c.SetWriteDeadline(time.Now().Add(30 * time.Second))
	if _, err := w.c.Write(append(hdr, masked...)); err != nil {
		return err
	}
	return nil
}

// Close sends a close frame (best effort) and closes the connection.
func (w *wsConn) Close() error {
	if w.closed.CompareAndSwap(false, true) {
		_ = w.writeFrame(wsOpClose, nil)
	}
	return w.c.Close()
}

// headerHasToken says whether a comma-separated header holds token, ignoring
// case (RFC 6455 §4.1: the Connection header must include "Upgrade").
func headerHasToken(h http.Header, name, token string) bool {
	for _, v := range h.Values(name) {
		for _, t := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(t), token) {
				return true
			}
		}
	}
	return false
}

// dialWS opens the websocket at u (ws or wss) with the "binary" subprotocol.
// Errors never carry the URL: its query holds the console token.
func dialWS(ctx context.Context, u *url.URL, origin string) (*wsConn, error) {
	var port string
	switch u.Scheme {
	case "ws":
		port = "80"
	case "wss":
		port = "443"
	default:
		return nil, fmt.Errorf("websocket: scheme %q is neither ws nor wss", u.Scheme)
	}
	addr := u.Host
	if u.Port() == "" {
		addr = net.JoinHostPort(u.Hostname(), port)
	}
	dctx, cancel := context.WithTimeout(ctx, wsDialTimeout)
	defer cancel()
	conn, err := wsDialConn(dctx, u, addr)
	if err != nil {
		return nil, fmt.Errorf("websocket: connect to the console proxy: %w", err)
	}
	if dl, ok := dctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	var kb [16]byte
	if err := wsRandRead(kb[:]); err != nil {
		conn.Close()
		return nil, err
	}
	key := base64.StdEncoding.EncodeToString(kb[:])
	req := &http.Request{
		Method: "GET", URL: &url.URL{Path: u.Path, RawPath: u.RawPath, RawQuery: u.RawQuery},
		Host: u.Host, Header: http.Header{}, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
	}
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Sec-WebSocket-Key", key)
	req.Header.Set("Sec-WebSocket-Version", "13")
	req.Header.Set("Sec-WebSocket-Protocol", "binary")
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	req.Header.Set("User-Agent", "osvm server screen capture")
	if err := req.Write(conn); err != nil {
		conn.Close()
		return nil, fmt.Errorf("websocket: send the upgrade request: %w", err)
	}
	hr := &hdrReader{r: conn, left: wsMaxHdrBytes}
	br := bufio.NewReaderSize(hr, 64<<10)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("websocket: read the upgrade response: %w", err)
	}
	hr.unbound = true // the frames that follow are bounded one by one
	if resp.StatusCode != http.StatusSwitchingProtocols {
		conn.Close()
		return nil, fmt.Errorf("websocket: the console proxy refused the upgrade: HTTP %d", resp.StatusCode)
	}
	sum := sha1.Sum([]byte(key + wsGUID)) //nolint:gosec
	if !strings.EqualFold(resp.Header.Get("Upgrade"), "websocket") || !headerHasToken(resp.Header, "Connection", "upgrade") ||
		resp.Header.Get("Sec-WebSocket-Accept") != base64.StdEncoding.EncodeToString(sum[:]) {
		conn.Close()
		return nil, errors.New("websocket: the upgrade response is not a valid websocket handshake")
	}
	if p := resp.Header.Get("Sec-WebSocket-Protocol"); p != "" && p != "binary" {
		conn.Close()
		return nil, fmt.Errorf("websocket: the proxy chose subprotocol %q, not binary", p)
	}
	_ = conn.SetDeadline(time.Time{})
	return &wsConn{c: conn, br: br}, nil
}
