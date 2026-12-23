package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// Exit statuses of winexec itself, sysexits.h. The test's own status is
// returned only when the remote process ran and reported it; anything else
// is one of these, never 0 or 1.
const (
	ExUsage       = 64 // bad flags, a refused argument or host
	ExDataErr     = 65 // a testdata file that cannot be copied faithfully, or too much of it
	ExNoInput     = 66 // the test binary cannot be read
	ExUnavailable = 69 // host unreachable
	ExSoftware    = 70 // the run script failed on the host before the test reported a status
	ExIOErr       = 74 // copy failed, connection lost
	ExTempFail    = 75 // timeout, interrupt
	ExProtocol    = 76 // the remote end did not report a status, or contradicted itself
	ExNoPerm      = 77 // host key or authentication refused
	ExConfig      = 78 // identity or known_hosts unreadable
)

// Failure is an infrastructure failure: no verdict about the test.
type Failure struct {
	Code   int
	Reason string
}

func (f *Failure) Error() string { return f.Reason }

func fail(code int, format string, a ...any) error {
	return &Failure{Code: code, Reason: fmt.Sprintf(format, a...)}
}

// Options is everything a run needs; none of it is a secret.
type Options struct {
	Host        string
	Port        int
	User        string
	Identity    string // private key file, unencrypted
	KnownHosts  string
	AllowRemote bool // a host that is not loopback
	Testdata    string
	Timeout     time.Duration
	MaxBytes    int64
	MaxFiles    int
}

const (
	defaultMaxBytes = 256 << 20
	defaultMaxFiles = 5000
	maxRelBytes     = 200
)

func (o Options) validate() error {
	switch {
	case o.User == "":
		return fail(ExUsage, "--user is required")
	case o.Identity == "":
		return fail(ExUsage, "--identity is required (key authentication only)")
	case o.Port < 1 || o.Port > 65535:
		return fail(ExUsage, "--port %d is not a port", o.Port)
	case o.Timeout <= 0:
		return fail(ExUsage, "--timeout must be positive")
	case o.MaxBytes <= 0 || o.MaxFiles <= 0:
		return fail(ExUsage, "--max-bytes and --max-files must be positive")
	case !o.AllowRemote && !isLoopback(o.Host):
		return fail(ExUsage, "host %q is not loopback: pass --allow-remote-host to run on another host", o.Host)
	}

	return nil
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}

	ip := net.ParseIP(host)

	return ip != nil && ip.IsLoopback()
}

type entry struct {
	local, remote string
	size          int64
}

// reserved are the device names Windows refuses as a file name, with or
// without an extension.
var reserved = regexp.MustCompile(`(?i)^(con|prn|aux|nul|com[0-9]|lpt[0-9])(\..*)?$`)

// checkName refuses a path component that Windows would store as another
// file, or not at all.
func checkName(c string) error {
	switch {
	case c == "" || c == "." || c == "..":
		return fmt.Errorf("component %q", c)
	case strings.ContainsAny(c, "<>:\"|?*\\/") || strings.IndexFunc(c, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0:
		return fmt.Errorf("component %q holds a character Windows refuses", c)
	case strings.HasSuffix(c, ".") || strings.HasSuffix(c, " "):
		return fmt.Errorf("component %q ends with a dot or a space, which Windows strips", c)
	case reserved.MatchString(c):
		return fmt.Errorf("component %q is a reserved device name", c)
	case !utf8.ValidString(c):
		return fmt.Errorf("component %q is not UTF-8", c)
	}

	return nil
}

// entryInfo is a variable so that a test can make the stat of an entry fail,
// which a real file system does only when the file vanishes during the walk.
var entryInfo = func(d fs.DirEntry) (fs.FileInfo, error) { return d.Info() }

// plan lists what is copied: the binary and the testdata tree, bounded.
func plan(bin string, o Options) ([]entry, error) {
	st, err := os.Stat(bin)
	if err != nil || !st.Mode().IsRegular() {
		return nil, fail(ExNoInput, "test binary %q is not a readable regular file", bin)
	}

	files := []entry{{local: bin, remote: "pkg/test.exe", size: st.Size()}}
	total := st.Size()

	root := o.Testdata
	// No testdata directory is fine; anything else that is not a directory
	// (a symbolic link, a file) or cannot be examined is refused, never skipped.
	rst, lerr := os.Lstat(root)

	switch {
	case errors.Is(lerr, fs.ErrNotExist):
	case lerr != nil:
		return nil, fail(ExDataErr, "testdata %q: %v", root, lerr)
	case !rst.IsDir():
		return nil, fail(ExDataErr, "testdata %q is not a directory (a symbolic link or a file is not copied)", root)
	}

	if lerr == nil {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}

			if p == root || d.IsDir() {
				return nil
			}

			if !d.Type().IsRegular() {
				return fmt.Errorf("%s is not a regular file (symbolic links and devices are not copied)", p)
			}

			rel, _ := filepath.Rel(root, p)
			rel = filepath.ToSlash(rel)

			for _, c := range strings.Split(rel, "/") {
				if err := checkName(c); err != nil {
					return fmt.Errorf("%s: %w", p, err)
				}
			}

			if len(rel) > maxRelBytes {
				return fmt.Errorf("%s: path longer than %d bytes", p, maxRelBytes)
			}

			info, err := entryInfo(d)
			if err != nil {
				return err
			}

			total += info.Size()
			if total > o.MaxBytes {
				return fmt.Errorf("more than --max-bytes %d to copy", o.MaxBytes)
			}

			if len(files) >= o.MaxFiles {
				return fmt.Errorf("more than --max-files %d to copy", o.MaxFiles)
			}

			files = append(files, entry{local: p, remote: "pkg/testdata/" + rel, size: info.Size()})

			return nil
		})
		if err != nil {
			return nil, fail(ExDataErr, "testdata: %v", err)
		}
	}

	if total > o.MaxBytes {
		return nil, fail(ExDataErr, "binary and testdata total %d bytes, more than --max-bytes %d", total, o.MaxBytes)
	}

	return files, nil
}

