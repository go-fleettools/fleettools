package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/gophercloud/gophercloud/v2"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/remoteconsoles"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/servers"
	"github.com/spf13/cobra"
)

// remoteConsoleVersion is the compute microversion that introduced
// POST /servers/{id}/remote-consoles:
// https://docs.openstack.org/api-ref/compute/#create-remote-console
const remoteConsoleVersion = "2.6"

// rfbHandshakeLimit bounds a proxy that accepts the websocket and then says
// nothing.
var rfbHandshakeLimit = 30 * time.Second

// screenNow is the clock of the timeline; tests replace it.
var screenNow = time.Now

// screenAbs and screenCreate are the file-system seams of the timeline; tests
// replace them to reach failures a real directory cannot be made to produce
// on demand. screenCreate must fail with os.ErrExist when the file exists.
var (
	screenAbs    = filepath.Abs
	screenCreate = func(path string) (io.WriteCloser, error) {
		return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	}
)

// screenStamp renders an elapsed time as t+MM:SS.
func screenStamp(d time.Duration) string {
	s := int(d / time.Second)
	if s < 0 {
		s = 0
	}
	return fmt.Sprintf("t+%02d:%02d", s/60, s%60)
}

// parseConsoleURL turns the noVNC page URL Nova returns into the websocket
// URL and the Origin a browser would send. The token lives in the query, either
// as ?token=… (the page then connects to /websockify) or inside the `path`
// parameter (?path=%3Ftoken%3D…, connecting to that path on the same host).
// Errors never contain the URL.
func parseConsoleURL(raw string) (ws *url.URL, origin string, err error) {
	u, perr := url.Parse(raw)
	if perr != nil || u.Host == "" {
		return nil, "", errors.New("the console URL Nova returned is not an http(s) URL")
	}
	var scheme string
	switch u.Scheme {
	case "http":
		scheme = "ws"
	case "https":
		scheme = "wss"
	default:
		return nil, "", fmt.Errorf("the console URL has scheme %q, not http or https", u.Scheme)
	}
	q := u.Query()
	path, rawq := "/websockify", ""
	if p, ok := q["path"]; ok && len(p) > 0 {
		pp, qq, _ := strings.Cut(strings.TrimPrefix(p[0], "/"), "?")
		path, rawq = "/"+pp, qq
	}
	if rawq == "" {
		if t := q.Get("token"); t != "" {
			rawq = "token=" + url.QueryEscape(t)
		}
	}
	if !strings.Contains(rawq, "token=") {
		return nil, "", errors.New("the console URL carries no token")
	}
	return &url.URL{Scheme: scheme, Host: u.Host, Path: path, RawQuery: rawq}, u.Scheme + "://" + u.Host, nil
}

// checkScreenOutDir refuses a directory under a .git directory, by its own
// path and by the path its existing ancestors resolve to.
func checkScreenOutDir(dir string) (string, error) {
	abs, err := screenAbs(dir)
	if err != nil {
		return "", err
	}
	under := func(p string) bool {
		for _, part := range strings.Split(filepath.ToSlash(p), "/") {
			if part == ".git" {
				return true
			}
		}
		return false
	}
	if under(abs) {
		return "", fmt.Errorf("--out %q is under a .git directory: frames are never written inside a repository's metadata", dir)
	}
	for p := abs; ; p = filepath.Dir(p) {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			if under(r) {
				return "", fmt.Errorf("--out %q resolves under a .git directory", dir)
			}
			break
		}
		if filepath.Dir(p) == p {
			break
		}
	}
	return abs, nil
}

var unsafeNameChars = regexp.MustCompile(`[^A-Za-z0-9._-]`)

type screenOpts struct {
	server, out       string
	interval, timeout time.Duration
}

