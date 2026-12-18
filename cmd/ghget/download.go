package main

import (
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/go-fleettools/fleettools/internal/cli"
	"github.com/spf13/cobra"
)

// Exit codes of the download mode (and of a refused redirect in either mode).
const (
	exitRedirect = 6 // redirect refused, without Location, or leaving https
	exitHops     = 7 // more redirect hops than --max-hops
	exitCap      = 8 // the body is larger than --max-bytes
	exitExists   = 9 // --output exists and --force was not given
)

const (
	defaultMaxBytes = 256 << 20
	defaultMaxHops  = 5
	downloadTimeout = 10 * time.Minute
)

// allowLoopbackHTTP lets tests follow a redirect to http://127.0.0.1 (their
// servers are not TLS). It is false in the program; the https-only rule is
// tested with it off.
var allowLoopbackHTTP = false

// closeFile and beforePlace are seams for tests: a failing close, and the
// moment between the copy and the move into place.
var (
	closeFile   = func(f *os.File) error { return f.Close() }
	beforePlace = func() {}
)

func redirectAllowed(u *url.URL) bool {
	if u.Scheme == "https" && u.Host != "" {
		return true
	}
	return allowLoopbackHTTP && u.Scheme == "http" && isTestBase("http://"+u.Host)
}

func redirectExit(format string, a ...any) error {
	return &cli.Exit{Code: exitRedirect, Err: fmt.Errorf(format, a...)}
}

// redirectRefused is the answer to a 3xx in the default mode: the status is
// not a reply, so it is reported by name instead of as "HTTP 302".
func redirectRefused(rd redactor, u string, code int, h http.Header) error {
	if h.Get("Location") == "" {
		return redirectExit("HTTP %d from %s without a Location header: UNREAD", code, rd.s(u))
	}
	return redirectExit("HTTP %d redirect refused (default mode never follows one; the token stays on %s); use --output <file> to download", code, hostOf(u))
}

// hostOf names the host of a URL this program built itself, so it parses.
func hostOf(u string) string {
	p, _ := url.Parse(u)
	return p.Host
}

func existsExit(path string) error {
	return &cli.Exit{Code: exitExists, Err: fmt.Errorf("%s exists: refusing to overwrite (--force allows it)", path)}
}

// download fetches u, following at most o.maxHops redirects, and writes the
// body to o.output atomically. The Authorization header goes only on the
// first request: every redirected request is sent without it.
func download(cmd *cobra.Command, u string, tok string, o opts, rd redactor) error {
	errw := cmd.ErrOrStderr()
	if o.maxBytes <= 0 || o.maxHops < 0 {
		return cli.Unanswerable("--max-bytes must be positive and --max-hops not negative")
	}
	toStdout := o.output == stdoutName
	if _, err := os.Lstat(o.output); !toStdout && err == nil && !o.force {
		return existsExit(o.output)
	}
	c := newClient(downloadTimeout)
	cur := u
	for hop := 0; hop <= o.maxHops; hop++ {
		req, _ := http.NewRequest(http.MethodGet, cur, nil) // cur is a parsed URL
		if hop == 0 {
			req.Header.Set("Authorization", "Bearer "+tok)
			req.Header.Set("Accept", "application/vnd.github+json")
			req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
		}
		req.Header.Set("User-Agent", "ghget")
		resp, err := c.Do(req)
		if err != nil {
			return cli.Unanswerable("GET %s: %s", hostOf(cur), rd.s(err.Error()))
		}
		code := resp.StatusCode
		if code >= 300 && code <= 399 {
			loc := resp.Header.Get("Location")
			resp.Body.Close()
			if loc == "" {
				return redirectExit("HTTP %d from %s without a Location header: UNREAD", code, hostOf(cur))
			}
			base, _ := url.Parse(cur)
			next, _ := base.Parse(loc) // net/http already refused an unparsable Location
			if !redirectAllowed(next) {
				return redirectExit("redirect to %s://%s leaves https: refusing to follow it", next.Scheme, next.Host)
			}
			cur = next.String()
			continue
		}
		defer resp.Body.Close()
		if code < 200 || code > 299 {
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			return statusExit(errw, rd, cur, code, resp.Header, b)
		}
		if toStdout {
			if resp.ContentLength > o.maxBytes {
				return &cli.Exit{Code: exitCap, Err: fmt.Errorf("Content-Length %d is over --max-bytes %d: nothing written to stdout", resp.ContentLength, o.maxBytes)}
			}
			n, err := copyCapped(cmd.OutOrStdout(), resp.Body, o.maxBytes)
			if err != nil {
				return err
			}
			fmt.Fprintf(errw, "ghget: wrote %d bytes to stdout\n", n)
			return nil
		}
		n, err := writeAtomic(o, resp.Body)
		if err != nil {
			return err
		}
		fmt.Fprintf(errw, "ghget: wrote %d bytes to %s\n", n, o.output)
		return nil
	}
	return &cli.Exit{Code: exitHops, Err: fmt.Errorf("more than %d redirect hops: refusing to continue", o.maxHops)}
}