func loadSigner(path string) (ssh.Signer, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fail(ExConfig, "identity file: %v", err)
	}

	s, err := ssh.ParsePrivateKey(b)
	if err != nil {
		var pm *ssh.PassphraseMissingError
		if errors.As(err, &pm) {
			return nil, fail(ExConfig, "identity file %q is encrypted: there is no passphrase option, use a key made for this runner", path)
		}

		return nil, fail(ExConfig, "identity file %q: %v", path, err)
	}

	return s, nil
}

// connect dials, then checks the host key against known_hosts and
// authenticates by key. There is no way to skip either.
func connect(ctx context.Context, o Options, signer ssh.Signer) (*ssh.Client, error) {
	kh := o.KnownHosts
	if kh == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, fail(ExConfig, "known_hosts: no --known-hosts and no home directory: %v", err)
		}

		kh = filepath.Join(home, ".ssh", "known_hosts")
	}

	cb, err := knownhosts.New(kh)
	if err != nil {
		return nil, fail(ExConfig, "known_hosts %q: %v (host key checking cannot be turned off)", kh, err)
	}

	addr := net.JoinHostPort(o.Host, strconv.Itoa(o.Port))

	d := net.Dialer{Timeout: 30 * time.Second}

	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctxFailure(ctx)
		}

		return nil, fail(ExUnavailable, "host %s unreachable: %v", addr, err)
	}

	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))

	cfg := &ssh.ClientConfig{
		User:              o.User,
		Auth:              []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback:   cb,
		HostKeyAlgorithms: hostKeyAlgorithms(cb, addr, conn.RemoteAddr()),
	}

	c, chans, reqs, err := ssh.NewClientConn(conn, addr, cfg)
	if err != nil {
		_ = conn.Close()

		var ke *knownhosts.KeyError

		switch {
		case errors.As(err, &ke) && len(ke.Want) == 0:
			return nil, fail(ExNoPerm, "host key of %s refused: it is not in %s", addr, kh)
		case errors.As(err, &ke):
			return nil, fail(ExNoPerm, "host key of %s refused: it does not match %s", addr, kh)
		case strings.Contains(err.Error(), "unable to authenticate"):
			return nil, fail(ExNoPerm, "authentication refused for %s@%s: %v", o.User, addr, err)
		}

		return nil, fail(ExUnavailable, "ssh handshake with %s failed: %v", addr, err)
	}

	_ = conn.SetDeadline(time.Time{})

	return ssh.NewClient(c, chans, reqs), nil
}

// Seams for the probe key of hostKeyAlgorithms, so a failure of either step
// is testable.
var (
	generateProbeKey = ed25519.GenerateKey
	probeSigner      = func(k any) (ssh.Signer, error) { return ssh.NewSignerFromKey(k) }
)

