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

// backupPath is where --fix keeps the original of path: under the user config
// dir, keyed by the file's absolute path, never in the work tree.
func backupPath(path string) (string, error) {
	abs, err := filepath.Abs(path)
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
func tildeHome(p string) string {
	if h, err := os.UserHomeDir(); err == nil && h != "" && strings.HasPrefix(p, h+string(filepath.Separator)) {
		return "~" + p[len(h):]
	}
	return p
}

// replaceFile replaces path's contents atomically: the new text is written to a
// temporary file in the same directory and renamed over it, so a failure at any
// point leaves the original whole. A symlink is followed, its target replaced.
func replaceFile(path string, data []byte) (err error) {
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	fi, err := os.Stat(target)
	if err != nil {
		return err
	}
	// A read-only file is refused, as an in-place write would have been.
	w, err := os.OpenFile(target, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	w.Close()
	tmp, err := os.CreateTemp(filepath.Dir(target), ".privscan-fix-*.tmp")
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
