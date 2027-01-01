package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/gophercloud/gophercloud/v2"
)

// --user-data-fill puts a credential into the user_data in memory, so it never
// sits in a file with the template. Nothing here may print the value, or
// anything derived from it: errors name the placeholder and the limit only,
// and no message is built from the filled bytes.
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
	// openFill opens a value file, fillUID is the user it must belong to; both
	// are replaced by the tests.
	openFill = func(path string) (*os.File, error) { return os.OpenFile(path, os.O_RDONLY|fillOpenFlags, 0) }
	fillUID  = os.Geteuid
)

// fill is one --user-data-fill: its mark, and where the template holds it.
type fill struct {
	name, path string
	mark       []byte
	at         int
}

// fillUserData returns data with every @NAME@ of fills replaced by the content
// of its file. data itself is left as it was. The template alone is searched,
// and it is checked whole before any value is read.
func fillUserData(data []byte, fills []string) ([]byte, error) {
	if len(fills) == 0 {
		return data, nil
	}
	var marks []fill
	for _, spec := range fills {
		name, path, ok := strings.Cut(spec, "=")
		// The argument is not echoed: a value typed in place of the file is one.
		if !ok || !fillName.MatchString(name) {
			return nil, errors.New("--user-data-fill: want NAME=FILE, NAME made of letters, digits and _")
		}
		// A padded base64 value cuts at its first = into a NAME and no FILE.
		if strings.Trim(path, "=") == "" {
			return nil, errors.New("--user-data-fill: want NAME=FILE, NAME made of letters, digits and _")
		}
		mark := []byte("@" + name + "@")
		if n := bytes.Count(data, mark); n != 1 {
			return nil, fmt.Errorf("--user-data-fill %s: the user data must hold %s exactly once, not %d times", name, mark, n)
		}
		marks = append(marks, fill{name: name, path: path, mark: mark, at: bytes.Index(data, mark)})
	}
	slices.SortFunc(marks, func(a, b fill) int { return a.at - b.at })

	// between[i] is the template before marks[i], and the last one its end.
	var between [][]byte
	end := 0
	for _, m := range marks {
		if m.at < end {
			return nil, fmt.Errorf("--user-data-fill %s: its placeholder overlaps another one, or is given twice", m.name)
		}
		between = append(between, data[end:m.at])
		end = m.at + len(m.mark)
	}
	between = append(between, data[end:])
	for _, part := range between {
		if left := placeholder.Find(part); left != nil {
			return nil, fmt.Errorf("--user-data-fill: %s is left unfilled in the user data", left)
		}
	}

	var out []byte
	for i, m := range marks {
		value, err := fillValue(m.path)
		if err != nil {
			return nil, fmt.Errorf("--user-data-fill %s: %w", m.name, err)
		}
		// A value is never empty: this is a failure that carried no cause.
		if value == nil {
			return nil, fmt.Errorf("--user-data-fill %s: cannot read the value file", m.name)
		}
		out = append(append(out, between[i]...), value...)
	}
	data = append(out, between[len(marks)]...)
	if len(data) > maxUserData {
		return nil, fmt.Errorf("--user-data-fill: the filled user data exceeds %d bytes", maxUserData)
	}
	return data, nil
}

// fillValue reads one value from a private regular file of this user, without
// its last newline. The file is judged again once open: the name may have been
// given to another one since. Path errors are unwrapped: the path is an
// argument, and could be the value itself, passed by mistake. An error that
// wraps nothing unwraps to nil, so the caller refuses a nil value too.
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
	opened, err := f.Stat()
	if err != nil {
		return nil, errors.Unwrap(err)
	}
	if !os.SameFile(st, opened) {
		return nil, errors.New("the file changed while it was being opened")
	}
	if !opened.Mode().IsRegular() || opened.Mode().Perm()&0o077 != 0 {
		return nil, errors.New("the opened file is not a regular file that group and others cannot access")
	}
	if !ownedBy(opened, fillUID()) {
		return nil, errors.New("the file belongs to another user")
	}
	if opened.Size() > maxUserData+1 {
		return nil, fmt.Errorf("the file exceeds %d bytes", maxUserData)
	}
	// The file can grow after Stat: the total check refuses what is over.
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