// hostKeyAlgorithms lists the signature algorithms of the keys known_hosts
// holds for the host, so the client asks the server for one it can verify:
// by default it prefers an algorithm the file may not hold a key for, and the
// handshake then fails on a host that is in known_hosts. nil (the library's
// default) when the host has no key there, so an unknown host is still refused
// by the callback with its own message.
func hostKeyAlgorithms(cb ssh.HostKeyCallback, addr string, remote net.Addr) []string {
	_, priv, err := generateProbeKey(rand.Reader)
	if err != nil {
		return nil
	}

	probe, err := probeSigner(priv)
	if err != nil {
		return nil
	}

	// The probe is never in the file: the callback answers with what it holds.
	var ke *knownhosts.KeyError
	if !errors.As(cb(addr, remote, probe.PublicKey()), &ke) {
		return nil
	}

	var algs []string

	seen := map[string]bool{}
	add := func(a string) {
		if !seen[a] {
			seen[a] = true
			algs = append(algs, a)
		}
	}

	for _, w := range ke.Want {
		// A key of a @cert-authority line is in Want too: the host then
		// presents a certificate, which only such a line can verify. A plain
		// line is asked for its plain algorithm alone: a certificate from
		// an authority the file does not hold would be refused.
		cert := isCALine(w.Filename, w.Line)

		switch t := w.Key.Type(); t {
		case ssh.KeyAlgoRSA:
			if cert {
				add(ssh.CertAlgoRSASHA512v01)
				add(ssh.CertAlgoRSASHA256v01)
			} else {
				add(ssh.KeyAlgoRSASHA512)
				add(ssh.KeyAlgoRSASHA256)
			}
		default:
			if cert {
				if c := certAlgo(t); c != "" {
					add(c)
				}
			} else {
				add(t)
			}
		}
	}

	return algs
}

// certAlgo names the certificate algorithm of a key type, "" for a type with
// none known here.
func certAlgo(keyType string) string {
	switch keyType {
	case ssh.KeyAlgoED25519:
		return ssh.CertAlgoED25519v01
	case ssh.KeyAlgoECDSA256:
		return ssh.CertAlgoECDSA256v01
	case ssh.KeyAlgoECDSA384:
		return ssh.CertAlgoECDSA384v01
	case ssh.KeyAlgoECDSA521:
		return ssh.CertAlgoECDSA521v01
	case ssh.KeyAlgoSKED25519:
		return ssh.CertAlgoSKED25519v01
	case ssh.KeyAlgoSKECDSA256:
		return ssh.CertAlgoSKECDSA256v01
	}

	return ""
}

// isCALine reports whether line number n (1-based) of the known_hosts file is
// a @cert-authority line, read by the library's own parser. Unreadable: not
// a CA line.
func isCALine(file string, n int) bool {
	// A read error leaves no lines, so nothing matches: no guard needed.
	data, _ := os.ReadFile(file)

	for i, line := range bytes.Split(data, []byte("\n")) {
		if i+1 != n {
			continue
		}

		marker, _, _, _, _, err := ssh.ParseKnownHosts(line)

		return err == nil && marker == "cert-authority"
	}

	return false
}

func ctxFailure(ctx context.Context) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fail(ExTempFail, "timeout")
	}

	return fail(ExTempFail, "interrupted")
}

// cleanupBound is the bound of the remote cleanup, the run's own being spent.
// A variable so that a test can shorten it.
var cleanupBound = 60 * time.Second

// gatedWriter stops forwarding once closed, so an abandoned session cannot
// write into the caller's writers after execOnce has returned.
type gatedWriter struct {
	mu     sync.Mutex
	w      io.Writer
	closed bool
}

func (g *gatedWriter) Write(p []byte) (int, error) {
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.closed {
		return len(p), nil
	}

	return g.w.Write(p)
}

func (g *gatedWriter) close() {
	g.mu.Lock()
	g.closed = true
	g.mu.Unlock()
}

// open is a started session, or the reason it did not start.
type open struct {
	s   *ssh.Session
	err error
}

// Seams, so a test can make the host's session step answer with a session
// AND an error.
var (
	newSession  = func(c *ssh.Client) (*ssh.Session, error) { return c.NewSession() }
	openSession = startSession
)

