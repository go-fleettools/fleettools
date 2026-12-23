package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"net"
	"os"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// The host holds an ECDSA key the client prefers, but known_hosts lists only
// its Ed25519 key: the handshake must ask for the algorithm that can verify.
func TestHostWithAKeyKnownHostsLacksStillConnects(t *testing.T) {
	e := newEnv(t, behaviour{extraHostKey: true, stdout: "ok\n"})

	code, err, out, _ := runEnv(t, e)
	if err != nil || code != 0 || out != "ok\n" {
		t.Fatalf("code %d err %v out %q", code, err, out)
	}
}

// known_hosts holds only a @cert-authority key: the host presents a
// certificate signed by it, and the client must ask for the certificate
// algorithm.
func TestCASignedHostStillConnects(t *testing.T) {
	e := newEnv(t, behaviour{caSigned: true, stdout: "ok\n"})

	code, err, out, _ := runEnv(t, e)
	if err != nil || code != 0 || out != "ok\n" {
		t.Fatalf("code %d err %v out %q", code, err, out)
	}
}

// The host is pinned by its plain key and also serves a certificate from an
// authority the file does not hold: the plain algorithm must be negotiated.
func TestStrayCertWithPlainKnownHostsStillConnects(t *testing.T) {
	e := newEnv(t, behaviour{strayCert: true, stdout: "ok\n"})

	code, err, out, _ := runEnv(t, e)
	if err != nil || code != 0 || out != "ok\n" {
		t.Fatalf("code %d err %v out %q", code, err, out)
	}
}

// A mixed file: each line gives the algorithms of its own kind.
func TestHostKeyAlgorithmsMixedFile(t *testing.T) {
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	edKey, _ := ssh.NewPublicKey(pub)

	pub2, _, _ := ed25519.GenerateKey(rand.Reader)
	caKey, _ := ssh.NewPublicKey(pub2)

	rk, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}

	rsaCA, _ := ssh.NewPublicKey(&rk.PublicKey)

	h := []string{"[127.0.0.1]:2222"}
	content := knownhosts.Line(h, edKey) + "\n# c\n@cert-authority " + knownhosts.Line(h, caKey) +
		"\n@cert-authority " + knownhosts.Line(h, rsaCA) + "\n"

	path := t.TempDir() + "/kh"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	cb, err := knownhosts.New(path)
	if err != nil {
		t.Fatal(err)
	}

	got := strings.Join(hostKeyAlgorithms(cb, "127.0.0.1:2222", &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 2222}), ",")
	if got != "ssh-ed25519,ssh-ed25519-cert-v01@openssh.com,rsa-sha2-512-cert-v01@openssh.com,rsa-sha2-256-cert-v01@openssh.com" {
		t.Fatalf("%q", got)
	}
}

func TestIsCALine(t *testing.T) {
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	k, _ := ssh.NewPublicKey(pub)
	h := []string{"h"}

	path := t.TempDir() + "/kh"
	if err := os.WriteFile(path, []byte(knownhosts.Line(h, k)+"\n@cert-authority "+knownhosts.Line(h, k)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	for n, want := range map[int]bool{-1: false, 0: false, 1: false, 2: true, 3: false, 4: false, 99: false} {
		if got := isCALine(path, n); got != want {
			t.Errorf("line %d: %v", n, got)
		}
	}

	if isCALine(path+"-missing", 1) {
		t.Error("a missing file has a CA line")
	}
}

func TestCertAlgo(t *testing.T) {
	if certAlgo("sk-ssh-ed25519@openssh.com") != "sk-ssh-ed25519-cert-v01@openssh.com" ||
		certAlgo("ecdsa-sha2-nistp384") != "ecdsa-sha2-nistp384-cert-v01@openssh.com" ||
		certAlgo("ssh-dss") != "" {
		t.Fatal("wrong certificate algorithm")
	}
}

func TestHostKeyAlgorithmsFromKnownHosts(t *testing.T) {
	dir := t.TempDir()

	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	edKey, _ := ssh.NewPublicKey(pub)

	rk, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}

	rsaKey, _ := ssh.NewPublicKey(&rk.PublicKey)

	path := dir + "/kh"
	content := knownhosts.Line([]string{"[127.0.0.1]:2222"}, edKey) + "\n" + knownhosts.Line([]string{"[127.0.0.1]:2222"}, rsaKey) + "\n"

	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	cb, err := knownhosts.New(path)
	if err != nil {
		t.Fatal(err)
	}

	remote := &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 2222}

	got := strings.Join(hostKeyAlgorithms(cb, "127.0.0.1:2222", remote), ",")
	if got != "ssh-ed25519,rsa-sha2-512,rsa-sha2-256" {
		t.Fatalf("%q", got)
	}

	// an unknown host: the library's default
	if a := hostKeyAlgorithms(cb, "192.0.2.9:22", &net.TCPAddr{IP: net.ParseIP("192.0.2.9"), Port: 22}); a != nil {
		t.Fatalf("%v", a)
	}
}
