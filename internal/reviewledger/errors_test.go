// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package reviewledger

import (
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

// A read error after a complete JSON value must still refuse.
func TestReadHookErrorAfterValidJSON(t *testing.T) {
	r := io.MultiReader(strings.NewReader("{}"), iotest.ErrReader(errors.New("boom")))
	if _, _, err := ReadHook(r); err == nil {
		t.Fatal("a read error after valid JSON was swallowed")
	}
}

// A failed `security` run that reports status 44 must not create a key.
func TestKeychainRunErrorWithNotFoundDoesNotCreate(t *testing.T) {
	calls := 0
	k := Keychain{Exe: "/bin/x", Run: func(string, ...string) (string, int, error) {
		calls++
		return "", notFound, errors.New("spawn")
	}}
	if _, err := k.Key(true); err == nil || calls != 1 {
		t.Fatalf("err=%v calls=%d", err, calls)
	}
}