// startSession opens a session and starts cmd in it.
func startSession(c *ssh.Client, cmd string, stdin io.Reader, stdout, stderr io.Writer) open {
	s, err := newSession(c)
	if err != nil {
		return open{err: err}
	}

	s.Stdin, s.Stdout, s.Stderr = stdin, stdout, stderr

	if err := s.Start(cmd); err != nil {
		_ = s.Close()

		return open{err: err}
	}

	return open{s: s}
}

var errNoStatus = errors.New("the remote command ended without an exit status")

// execOnce runs one script in its own session and returns its exit status.
func execOnce(ctx context.Context, c *ssh.Client, script string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	cmd, err := remoteCommand(script)
	if err != nil {
		return 0, err
	}

	gout, gerr := &gatedWriter{w: stdout}, &gatedWriter{w: stderr}

	defer gout.close()
	defer gerr.close()

	// NewSession and Start wait for the host: a host that froze after the
	// handshake answers neither, so they run beside the context.
	started := make(chan open, 1)

	go func() { started <- openSession(c, cmd, stdin, gout, gerr) }()

	var s *ssh.Session

	select {
	case <-ctx.Done():
		go func() {
			if o := <-started; o.s != nil {
				_ = o.s.Close()
			}
		}()

		return 0, ctx.Err()
	case o := <-started:
		if o.err != nil {
			return 0, o.err
		}

		s = o.s
	}

	defer s.Close()

	done := make(chan error, 1)

	go func() { done <- s.Wait() }()

	select {
	case <-ctx.Done():
		// The caller's writers are still in use by the session until Wait
		// returns: close it, and wait (bounded) so none is written to after
		// this function has returned.
		_ = s.Close()

		select {
		case <-done:
		case <-time.After(10 * time.Second):
		}

		return 0, ctx.Err()
	case err := <-done:
		var ee *ssh.ExitError

		var em *ssh.ExitMissingError

		switch {
		case err == nil:
			return 0, nil
		case errors.As(err, &ee) && ee.Signal() == "":
			return ee.ExitStatus(), nil
		case errors.As(err, &ee), errors.As(err, &em):
			return 0, errNoStatus
		}

		return 0, err
	}
}

// lost reports a failed step: a timeout or interrupt, a connection that is
// gone, or one that is up but sent no status.
func lost(ctx context.Context, c *ssh.Client, what string, err error) error {
	if ctx.Err() != nil {
		return ctxFailure(ctx)
	}

	if errors.Is(err, errNoStatus) {
		if _, _, kerr := c.SendRequest("keepalive@openssh.com", true, nil); kerr == nil {
			return fail(ExProtocol, "%s: the host closed the command without an exit status", what)
		}

		return fail(ExIOErr, "%s: connection lost", what)
	}

	return fail(ExIOErr, "%s: %v", what, err)
}

var statusLine = regexp.MustCompile(`^winexec-status (-?[0-9]+|none)$`)

// Run copies bin and the testdata to a fresh directory on the Windows host,
// runs the test there with args, and removes the directory. The result is the
// test's own status when err is nil, otherwise err is a *Failure.
func Run(ctx context.Context, o Options, bin string, args []string, stdout, stderr io.Writer) (int, error) {
	if err := o.validate(); err != nil {
		return failCode(err), err
	}

	for _, a := range args {
		if !utf8.ValidString(a) || strings.ContainsRune(a, 0) {
			err := fail(ExUsage, "an argument is not valid UTF-8 text or holds a NUL")

			return failCode(err), err
		}
	}

	files, err := plan(bin, o)
	if err != nil {
		return failCode(err), err
	}

	signer, err := loadSigner(o.Identity)
	if err != nil {
		return failCode(err), err
	}

	ctx, cancel := context.WithTimeout(ctx, o.Timeout)
	defer cancel()

	c, err := connect(ctx, o, signer)
	if err != nil {
		return failCode(err), err
	}
	defer c.Close()

	code, err := session(ctx, c, o, files, args, stdout, stderr)
	if err != nil {
		return failCode(err), err
	}

	return code, nil
}

func failCode(err error) int {
	var f *Failure
	if errors.As(err, &f) {
		return f.Code
	}

	return ExIOErr
}

// openFile is a variable so that a test can change a file between the plan and
// the copy, which only a concurrent writer does for real.
var openFile = os.Open

// randRead is a variable so that a test can make the source of the random
// directory name fail, which the real one does not do.
var randRead = rand.Read

