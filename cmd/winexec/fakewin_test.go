package main

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/pem"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"unicode/utf16"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// behaviour scripts what the fake Windows host does.
type behaviour struct {
	runStatus    int
	stdout       string
	stderr       string
	hang         bool // the run never ends by itself
	dropOnRun    bool // the connection dies during the run
	noExit       bool // the run closes without an exit status
	noMarker     bool // the run leaves no status file
	marker       string
	failPut      bool // a put answers status 74
	dropOnPut    bool
	prepareBusy  bool // the directory already exists
	refuseAll    bool // every request is refused
	rejectExec   bool // the exec request itself is refused
	failArgs     bool // the put of the arguments file answers status 74
	dropArgs     bool // the connection dies during the put of the arguments file
	dropStatus   bool // the connection dies when the status is read
	freeze       bool // after the handshake no channel is ever opened
	noExecReply  bool // an exec request is never answered
	rejectChans  bool // every session channel is refused
	strayCert    bool // the host also serves a certificate from an authority known_hosts lacks
	caSigned     bool // the host key is a certificate; known_hosts holds only the CA (@cert-authority)
	extraHostKey bool // the host also holds an ECDSA key, absent from known_hosts
}

// fakeHost is an in-process SSH server speaking just enough of what the
// scripts of this program do.
type fakeHost struct {
	t    *testing.T
	b    behaviour
	ln   net.Listener
	conf *ssh.ServerConfig

	mu       sync.Mutex
	dirs     map[string]bool // name -> still present
	files    map[string][]byte
	cleanups int
	kill     chan struct{}
	killOnce sync.Once
	conns    []ssh.Conn
	runs     int
}

var (
	reName = regexp.MustCompile(`Join-Path \(\[IO\.Path\]::GetTempPath\(\)\) '([^']+)'`)
	reRel  = regexp.MustCompile(`FromBase64String\('([^']+)'\)`)
)

func decodeCommand(cmd string) (string, bool) {
	rest, ok := strings.CutPrefix(cmd, psPrefix)
	if !ok {
		return "", false
	}

	raw, err := base64.StdEncoding.DecodeString(rest)
	if err != nil || len(raw)%2 != 0 {
		return "", false
	}

	u := make([]uint16, len(raw)/2)
	for i := range u {
		u[i] = uint16(raw[2*i]) | uint16(raw[2*i+1])<<8
	}

	return string(utf16.Decode(u)), true
}

type env struct {
	host    *fakeHost
	opts    Options
	bin     string
	keyFile string
	khFile  string
	dir     string
}

func writeKey(t *testing.T, path string, priv ed25519.PrivateKey, pass string) {
	t.Helper()

	var blk *pem.Block

	var err error
	if pass == "" {
		blk, err = ssh.MarshalPrivateKey(priv, "")
	} else {
		blk, err = ssh.MarshalPrivateKeyWithPassphrase(priv, "", []byte(pass))
	}

	if err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, pem.EncodeToMemory(blk), 0o600); err != nil {
		t.Fatal(err)
	}
}