// stdoutName is the --output value that means standard output (POSIX), not a
// file of that name.
const stdoutName = "-"

// copyCapped streams the body to w, at most max bytes. Unlike a file, stdout
// cannot be taken back: bytes already written stay written, so a body over the
// cap exits 8 after exactly max bytes, never more.
func copyCapped(w io.Writer, body io.Reader, max int64) (int64, error) {
	sw := &stickyWriter{w: w}
	n, err := io.Copy(sw, io.LimitReader(body, max))
	if err != nil {
		if sw.err != nil {
			return n, cli.Unanswerable("writing stdout: %v", sw.err)
		}
		return n, cli.Unanswerable("reading the body: %v", err)
	}
	var probe [1]byte
	k, err := io.ReadFull(body, probe[:])
	if k > 0 {
		return n, &cli.Exit{Code: exitCap, Err: fmt.Errorf("body is over --max-bytes %d: output stopped after %d bytes", max, max)}
	}
	if err != nil && err != io.EOF {
		return n, cli.Unanswerable("reading the body: %v", err)
	}
	return n, nil
}

// stickyWriter remembers a write error, to tell it from a read error.
type stickyWriter struct {
	w   io.Writer
	err error
}

func (s *stickyWriter) Write(p []byte) (int, error) {
	n, err := s.w.Write(p)
	if err != nil {
		s.err = err
	}
	return n, err
}

// overReadLimit is how many bytes to read so that a body one byte over max is
// seen to be over. max+1 wraps negative at MaxInt64 (the reader then reads
// nothing: an empty file and exit 0), so MaxInt64 stays as it is: no body can
// be over it.
func overReadLimit(max int64) int64 {
	if max == math.MaxInt64 {
		return max
	}
	return max + 1
}

// writeAtomic copies the body to a temp file beside the output, then moves it
// into place; any error removes the temp file, so no partial file remains.
func writeAtomic(o opts, body io.Reader) (n int64, err error) {
	f, err := os.CreateTemp(filepath.Dir(o.output), ".ghget-*.part")
	if err != nil {
		return 0, cli.Unanswerable("%v", err)
	}
	tmp := f.Name()
	defer func() {
		if err != nil {
			os.Remove(tmp)
		}
	}()
	n, err = io.Copy(f, io.LimitReader(body, overReadLimit(o.maxBytes)))
	if cerr := closeFile(f); err == nil {
		err = cerr
	}
	if err != nil {
		return n, cli.Unanswerable("writing %s: %v", o.output, err)
	}
	if n > o.maxBytes {
		err = &cli.Exit{Code: exitCap, Err: fmt.Errorf("body is over --max-bytes %d: partial file removed", o.maxBytes)}
		return n, err
	}
	beforePlace()
	if o.force {
		if err = os.Rename(tmp, o.output); err != nil {
			return n, cli.Unanswerable("%v", err)
		}
		return n, nil
	}
	// A hard link fails if the name appeared meanwhile: no overwrite race.
	if err = os.Link(tmp, o.output); err != nil {
		if errors.Is(err, os.ErrExist) {
			err = existsExit(o.output)
		} else {
			err = cli.Unanswerable("%v", err)
		}
		return n, err
	}
	os.Remove(tmp)
	return n, nil
}
