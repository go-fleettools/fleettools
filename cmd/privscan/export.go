package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/go-fleettools/fleettools/internal/cli"
	"github.com/go-fleettools/fleettools/internal/privpath"
	"github.com/go-fleettools/fleettools/internal/reponame"
	"github.com/spf13/cobra"
)

// backupSuffix names the copy --fix keeps of the original, under the config
// directory (fixfile.go), not next to the file.
const backupSuffix = ".privscan-bak"

// maxInput bounds what is read: a text to be pasted is not 64 MiB, and the
// rewrite and the re-scan hold it in memory several times over.
const maxInput = 64 << 20

// configDir is the seam for os.UserConfigDir, replaced by tests.
var configDir = os.UserConfigDir

// envFor is the seam for the machine's own environment, replaced by tests.
var envFor = func() privpath.Env {
	e := privpath.Env{GOROOT: os.Getenv("GOROOT"), Clone: privpath.FSClone()}
	if m := os.Getenv("GOMODCACHE"); m != "" {
		e.ModCaches = append(e.ModCaches, m)
	}
	for _, g := range filepath.SplitList(os.Getenv("GOPATH")) {
		if g != "" {
			e.ModCaches = append(e.ModCaches, filepath.Join(g, "pkg", "mod"))
		}
	}
	return e
}

func readBounded(p string) ([]byte, error) {
	// O_NONBLOCK: opening a FIFO for reading must not wait for a writer. The
	// fstat of the OPEN file (no gap to swap it) refuses anything but a
	// regular file, so a named pipe or a device never blocks --fix.
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if fi, err := statOpen(f); err != nil {
		return nil, err
	} else if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", p)
	} else if fi.Size() > maxInput {
		// Refused BEFORE the first byte is read: the bound is on what the process
		// holds, not on what it accepts after holding it.
		return nil, fmt.Errorf("%s is larger than %d bytes", p, maxInput)
	}
	b, err := readAll(io.LimitReader(f, maxInput+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxInput {
		return nil, fmt.Errorf("%s is larger than %d bytes", p, maxInput)
	}
	return b, nil
}

// Seams: a test replaces them with stubs that fail where a disk fails.
var (
	// statOpen and readAll are readBounded's two steps that a regular file
	// does not fail at.
	statOpen = func(f *os.File) (fs.FileInfo, error) { return f.Stat() }
	readAll  = io.ReadAll

	openNew = func(p string, mode os.FileMode) (io.WriteCloser, error) {
		return os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	}
	readBack = readBounded
)

// writeNew creates p and refuses if it exists.
func writeNew(p string, b []byte, mode os.FileMode) error {
	f, err := openNew(p, mode)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		os.Remove(p)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(p)
		return err
	}
	return nil
}

// rewriteText is the one rewrite --fix and export share.
func rewriteText(errOut io.Writer, o options, known []string, text string) privpath.Result {
	env := envFor()
	if o.publicRepo != "" {
		env.HuntDir = huntDir(errOut, o.publicRepo)
	}
	res := privpath.Rewrite(text, known, env)
	// ⛔ A private clone directory name is NOT elided without --repo. The safe
	// default is to leave prose alone: eliding a word is irreversible damage to a
	// report, leaving it is at worst a name a human can still see in the table.
	if left := len(res.PrivateDirs) - len(res.Hunted); left > 0 {
		fmt.Fprintf(errOut, "privscan: note: %d clone directory name(s) differ from their public name and were left in the prose; pass --repo owner/name to elide those the public repository does not contain\n", left)
	}
	return res
}

// validRepo refuses a --repo that is not owner/repo BEFORE it is put into an API
// path: "a/../../x" would otherwise reach another endpoint.
func validRepo(errOut io.Writer, o options) bool {
	if o.publicRepo == "" {
		return true
	}
	if _, _, err := reponame.Split(o.publicRepo); err != nil {
		fmt.Fprintf(errOut, "privscan: --repo %q: %v\n", o.publicRepo, err)
		return false
	}
	return true
}