func session(ctx context.Context, c *ssh.Client, o Options, files []entry, args []string, stdout, stderr io.Writer) (code int, rerr error) {
	var rnd [16]byte
	if _, err := randRead(rnd[:]); err != nil {
		return 0, fail(ExIOErr, "random directory name: %v", err)
	}

	name := "winexec-" + hex.EncodeToString(rnd[:])

	// The directory is removed after every outcome: a failure, a timeout, an
	// interrupt. The cleanup has its own bound, the run's is spent.
	defer func() {
		cctx, cancel := context.WithTimeout(context.Background(), cleanupBound)
		defer cancel()

		st, err := execOnce(cctx, c, cleanupScript(name), nil, io.Discard, io.Discard)
		clean := err == nil && st == 0

		if !clean {
			fmt.Fprintf(stderr, "winexec: warning: remote directory %s may remain (status %d, %v)\n", name, st, err)
		}

		// Say only what happened: an interrupted run reports the cleanup's
		// outcome, which it could not know when the interruption was noticed.
		var f *Failure
		if errors.As(rerr, &f) && f.Code == ExTempFail {
			if clean {
				rerr = fail(ExTempFail, "%s: the remote process was killed and its directory removed", f.Reason)
			} else {
				rerr = fail(ExTempFail, "%s: the remote cleanup did not finish, the remote process and directory %s may remain", f.Reason, name)
			}

			code = ExTempFail
		}
	}()

	if st, err := execOnce(ctx, c, prepareScript(name), nil, io.Discard, stderr); err != nil || st != 0 {
		if err == nil {
			return 0, fail(ExIOErr, "creating the remote directory: status %d", st)
		}

		return 0, lost(ctx, c, "creating the remote directory", err)
	}

	for _, f := range files {
		fh, err := openFile(f.local)
		if err != nil {
			return 0, fail(ExNoInput, "%s: %v", f.local, err)
		}

		// The plan was checked against --max-bytes with these sizes: a file
		// that changed since is refused, and never read past its planned size.
		if fi, serr := fh.Stat(); serr != nil || fi.Size() != f.size {
			fh.Close()

			return 0, fail(ExDataErr, "%s changed size after it was planned (planned %d bytes)", f.local, f.size)
		}

		st, err := execOnce(ctx, c, putScript(name, f.remote, f.size), io.LimitReader(fh, f.size), io.Discard, stderr)

		fh.Close()

		if err != nil {
			return 0, lost(ctx, c, "copying "+f.remote, err)
		}

		if st != 0 {
			return 0, fail(ExIOErr, "copying %s: the host answered status %d", f.remote, st)
		}
	}

	line := []byte(commandLine(args))
	if st, err := execOnce(ctx, c, putScript(name, "args.txt", int64(len(line))), bytes.NewReader(line), io.Discard, stderr); err != nil || st != 0 {
		if err == nil {
			return 0, fail(ExIOErr, "copying the arguments: the host answered status %d", st)
		}

		return 0, lost(ctx, c, "copying the arguments", err)
	}

	st, err := execOnce(ctx, c, runScript(name), nil, stdout, stderr)
	if err != nil {
		return 0, lost(ctx, c, "running the test", err)
	}

	var out bytes.Buffer

	if _, err := execOnce(ctx, c, statusScript(name), nil, &out, stderr); err != nil {
		return 0, lost(ctx, c, "reading the status of the test", err)
	}

	m := statusLine.FindStringSubmatch(strings.TrimSpace(out.String()))
	if m == nil || m[1] == "none" {
		// The run script's own catch exits 70 before the test started or
		// finished: a failure of this program's script on the host.
		if st == ExSoftware {
			return 0, fail(ExSoftware, "the run script failed on the host before the test reported a status (see its message above)")
		}

		return 0, fail(ExProtocol, "the host reported status %d but the test left no status record: it did not run to the end", st)
	}

	rec, _ := strconv.ParseInt(m[1], 10, 64)
	if uint32(rec) != uint32(st) && int64(st) != rec&0xff {
		return 0, fail(ExProtocol, "the host reported status %d but the test recorded %d", st, rec)
	}

	switch {
	case rec >= 0 && rec <= 255:
		if rec != 0 && rec != 1 {
			fmt.Fprintf(stderr, "winexec: the TEST exited with status %d (its own status, not a winexec failure)\n", rec)
		}

		return int(rec), nil
	default:
		fmt.Fprintf(stderr, "winexec: the TEST exited with status %d, outside 0-255: reported as 1\n", rec)

		return 1, nil
	}
}
