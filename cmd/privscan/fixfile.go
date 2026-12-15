package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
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
	h, err := os.UserHomeDir()
	if err != nil || h == "" {
		return p
	}
	c, hc := filepath.Clean(p), filepath.Clean(h)
	if hc == string(filepath.Separator) {
		return p // a home of "/" would turn every absolute path into ~/...
	}
	pre := hc + string(filepath.Separator)
	if strings.HasPrefix(c, pre) {
		return "~" + c[len(hc):]
	}
	if c == hc {
		return "~" // the home itself
	}
	// ⛔ A path that starts with the home but climbs out of it (~/../bob/x) no
	// longer matches once cleaned, and printing it as typed would name the account.
	// Round 13: ONE lexical walk of the path (linear, not a Clean per separator)
	// finds every point where the path is the home again, whatever the spelling
	// (`//`, `/./`, a leading `//`, a climb back into the home), and the LAST one
	// wins, so what follows the `~` never spells the home a second time.
	if i := lastHomeEnd(p, hc); i >= 0 {
		return "~" + p[i:]
	}
	return p
}

// isSep reports whether b separates path components: the OS separator, and `/`.
func isSep(b byte) bool { return b == '/' || b == filepath.Separator }

// pathNames splits a path into its non-empty components and says whether it starts
// with a separator.
func pathNames(p string) (names []string, abs bool) {
	abs = p != "" && isSep(p[0])
	for i := 0; i < len(p); {
		j := i
		for j < len(p) && !isSep(p[j]) {
			j++
		}
		if j > i {
			names = append(names, p[i:j])
		}
		i = j + 1
	}
	return names, abs
}

// lastHomeEnd walks p once, keeping the lexical stack of its components, and
// returns the end offset of the last component after which the stack is the
// cleaned home hc; -1 when it never is.
func lastHomeEnd(p, hc string) int {
	hn, habs := pathNames(hc)
	var stack []string
	abs := p != "" && isSep(p[0])
	last := -1
	for i := 0; i < len(p); {
		j := i
		for j < len(p) && !isSep(p[j]) {
			j++
		}
		if j > i {
			switch name := p[i:j]; name {
			case ".":
			case "..":
				if n := len(stack); n > 0 && stack[n-1] != ".." {
					stack = stack[:n-1]
				} else if !abs {
					stack = append(stack, name)
				}
			default:
				stack = append(stack, name)
			}
			if abs == habs && len(stack) == len(hn) && equalNames(stack, hn) {
				last = j
			}
		}
		i = j + 1
	}
	return last
}

func equalNames(a, b []string) bool {
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// homeRe matches the home directory in any unclean spelling (repeated separators,
// `.` components between the names), so an OS error that echoes the path as typed
// is scrubbed like the clean one.
func homeRe(hc string) *regexp.Regexp {
	names, abs := pathNames(hc)
	sep := "/"
	if filepath.Separator == '\\' {
		sep = `[/\\]`
	}
	gap := sep + `+(?:\.` + sep + `+)*`
	var b strings.Builder
	for i, n := range names {
		if i > 0 || abs {
			b.WriteString(gap)
		}
		b.WriteString(regexp.QuoteMeta(n))
	}
	return regexp.MustCompile(b.String())
}

// continuesName reports whether the text at s[i:] continues a name: a match of the
// home followed by it is another directory (`<home>2`), not the home.
func continuesName(s string, i int) bool {
	r, _ := utf8.DecodeRuneInString(s[i:]) // RuneError at the end: not a name rune
	switch {
	case unicode.IsLetter(r), unicode.IsDigit(r), strings.ContainsRune("_-@+~", r):
		return true
	case r == '.' && i+1 < len(s):
		n, _ := utf8.DecodeRuneInString(s[i+1:])
		return unicode.IsLetter(n) || unicode.IsDigit(n)
	}
	return false
}

// scrub is err's text with the home directory written as "~": an OS error
// carries the path it failed on, and the output of a tool that protects the
// home directory must not print it. Round 13: the home is found in its unclean
// spellings too, and only where it ends a name (`<home>2` is another directory).
func scrub(err error) string {
	if err == nil {
		return ""
	}
	s := err.Error()
	h, e := os.UserHomeDir()
	if e != nil {
		return s
	}
	hc := filepath.Clean(h) // an empty HOME cleans to "."
	if hc == string(filepath.Separator) || hc == "." {
		return s
	}
	var b strings.Builder
	last := 0
	for _, m := range homeRe(hc).FindAllStringIndex(s, -1) {
		if m[0] < last || continuesName(s, m[1]) {
			continue
		}
		b.WriteString(s[last:m[0]])
		b.WriteString("~")
		last = m[1]
	}
	b.WriteString(s[last:])
	return b.String()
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
