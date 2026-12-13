package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// tempFile is what a temporary file must do; it is an interface so a test can
// make each step fail.
type tempFile interface {
	Write([]byte) (int, error)
	Chmod(os.FileMode) error
	Sync() error
	Close() error
	Name() string
}

// Seams for the calls a test makes fail.
var (
	createTemp = func(dir, pattern string) (tempFile, error) { return os.CreateTemp(dir, pattern) }
	absPath    = filepath.Abs
	statFile   = os.Stat
)

// backupPath is where --fix keeps the original of path: under the user config
// dir, keyed by the file's absolute path, never in the work tree.
func backupPath(path string) (string, error) {
	abs, err := absPath(path)
	if err != nil {
		return "", err
	}
	base, err := configDir()
	if err != nil {
		return "", fmt.Errorf("no config home for the backup: %w", err)
	}
	sum := sha256.Sum256([]byte(abs))
	name := hex.EncodeToString(sum[:8]) + "-" + filepath.Base(abs) + backupSuffix
	return filepath.Join(base, "fleettools", "privscan", "backups", name), nil
}

// tildeHome shows the home directory as ~ so the path can be printed in a log.
//
// ⛔ Round 10: both paths are CLEANED first (filepath.Clean), so a doubled
// separator or a `.` component names the same directory as the plain spelling.
// A letter-case variant on a case-insensitive volume is NOT folded (NOT MEASURED).
func tildeHome(p string) string {
	orig := p
	h, err := os.UserHomeDir()
	if err == nil && h != "" {
		h = filepath.Clean(h)
	}
	if h == string(filepath.Separator) {
		h = "" // a home of "/" would turn every absolute path into ~/...
	}
	p = filepath.Clean(p)
	if err == nil && h != "" && strings.HasPrefix(p, h+string(filepath.Separator)) {
		return "~" + p[len(h):]
	}
	return orig
}

// scrub is err's text with the home directory written as "~": an OS error
// carries the path it failed on, and the output of a tool that protects the
// home directory must not print it.
func scrub(err error) string {
	if err == nil {
		return ""
	}
	s := err.Error()
	if h, e := os.UserHomeDir(); e == nil && h != "" && h != string(filepath.Separator) {
		s = strings.ReplaceAll(s, h, "~")
	}
	return s
}

// inPlaceFile is the part of *os.File writeInPlace uses, so a test can fail each
// step on its own.
type inPlaceFile interface {
	Truncate(size int64) error
	WriteAt(p []byte, off int64) (int, error)
	Sync() error
}

// writeInPlace truncates the open file and writes data, then syncs.
func writeInPlace(w inPlaceFile, data []byte) error {
	if err := w.Truncate(0); err != nil {
		return err
	}
	if _, err := w.WriteAt(data, 0); err != nil {
		return err
	}
	return w.Sync()
}

// replaceFile replaces path's contents atomically: the new text is written to a
// temporary file in the same directory and renamed over it, so a failure at any
// point leaves the original whole. A symlink is followed, its target replaced.
func replaceFile(path string, data []byte) (err error) {
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	fi, err := statFile(target)
	if err != nil {
		return err
	}
	// A read-only file is refused, as an in-place write would have been.
	w, err := os.OpenFile(target, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	// ⛔ A file with another hard link is rewritten IN PLACE: a rename over the
	// name would leave the other link holding the original, private text while
	// --fix reports the file fixed. The cost, stated: the write is no longer
	// atomic for such a file (the original is kept in the backup, which --fix
	// writes first).
	if linkCount(fi) > 1 {
		defer w.Close()
		return writeInPlace(w, data)
	}
	w.Close()
	tmp, err := createTemp(filepath.Dir(target), ".privscan-fix-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer func() {
		if err != nil {
			tmp.Close()
			if rerr := removeFile(name); rerr != nil && !os.IsNotExist(rerr) {
				err = errors.Join(err, fmt.Errorf("could not remove %s: %w", name, rerr))
			}
		}
	}()
	if _, err = tmp.Write(data); err != nil {
		return err
	}
	if err = tmp.Chmod(fi.Mode().Perm()); err != nil {
		return err
	}
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	return renameFile(name, target)
}
