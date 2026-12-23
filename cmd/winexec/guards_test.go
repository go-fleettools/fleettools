package main

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"io"
	"net"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// A host that refuses the session channel fails the run with its own error,
// at once: neither a hang nor a timeout.
func TestSessionRefusedByHostFailsTheRun(t *testing.T) {
	e := newEnv(t, behaviour{rejectChans: true})

	code, err, _, _ := runEnv(t, e)
	if err == nil || code == 0 {
		t.Fatalf("code %d err %v", code, err)
	}

	if strings.Contains(err.Error(), "timeout") {
		t.Fatalf("a refusal reported as a timeout: %v", err)
	}
}

// The probe key of hostKeyAlgorithms: when either step fails the answer is
// the library's default (nil), even if the step also returned a usable value.
func TestHostKeyAlgorithmsProbeFailures(t *testing.T) {
	remote := &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 22}
	boom := errors.New("boom")

	t.Run("generate", func(t *testing.T) {
		old := generateProbeKey
		t.Cleanup(func() { generateProbeKey = old })

		generateProbeKey = func(r io.Reader) (ed25519.PublicKey, ed25519.PrivateKey, error) {
			pub, priv, _ := ed25519.GenerateKey(r)

			return pub, priv, boom
		}

		callbackCalled := false
		cb2 := ssh.HostKeyCallback(func(string, net.Addr, ssh.PublicKey) error {
			callbackCalled = true

			return &knownhosts.KeyError{Want: []knownhosts.KnownKey{}}
		})

		if a := hostKeyAlgorithms(cb2, "127.0.0.1:22", remote); a != nil || callbackCalled {
			t.Fatalf("%v called %v", a, callbackCalled)
		}
	})

	t.Run("signer", func(t *testing.T) {
		old := probeSigner
		t.Cleanup(func() { probeSigner = old })

		probeSigner = func(k any) (ssh.Signer, error) {
			s, _ := ssh.NewSignerFromKey(k)

			return s, boom
		}

		called := false
		cb2 := ssh.HostKeyCallback(func(string, net.Addr, ssh.PublicKey) error {
			called = true

			return &knownhosts.KeyError{}
		})

		if a := hostKeyAlgorithms(cb2, "127.0.0.1:22", remote); a != nil || called {
			t.Fatalf("%v called %v", a, called)
		}
	})
}

// After close a late write from the abandoned session reaches nobody.
func TestGatedWriterDropsWritesAfterClose(t *testing.T) {
	var buf bytes.Buffer

	g := &gatedWriter{w: &buf}

	if n, err := g.Write([]byte("a")); n != 1 || err != nil {
		t.Fatalf("%d %v", n, err)
	}

	g.close()

	if n, err := g.Write([]byte("bcd")); n != 3 || err != nil {
		t.Fatalf("%d %v", n, err)
	}

	if buf.String() != "a" {
		t.Fatalf("%q", buf.String())
	}
}