func screenTimelineCmd(cloud *string) *cobra.Command {
	var o screenOpts
	c := &cobra.Command{
		Use:   "screen-timeline",
		Short: "capture a server's screen (Nova noVNC console, RFB) as PNG frames over time (read-only)",
		Long: `Asks Nova for a noVNC console (compute microversion 2.6), speaks RFB 3.8 over
the console proxy's websocket (security type None: the proxy authenticates by
token) and, every --interval, writes <out>/t+MMSS.png when the screen changed
since the last frame, printing "t+MM:SS  frame <file> <w>x<h>". Status changes
print "t+MM:SS  [status X]"; a dropped connection (a guest reboot) is followed by
a new console token and "t+MM:SS  [reconnect]". t+ counts from the start of this
command. Ends at SHUTOFF, at --timeout or on SIGINT (exit 0). No key or pointer
event is ever sent to the guest. The console token is never printed.

Windows guests boot on VGA, not the serial console, so console-timeline sees
nothing of a Windows boot; this does.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if *cloud == "" {
				return errors.New("--cloud is required")
			}
			if o.server == "" {
				return errors.New("--server is required")
			}
			if o.interval <= 0 || o.timeout <= 0 {
				return errors.New("--interval and --timeout must be positive")
			}
			if o.out != "" {
				if _, err := checkScreenOutDir(o.out); err != nil {
					return err
				}
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
			defer stop()
			return screenTimeline(ctx, *cloud, o, cmd.OutOrStdout())
		},
	}
	f := c.Flags()
	f.StringVar(&o.server, "server", "", "server name or id")
	f.StringVar(&o.out, "out", "", "directory for the frames (default: <user config dir>/osvm/screen-timeline/<server>/<UTC stamp>; never under a .git directory)")
	f.DurationVar(&o.interval, "interval", 10*time.Second, "time between two looks at the screen")
	f.DurationVar(&o.timeout, "timeout", 40*time.Minute, "stop after this long")
	return c
}

// connectScreen is connect with every answer bounded to maxAPIBody and one
// request to requestTimeout (connectBounded also demands block storage, which a
// screen capture does not use).
func connectScreen(ctx context.Context, cloud string) (*clients, error) {
	return connectWith(ctx, cloud, &http.Client{Transport: boundedTransport{http.DefaultTransport}, Timeout: requestTimeout})
}

func screenFindServer(ctx context.Context, c *clients, nameOrID string) (*servers.Server, error) {
	ss, err := collectCapped(ctx, servers.List(c.compute, servers.ListOpts{}), servers.ExtractServers)
	if err != nil {
		return nil, err
	}
	var hit []servers.Server
	for _, s := range ss {
		if s.Name == nameOrID || s.ID == nameOrID {
			hit = append(hit, s)
		}
	}
	if len(hit) != 1 {
		return nil, fmt.Errorf("server %q: want exactly one, got %d", nameOrID, len(hit))
	}
	return &hit[0], nil
}

// screenConn is one live console connection and its RFB session.
type screenConn struct {
	ws     *wsConn
	sess   *rfbSession
	cancel context.CancelFunc
}

func (sc *screenConn) close() {
	sc.cancel()
	_ = sc.ws.Close()
}

// openScreen asks Nova for a console, connects and runs the RFB handshake.
func openScreen(ctx context.Context, c *clients, id string, fb *framebuffer) (*screenConn, error) {
	cc := *c.compute
	cc.Microversion = remoteConsoleVersion
	rc, err := remoteconsoles.Create(ctx, &cc, id, remoteconsoles.CreateOpts{
		Protocol: remoteconsoles.ConsoleProtocolVNC, Type: remoteconsoles.ConsoleTypeNoVNC,
	}).Extract()
	if err != nil {
		return nil, fmt.Errorf("request a noVNC console (needs compute microversion >= %s): %w", remoteConsoleVersion, err)
	}
	wsu, origin, err := parseConsoleURL(rc.URL)
	if err != nil {
		return nil, &errRFBFatal{err.Error()}
	}
	ws, err := dialWS(ctx, wsu, origin)
	if err != nil {
		return nil, err
	}
	cctx, cancel := context.WithCancel(ctx)
	sc := &screenConn{ws: ws, cancel: cancel}
	go func() { <-cctx.Done(); _ = ws.c.Close() }()
	wd := time.AfterFunc(rfbHandshakeLimit, func() { _ = ws.c.Close() })
	sess := &rfbSession{rw: struct {
		io.Reader
		io.Writer
	}{bufio.NewReaderSize(ws, 64<<10), ws}, fb: fb}
	err = sess.handshake()
	wd.Stop()
	if err != nil {
		sc.close()
		return nil, err
	}
	sc.sess = sess
	return sc, nil
}

// frameWriter saves a frame when the screen differs from the last saved one.
type frameWriter struct {
	dir        string
	last       []byte
	lw, lh     int
	start      time.Time
	out        io.Writer
	savedCount int
}

func (fw *frameWriter) save(fb *framebuffer) error {
	pix, w, h := fb.snapshot()
	if pix == nil || (w == fw.lw && h == fw.lh && bytes.Equal(pix, fw.last)) {
		return nil
	}
	el := screenNow().Sub(fw.start)
	secs := max(int(el/time.Second), 0)
	base := fmt.Sprintf("t+%02d%02d", secs/60, secs%60)
	var f io.WriteCloser
	var name string
	for i := 1; ; i++ {
		name = base + ".png"
		if i > 1 {
			name = fmt.Sprintf("%s-%d.png", base, i)
		}
		var err error
		f, err = screenCreate(filepath.Join(fw.dir, name))
		if err == nil {
			break
		}
		if !errors.Is(err, os.ErrExist) || i > 1000 {
			return err
		}
	}
	img := &image.RGBA{Pix: pix, Stride: w * 4, Rect: image.Rect(0, 0, w, h)}
	if err := png.Encode(f, img); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	fw.last, fw.lw, fw.lh = pix, w, h
	fw.savedCount++
	fmt.Fprintf(fw.out, "%s  frame %s %dx%d\n", screenStamp(el), filepath.Join(fw.dir, name), w, h)
	return nil
}

func screenTimeline(ctx context.Context, cloud string, o screenOpts, w io.Writer) error {
	c, err := connectScreen(ctx, cloud)
	if err != nil {
		return err
	}
	srv, err := screenFindServer(ctx, c, o.server)
	if err != nil {
		return err
	}
	dir := o.out
	if dir == "" {
		cfg, err := os.UserConfigDir()
		if err != nil {
			return fmt.Errorf("no default --out: %w", err)
		}
		dir = filepath.Join(cfg, "osvm", "screen-timeline", unsafeNameChars.ReplaceAllString(srv.Name, "_"), screenNow().UTC().Format("20060102T150405Z"))
	}
	if dir, err = checkScreenOutDir(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	start := screenNow()
	fw := &frameWriter{dir: dir, start: start, out: w}
	at := func() string { return screenStamp(screenNow().Sub(start)) }
	ctx, cancel := context.WithTimeout(ctx, o.timeout)
	defer cancel()

	fb := &framebuffer{}
	status := ""
	tick := time.NewTicker(o.interval)
	defer tick.Stop()
	sc, err := openScreen(ctx, c, srv.ID, fb)
	// Nova answers 409 "Instance ... is not ready" while the server is still in
	// BUILD — and the first seconds of a boot are what this command is for, so it
	// waits for the console instead of failing (measured 2026-12-13 on a server
	// GARM had just created). Any other refusal ends the command.
	for err != nil && gophercloud.ResponseCodeIs(err, 409) {
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
		if got, gerr := servers.Get(ctx, c.compute, srv.ID).Extract(); gerr == nil {
			if got.Status != status {
				status = got.Status
				fmt.Fprintf(w, "%s  [status %s]\n", at(), cleanText(status))
			}
			if got.Status == "ERROR" {
				return fmt.Errorf("server ended in status ERROR: %s", got.Fault.Message)
			}
		}
		sc, err = openScreen(ctx, c, srv.ID, fb)
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	for {
		done := make(chan error, 1)
		first := make(chan struct{}, 1)
		var once sync.Once
		go func(sess *rfbSession) {
			done <- sess.serve(func() { once.Do(func() { first <- struct{}{} }) })
		}(sc.sess)

	conn:
		for {
			select {
			case <-ctx.Done():
				sc.close()
				return nil
			case <-first:
				if err := fw.save(fb); err != nil {
					sc.close()
					return err
				}
			case err := <-done:
				sc.close()
				var fatal *errRFBFatal
				if errors.As(err, &fatal) {
					return err
				}
				break conn
			case <-tick.C:
				got, gerr := servers.Get(ctx, c.compute, srv.ID).Extract()
				if gerr == nil {
					if got.Status != status {
						status = got.Status
						fmt.Fprintf(w, "%s  [status %s]\n", at(), cleanText(status))
					}
					if got.Status == "ERROR" {
						sc.close()
						return fmt.Errorf("server ended in status ERROR: %s", got.Fault.Message)
					}
				}
				if err := fw.save(fb); err != nil {
					sc.close()
					return err
				}
				if gerr == nil && got.Status == "SHUTOFF" {
					sc.close()
					return nil
				}
			}
		}

		// The connection dropped (a guest reboot, a proxy restart): a new console
		// token, then a new connection, until --timeout.
		if ctx.Err() != nil {
			return nil
		}
		if err := fw.save(fb); err != nil {
			return err
		}
		fmt.Fprintf(w, "%s  [reconnect]\n", at())
		for {
			select {
			case <-ctx.Done():
				return nil
			case <-tick.C:
			}
			if got, gerr := servers.Get(ctx, c.compute, srv.ID).Extract(); gerr == nil {
				if got.Status != status {
					status = got.Status
					fmt.Fprintf(w, "%s  [status %s]\n", at(), cleanText(status))
				}
				if got.Status == "SHUTOFF" {
					return nil
				}
				if got.Status == "ERROR" {
					return fmt.Errorf("server ended in status ERROR: %s", got.Fault.Message)
				}
			}
			n, err := openScreen(ctx, c, srv.ID, fb)
			if err == nil {
				sc = n
				break
			}
			var fatal *errRFBFatal
			if errors.As(err, &fatal) {
				return err
			}
		}
	}
}