// newEnv starts a fake host and writes a key, a known_hosts and a binary.
func newEnv(t *testing.T, b behaviour) *env {
	t.Helper()

	dir := t.TempDir()

	_, clientPriv, _ := ed25519.GenerateKey(rand.Reader)
	hostPub, hostPriv, _ := ed25519.GenerateKey(rand.Reader)

	clientSigner, _ := ssh.NewSignerFromKey(clientPriv)
	hostSigner, _ := ssh.NewSignerFromKey(hostPriv)
	_ = hostPub

	h := &fakeHost{t: t, b: b, dirs: map[string]bool{}, files: map[string][]byte{}, kill: make(chan struct{})}
	h.conf = &ssh.ServerConfig{
		PublicKeyCallback: func(c ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
			if c.User() == "tester" && string(k.Marshal()) == string(clientSigner.PublicKey().Marshal()) {
				return nil, nil
			}

			return nil, os.ErrPermission
		},
	}
	h.conf.AddHostKey(hostSigner)

	if b.extraHostKey {
		// a second host key the client would rather use, that known_hosts lacks
		ek, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		es, _ := ssh.NewSignerFromKey(ek)
		h.conf.AddHostKey(es)
	}

	var caKey ssh.PublicKey

	if b.caSigned || b.strayCert {
		_, caPriv, _ := ed25519.GenerateKey(rand.Reader)
		caSigner, _ := ssh.NewSignerFromKey(caPriv)
		caKey = caSigner.PublicKey()

		cert := &ssh.Certificate{
			Key: hostSigner.PublicKey(), CertType: ssh.HostCert, ValidPrincipals: []string{"127.0.0.1"},
			ValidAfter: 0, ValidBefore: ssh.CertTimeInfinity,
		}
		if err := cert.SignCert(rand.Reader, caSigner); err != nil {
			t.Fatal(err)
		}

		cs, err := ssh.NewCertSigner(cert, hostSigner)
		if err != nil {
			t.Fatal(err)
		}

		h.conf.AddHostKey(cs)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	h.ln = ln

	go h.serve()
	t.Cleanup(func() {
		ln.Close()
		h.mu.Lock()
		for _, c := range h.conns {
			c.Close()
		}
		h.mu.Unlock()
	})

	port := ln.Addr().(*net.TCPAddr).Port

	e := &env{host: h, dir: dir}
	e.keyFile = filepath.Join(dir, "id")
	writeKey(t, e.keyFile, clientPriv, "")

	e.khFile = filepath.Join(dir, "known_hosts")

	line := knownhosts.Line([]string{net.JoinHostPort("127.0.0.1", strconv.Itoa(port))}, hostSigner.PublicKey())
	if b.caSigned {
		line = "@cert-authority " + knownhosts.Line([]string{net.JoinHostPort("127.0.0.1", strconv.Itoa(port))}, caKey)
	}

	if err := os.WriteFile(e.khFile, []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	e.bin = filepath.Join(dir, "pkg.test")
	if err := os.WriteFile(e.bin, []byte("MZ-fake-test-binary"), 0o700); err != nil {
		t.Fatal(err)
	}

	e.opts = Options{
		Host: "127.0.0.1", Port: port, User: "tester", Identity: e.keyFile, KnownHosts: e.khFile,
		Testdata: filepath.Join(dir, "testdata"), Timeout: 20e9, MaxBytes: 1 << 20, MaxFiles: 100,
	}

	return e
}

func (h *fakeHost) serve() {
	for {
		c, err := h.ln.Accept()
		if err != nil {
			return
		}

		go h.conn(c)
	}
}

func (h *fakeHost) conn(c net.Conn) {
	sc, chans, reqs, err := ssh.NewServerConn(c, h.conf)
	if err != nil {
		c.Close()

		return
	}

	h.mu.Lock()
	h.conns = append(h.conns, sc)
	h.mu.Unlock()

	go func() {
		for r := range reqs {
			if r.WantReply {
				_ = r.Reply(true, nil)
			}
		}
	}()

	if h.b.freeze {
		_ = sc.Wait()

		return
	}

	for nc := range chans {
		if nc.ChannelType() != "session" || h.b.rejectChans {
			_ = nc.Reject(ssh.UnknownChannelType, "no")

			continue
		}

		ch, creqs, err := nc.Accept()
		if err != nil {
			continue
		}

		go h.session(sc, ch, creqs)
	}
}

func (h *fakeHost) session(sc ssh.Conn, ch ssh.Channel, reqs <-chan *ssh.Request) {
	for r := range reqs {
		if r.Type != "exec" {
			_ = r.Reply(false, nil)

			continue
		}

		var p struct{ Cmd string }
		_ = ssh.Unmarshal(r.Payload, &p)

		if h.b.rejectExec {
			_ = r.Reply(false, nil)

			return
		}

		if h.b.noExecReply {
			_ = sc.Wait()

			return
		}

		_ = r.Reply(true, nil)

		script, ok := decodeCommand(p.Cmd)
		if !ok || h.b.refuseAll {
			io.WriteString(ch.Stderr(), "not understood\n")
			h.exit(ch, 1)

			return
		}

		h.handle(sc, ch, script)

		return
	}
}

func (h *fakeHost) exit(ch ssh.Channel, n int) {
	_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{uint32(n)}))
	ch.Close()
}

func (h *fakeHost) handle(sc ssh.Conn, ch ssh.Channel, script string) {
	kind, _, _ := strings.Cut(script, "\n")
	m := reName.FindStringSubmatch(script)

	name := ""
	if m != nil {
		name = m[1]
	}

	switch kind {
	case "# winexec:prepare":
		h.mu.Lock()
		busy := h.b.prepareBusy || h.dirs[name]
		h.dirs[name] = true
		h.mu.Unlock()

		if busy {
			h.exit(ch, 73)

			return
		}

		h.exit(ch, 0)
	case "# winexec:put":
		rel := ""
		if r := reRel.FindStringSubmatch(script); r != nil {
			b, _ := base64.StdEncoding.DecodeString(r[1])
			rel = string(b)
		}

		if h.b.dropOnPut || (h.b.dropArgs && rel == "args.txt") {
			sc.Close()

			return
		}

		data, _ := io.ReadAll(ch)

		if h.b.failPut || (h.b.failArgs && rel == "args.txt") {
			h.exit(ch, 74)

			return
		}

		h.mu.Lock()
		h.files[rel] = data
		h.mu.Unlock()
		h.exit(ch, 0)
	case "# winexec:run":
		h.run(sc, ch)
	case "# winexec:status":
		if h.b.dropStatus {
			sc.Close()

			return
		}

		h.mu.Lock()
		out := "winexec-status none"
		if h.b.marker != "" {
			out = h.b.marker
		} else if !h.b.noMarker {
			out = "winexec-status " + strconv.Itoa(h.b.runStatus)
		}
		h.mu.Unlock()

		io.WriteString(ch, out)
		h.exit(ch, 0)
	case "# winexec:cleanup":
		h.mu.Lock()
		h.cleanups++
		h.dirs[name] = false
		h.mu.Unlock()
		h.killOnce.Do(func() { close(h.kill) })
		h.exit(ch, 0)
	default:
		h.exit(ch, 1)
	}
}

func (h *fakeHost) run(sc ssh.Conn, ch ssh.Channel) {
	h.mu.Lock()
	h.runs++
	h.mu.Unlock()

	io.WriteString(ch, h.b.stdout)
	io.WriteString(ch.Stderr(), h.b.stderr)

	switch {
	case h.b.dropOnRun:
		sc.Close()
	case h.b.hang:
		<-h.kill
		h.exit(ch, 1)
	case h.b.noExit:
		ch.Close()
	default:
		h.exit(ch, h.b.runStatus)
	}
}

func (h *fakeHost) present() int {
	h.mu.Lock()
	defer h.mu.Unlock()

	n := 0

	for _, p := range h.dirs {
		if p {
			n++
		}
	}

	return n
}

func (h *fakeHost) file(rel string) ([]byte, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()

	b, ok := h.files[rel]

	return b, ok
}
