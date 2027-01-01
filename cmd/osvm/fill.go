package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"

	"github.com/gophercloud/gophercloud/v2"
)

// --user-data-fill puts a credential into the user_data in memory, so it never
// sits in a file with the template. Nothing here may print the value, or
// anything derived from it: errors name the placeholder and the limit only.
//
// https://docs.openstack.org/api-ref/compute/#create-server: user_data "Must be
// Base64 encoded. Restricted to 65535 bytes."

var (
	fillName = regexp.MustCompile(`^[A-Za-z0-9_]+$`)
	// placeholder is the @NAME@ that fillName allows.
	placeholder = regexp.MustCompile(`@[A-Za-z0-9_]+@`)
	// fillBytes is base64, standard or URL alphabet: nothing that can close a
	// quoted string, start a new line or spell another placeholder.
	fillBytes = regexp.MustCompile(`^[A-Za-z0-9+/=_-]+$`)
	// openFill is os.Open, replaced by the tests.
	openFill = os.Open
)

// fillUserData returns data with every @NAME@ of fills replaced by the content
// of its file. data itself is left as it was.
func fillUserData(data []byte, fills []string) ([]byte, error) {
	for _, spec := range fills {
		name, path, ok := strings.Cut(spec, "=")
		// The argument is not echoed: a value typed in place of the file is one.
		if !ok || !fillName.MatchString(name) {
			return nil, errors.New("--user-data-fill: want NAME=FILE, NAME made of letters, digits and _")
		}
		mark := []byte("@" + name + "@")
		if n := bytes.Count(data, mark); n != 1 {
			return nil, fmt.Errorf("--user-data-fill %s: the user data must hold %s exactly once, not %d times", name, mark, n)
		}
		value, err := fillValue(path)
		if err != nil {
			return nil, fmt.Errorf("--user-data-fill %s: %w", name, err)
		}
		data = bytes.Replace(data, mark, value, 1)
	}
	// A value holds no @, so what is left comes from the template: a fill was
	// forgotten, and the server would boot with the placeholder.
	if len(fills) > 0 {
		if left := placeholder.Find(data); left != nil {
			return nil, fmt.Errorf("--user-data-fill: %s is left unfilled in the user data", left)
		}
	}
	if len(data) > maxUserData {
		return nil, fmt.Errorf("--user-data-fill: the filled user data exceeds %d bytes", maxUserData)
	}
	return data, nil
}

// fillValue reads one value from a private regular file, without its last
// newline. Path errors are unwrapped: the path is an argument, and could be the
// value itself, passed by mistake.
func fillValue(path string) ([]byte, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return nil, errors.Unwrap(err)
	}
	if !st.Mode().IsRegular() || st.Mode().Perm()&0o077 != 0 {
		return nil, errors.New("want a regular file, not a symlink, that group and others cannot access")
	}
	f, err := openFill(path)
	if err != nil {
		return nil, errors.Unwrap(err)
	}
	defer func() { _ = f.Close() }()
	if opened, _ := f.Stat(); !os.SameFile(st, opened) {
		return nil, errors.New("the file changed while it was being opened")
	}
	// One byte over the limit is enough for the total check to refuse.
	b, err := io.ReadAll(io.LimitReader(f, maxUserData+1))
	if err != nil {
		return nil, errors.Unwrap(err)
	}
	b = bytes.TrimSuffix(b, []byte("\n"))
	if !fillBytes.Match(b) {
		return nil, errors.New("want a non-empty value of base64 characters only (A-Z a-z 0-9 + / = - _)")
	}
	return b, nil
}

// withheld replaces the error of a create request that carried a filled value:
// Nova's message, and so gophercloud's error, may quote the request.
func withheld(err error) error {
	var code gophercloud.ErrUnexpectedResponseCode
	if errors.As(err, &code) {
		return fmt.Errorf("server: Nova answered HTTP %d; its message is withheld, it may echo the filled user data", code.Actual)
	}
	return errors.New("server: the create request failed; the error is withheld, it may echo the filled user data")
}
