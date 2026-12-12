// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package reviewledger

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// KeyStore yields the MAC key. create is true only in the recording hook.
type KeyStore interface {
	Key(create bool) ([]byte, error)
}

// Service and account name the Keychain item; guard-bash should refuse any
// command that mentions Service.
const (
	Service = "fleettools-reviewledger"
	Account = "hmac-sha256"
)

// Keychain keeps the key in the macOS login keychain.
//
// ⛔ Two facts the design had to bend to. (1) The secret never travels in argv
// or env: it is written through `security -i`, which reads its commands from
// stdin. (2) `-T <exe>` limits the item's ACL to this binary for callers that
// use the Security framework, but this program reads it through /usr/bin/security,
// so the ACL cannot tell this binary from any other caller of `security`. The
// real barrier is guard-bash refusing `security ... fleettools-reviewledger`.
type Keychain struct {
	Exe string // absolute path of the hook binary, for -T
	// Run is the seam tests replace; nil runs /usr/bin/security.
	Run func(stdin string, args ...string) (stdout string, code int, err error)
}

func (k Keychain) run(stdin string, args ...string) (string, int, error) {
	if k.Run != nil {
		return k.Run(stdin, args...)
	}
	cmd := exec.Command(securityBin, args...)
	cmd.Stdin = strings.NewReader(stdin)
	var out bytes.Buffer
	cmd.Stdout = &out
	err := cmd.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return out.String(), ee.ExitCode(), nil
	}
	return out.String(), 0, err
}

// securityBin is the system tool; a test points it at another program.
// It does not exist off macOS, and running it then fails with an error.
var securityBin = "/usr/bin/security"

const notFound = 44 // errSecItemNotFound as security(1) exits

// Key reads the key, creating it when create is set and none exists.
func (k Keychain) Key(create bool) ([]byte, error) {
	out, code, err := k.run("", "find-generic-password", "-s", Service, "-a", Account, "-w")
	if err != nil {
		return nil, err
	}
	if code == 0 {
		return decodeKey(out)
	}
	if code != notFound || !create {
		return nil, fmt.Errorf("keychain: security exited %d: key NOT read", code)
	}
	raw := make([]byte, 32)
	rand.Read(raw) // crypto/rand.Read does not return an error (it aborts the program)
	if strings.ContainsAny(k.Exe, " \t\n\"'\\") || k.Exe == "" {
		return nil, errors.New("keychain: binary path must be absolute and free of spaces and quotes")
	}
	cmd := fmt.Sprintf("add-generic-password -s %s -a %s -w %s -T %s\n", Service, Account, hex.EncodeToString(raw), k.Exe)
	if _, code, err := k.run(cmd, "-i"); err != nil || code != 0 {
		return nil, fmt.Errorf("keychain: add-generic-password failed (status %d, %v)", code, err)
	}
	return raw, nil
}

func decodeKey(out string) ([]byte, error) {
	raw, err := hex.DecodeString(strings.TrimSpace(out))
	if err != nil || len(raw) != 32 {
		return nil, errors.New("keychain: stored key is not 32 bytes of hex")
	}
	return raw, nil
}