// huntDir allows a private directory name to be elided only when the public
// repository was read AND does not contain it. A failed or truncated read
// answers "keep", never "elide".
func huntDir(errOut io.Writer, repo string) func(string) bool {
	var raw string
	var loaded, usable bool
	return func(name string) bool {
		if !loaded {
			loaded = true
			b, err := ghAPI("api", "-X", "GET", "repos/"+repo+"/git/trees/HEAD?recursive=1")
			switch {
			case err != nil:
				fmt.Fprintf(errOut, "privscan: cannot read %s (%v): no directory name is elided\n", repo, err)
			case strings.Contains(string(b), `"truncated":true`) || strings.Contains(string(b), `"truncated": true`):
				fmt.Fprintf(errOut, "privscan: the tree of %s is truncated: no directory name is elided\n", repo)
			default:
				raw, usable = string(b), true
			}
		}
		return usable && !strings.Contains(raw, name)
	}
}

// printTable prints every distinct replaced string with its count.
//
// ⛔ It is printed BEFORE the verdict and is long on purpose: "clean" certifies
// that nothing private is left, not that the text is still readable, and the
// 2026-12-10 incident was a "clean" report with 301 replacements nobody could
// see. A count that is large for a short string is the sign something was
// hunted as a word.
//
// ⛔ The table is OUTPUT, and output is sometimes a public log: what was replaced
// is the private prefix, account and names themselves, so without --show the
// left column says what KIND of string it was and keeps only the replacement.
func printTable(out io.Writer, res privpath.Result, show bool) {
	fmt.Fprintf(out, "\nREPLACED STRINGS (%d replacement(s), %d distinct) — \"clean\" certifies privacy, NOT readability; read this table:\n", res.Total(), len(res.Replacements))
	for _, r := range res.Replacements {
		from := r.From
		if !show {
			switch r.To {
			case privpath.NamePlaceholder:
				from = "<a private name>"
			case privpath.Placeholder:
				from = "<a Windows share path>"
			default:
				from = "<a private path prefix>"
			}
		}
		fmt.Fprintf(out, "  %5d  %s  ->  %s\n", r.Count, from, r.To)
	}
	fmt.Fprintln(out)
}

func exportCmd() *cobra.Command {
	var (
		o      options
		noSelf bool
	)
	c := cli.New("export [flags] SRC OUT",
		"Write a paste-ready copy of SRC, refusing if anything private is left",
		`The only sanctioned way to produce a file for readers outside GitHub (private
advisories, web forms). SRC is never touched. OUT must not exist. It is written
with the private path prefixes rewritten (see privscan --help), re-read and
scanned; any home path or account name left means OUT is never created (the
temporary file beside it is removed) and exits 1. A
provenance marker (the sha256 of OUT) is written under
<user config dir>/fleettools/privscan/exports/.

Exit status: 0 exported, 1 refused (something private remained), 2 could not.`)
	c.Args = cobra.ArbitraryArgs
	c.RunE = func(cmd *cobra.Command, args []string) error {
		o.self = !noSelf
		if len(args) != 2 {
			fmt.Fprintln(cli.Err(cmd), "privscan export: want SRC OUT")
			return cli.FromStatus(2)
		}
		return cli.FromStatus(runExport(cli.Out(cmd), cli.Err(cmd), o, args[0], args[1]))
	}
	f := c.Flags()
	f.BoolVar(&noSelf, "no-self", false, "do not hunt the running account's own name")
	f.StringArrayVar(&o.names, "name", nil, "also hunt this name")
	f.StringVar(&o.publicRepo, "repo", "", "public repository a private clone directory name is checked against")
	f.BoolVar(&o.show, "show", false, "print the replaced strings in the table (a local run, never a log)")
	return c
}

