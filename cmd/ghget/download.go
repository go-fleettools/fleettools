package main

import (
	"errors"
	"fmt"
	"io"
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
	loc := h.Get("Location")
	if loc == "" {
		return redirectExit("HTTP %d from %s without a Location header: UNREAD", code, rd.s(u))
	}
	return redirectExit("HTTP %d redirect refused (default mode never follows one; the token stays on %s); use --output <file> to download", code, hostOf(u))
}

func hostOf(u string) string {
	if p, err := url.Parse(u); err == nil {
		return p.Host
	}
	return "the API host"
}

// download fetches u, following at most o.maxHops redirects, and writes the
// body to o.output atomically. The Authorization header goes only on the
// first request: every redirected request is sent without it.
func download(cmd *cobra.Command, u string, tok string, o opts, rd redactor) error {
	errw := cmd.ErrOrStderr()
	if o.maxBytes <= 0 || o.maxHops < 0 {
		return cli.Unanswerable("--max-bytes must be positive and --max-hops not negative")
	}
	if !o.force {
		if _, err := os.Lstat(o.output); err == nil {
			return &cli.Exit{Code: exitExists, Err: fmt.Errorf("%s exists: refusing to overwrite (--force allows it)", o.output)}
		}
	}
	c := newClient(downloadTimeout)
	cur := u
	for hop := 0; ; hop++ {
		req, err := http.NewRequest(http.MethodGet, cur, nil)
		if err != nil {
			return cli.Unanswerable("%s", rd.s(err.Error()))
		}
		if hop == 0 {
			req.Header.Set("Authorization", "Bearer "+tok)
			req.Header.Set("Accept", "application/vnd.github+json")
			req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
		}
		req.Header.Set("User-Agent", "ghget")
		resp, err := c.Do(req)
		if err != nil {
			return cli.Unanswerable("GET %s: %s", rd.s(hostOf(cur)), rd.s(err.Error()))
		}
		code := resp.StatusCode
		switch {
		case code >= 300 && code <= 399:
			loc := resp.Header.Get("Location")
			resp.Body.Close()
			if loc == "" {
				return redirectExit("HTTP %d from %s without a Location header: UNREAD", code, hostOf(cur))
			}
			if hop >= o.maxHops {
				return &cli.Exit{Code: exitHops, Err: fmt.Errorf("more than %d redirect hops: refusing to continue", o.maxHops)}
			}
			base, _ := url.Parse(cur)
			next, err := base.Parse(loc)
			if err != nil {
				return redirectExit("redirect Location is not a URL: %v", err)
			}
			if !redirectAllowed(next) {
				return redirectExit("redirect to %s://%s leaves https: refusing to follow it", next.Scheme, next.Host)
			}
			cur = next.String()
			continue
		case code < 200 || code > 299:
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			return statusExit(errw, rd, cur, code, resp.Header, b)
		}
		defer resp.Body.Close()
		n, err := writeAtomic(o, resp)
		if err != nil {
			return err
		}
		fmt.Fprintf(errw, "ghget: wrote %d bytes to %s\n", n, o.output)
		return nil
	}
}

// writeAtomic copies the body to a temp file beside the output, then moves it
// into place; any error removes the temp file, so no partial file remains.
func writeAtomic(o opts, resp *http.Response) (n int64, err error) {
	if resp.ContentLength > o.maxBytes {
		return 0, &cli.Exit{Code: exitCap, Err: fmt.Errorf("Content-Length %d is over --max-bytes %d", resp.ContentLength, o.maxBytes)}
	}
	dir := filepath.Dir(o.output)
	f, err := os.CreateTemp(dir, ".ghget-*.part")
	if err != nil {
		return 0, cli.Unanswerable("%v", err)
	}
	tmp := f.Name()
	defer func() {
		f.Close()
		if err != nil {
			os.Remove(tmp)
		}
	}()
	n, err = io.Copy(f, io.LimitReader(resp.Body, o.maxBytes+1))
	if err != nil {
		return n, cli.Unanswerable("reading the body: %v", err)
	}
	if n > o.maxBytes {
		return n, &cli.Exit{Code: exitCap, Err: fmt.Errorf("body is over --max-bytes %d: partial file removed", o.maxBytes)}
	}
	if err = f.Chmod(0o644); err != nil {
		return n, cli.Unanswerable("%v", err)
	}
	if err = f.Close(); err != nil {
		return n, cli.Unanswerable("%v", err)
	}
	if o.force {
		err = os.Rename(tmp, o.output)
	} else {
		// A hard link fails if the name appeared meanwhile: no overwrite race.
		if err = os.Link(tmp, o.output); err == nil {
			os.Remove(tmp)
		} else if errors.Is(err, os.ErrExist) {
			err = &cli.Exit{Code: exitExists, Err: fmt.Errorf("%s exists: refusing to overwrite (--force allows it)", o.output)}
			return n, err
		}
	}
	if err != nil {
		if _, ok := err.(*cli.Exit); !ok {
			err = cli.Unanswerable("%v", err)
		}
		return n, err
	}
	return n, nil
}
