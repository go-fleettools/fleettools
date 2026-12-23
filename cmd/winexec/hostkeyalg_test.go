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