func runExport(out, errOut io.Writer, o options, src, dst string) int {
	// OUT existing is refused here, which also covers SRC == OUT (a path, a
	// symlink or a hard link: SRC exists, so OUT does). A separate same-file test
	// was removed as redundant: no input reached it that this check did not stop.
	if _, err := os.Lstat(dst); err == nil {
		fmt.Fprintf(errOut, "privscan export: %s exists; refusing to overwrite it\n", tildeHome(dst))
		return 2
	}
	if !validRepo(errOut, o) {
		return 2
	}
	b, err := readBounded(src)
	if err != nil {
		fmt.Fprintf(errOut, "privscan export: %s\n", scrub(err))
		return 2
	}
	text := string(b)
	known := append([]string{}, o.names...)
	if o.self {
		known = append(known, privpath.SelfNames()...)
	}
	res := rewriteText(errOut, o, known, text)

	// ⛔ OUT DOES NOT EXIST UNTIL IT IS CERTIFIED. The rewrite is written to a
	// temporary file beside OUT, checked there, and only then given its name: a
	// kill between the write and the verdict used to leave a leaking OUT at its
	// final name, unmarked and looking like the product.
	tmp, err := writeTemp(dst, []byte(res.Text))
	if err != nil {
		fmt.Fprintf(errOut, "privscan export: %s\n", scrub(err))
		return 2
	}
	// discard removes the temporary file and says so when it cannot: "was
	// removed" is only printed for a removal that happened.
	discard := func() string {
		if err := removeFile(tmp); err != nil && !os.IsNotExist(err) {
			return fmt.Sprintf("; ALSO COULD NOT REMOVE %s (%v): delete it by hand", tildeHome(tmp), scrub(err))
		}
		return ""
	}
	printTable(out, res, o.show)

	// ⛔ The re-scan reads the file back from disk, not the string in memory, and
	// holds every identity from BEFORE the rewrite (Scan cannot learn them from
	// paths that are gone): accounts, UNC hosts and shares.
	back, err := readBack(tmp)
	if err != nil {
		fmt.Fprintf(errOut, "privscan export: %s%s\n", scrub(err), discard())
		return 2
	}
	rest := privpath.ScanKnown(string(back), append(append([]string{}, known...), privpath.Identities(text)...))
	if len(rest) > 0 {
		fmt.Fprintf(errOut, "privscan export: REFUSED — %d home path or account match(es) remain in the rewrite; nothing was written to %s%s\n", len(rest), tildeHome(dst), discard())
		for _, f := range rest {
			fmt.Fprintf(errOut, "  %s\n", f.String())
		}
		return 1
	}
	sum := sha256.Sum256(back)
	if err := writeMarker(hex.EncodeToString(sum[:]), len(back)); err != nil {
		fmt.Fprintf(errOut, "privscan export: cannot record the provenance marker (%s); nothing was written to %s%s\n", scrub(err), tildeHome(dst), discard())
		return 2
	}
	if err := publish(tmp, dst); err != nil {
		fmt.Fprintf(errOut, "privscan export: cannot give the checked file its name (%s)%s\n", scrub(err), discard())
		return 2
	}
	fmt.Fprintf(out, "privscan export: wrote %s (sha256 %s), %d replacement(s)\n", tildeHome(dst), hex.EncodeToString(sum[:]), res.Total())
	return 0
}

// Seams for the file operations a test makes fail.
var (
	removeFile = os.Remove
	linkFile   = os.Link
	renameFile = os.Rename
)

// writeTemp writes b to a new 0o644 file in dst's directory and returns its name.
func writeTemp(dst string, b []byte) (string, error) {
	f, err := createTemp(filepath.Dir(dst), ".privscan-*.tmp")
	if err != nil {
		return "", err
	}
	name := f.Name()
	fail := func(err error) (string, error) {
		f.Close()
		if rerr := removeFile(name); rerr != nil {
			err = fmt.Errorf("%w (and %s could not be removed: %v)", err, name, rerr)
		}
		return "", err
	}
	if _, err := f.Write(b); err != nil {
		return fail(err)
	}
	if err := f.Chmod(0o644); err != nil {
		return fail(err)
	}
	if err := f.Sync(); err != nil {
		return fail(err)
	}
	if err := f.Close(); err != nil {
		return fail(err)
	}
	return name, nil
}

// publish gives the checked file tmp the name dst WITHOUT overwriting: a hard
// link fails if dst exists, which a rename would not. Where links are not
// available, dst is checked again and renamed.
func publish(tmp, dst string) error {
	err := linkFile(tmp, dst)
	if err == nil {
		return removeFile(tmp)
	}
	if errors.Is(err, fs.ErrExist) {
		return err
	}
	if _, serr := os.Lstat(dst); serr == nil {
		return fmt.Errorf("%s appeared meanwhile: %w", dst, fs.ErrExist)
	}
	return renameFile(tmp, dst)
}

// markerDir is where export records what it produced.
func markerDir() (string, error) {
	base, err := configDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "fleettools", "privscan", "exports"), nil
}

type marker struct {
	SHA256   string `json:"sha256"`
	Size     int    `json:"size"`
	Exported string `json:"exported"`
}

func writeMarker(sum string, size int) error {
	dir, err := markerDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, _ := json.Marshal(marker{SHA256: sum, Size: size, Exported: time.Now().UTC().Format(time.RFC3339)})
	p := filepath.Join(dir, sum)
	if err := os.WriteFile(p, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return nil
}
