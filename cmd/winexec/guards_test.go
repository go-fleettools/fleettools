package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"io"
	"net"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// An opened session that carries an error is a failure, not a session to wait
// on. First of the file: with the guard removed the test below crashes, and
// -failfast must stop at this assertion.
func TestOpenWithSessionAndErrorIsAFailure(t *testing.T) {
	e := newEnv(t, behaviour{stdout: "ran\n"})
	c := clientOf(t, e)
	boom := errors.New("open failed")

	old := openSession
	openSession = func(c *ssh.Client, cmd string, in io.Reader, out, errw io.Writer) open {
		o := startSession(c, cmd, in, out, errw)
		o.err = boom

		return o
	}

	t.Cleanup(func() { openSession = old })

	var out bytes.Buffer

	code, err := execOnce(context.Background(), c, "echo hi", nil, &out, &out)
	if !errors.Is(err, boom) || code != 0 {
		t.Fatalf("code %d err %v", code, err)
	}
}

// A host's session step that answers with a session AND an error is a
// failure: the error is returned and the command never runs.
func TestStartSessionErrorWithSessionIsAFailure(t *testing.T) {
	e := newEnv(t, behaviour{stdout: "ran\n"})
	c := clientOf(t, e)
	boom := errors.New("session step failed")

	old := newSession
	newSession = func(c *ssh.Client) (*ssh.Session, error) {
		s, err := c.NewSession()
		if err != nil {
			return nil, err
		}

		return s, boom
	}

	t.Cleanup(func() { newSession = old })

	var out bytes.Buffer

	code, err := execOnce(context.Background(), c, "echo hi", nil, &out, &out)
	if !errors.Is(err, boom) || code != 0 || out.Len() != 0 {
		t.Fatalf("code %d err %v out %q", code, err, out.String())
	}
}

// A host that refuses the session channel fails the run with its own error,
// at once: neither a hang nor a timeout. (After the seam tests above: with the
// guards removed this one crashes, and -failfast must stop at an assertion.)
func TestSessionRefusedByHostFailsTheRun(t *testing.T) {
	e := newEnv(t, behaviour{rejectChans: true})

	code, err, _, _ := runEnv(t, e)
	wantFail(t, code, err, ExIOErr, "")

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
