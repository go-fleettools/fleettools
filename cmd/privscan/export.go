package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-fleettools/fleettools/internal/cli"
	"github.com/go-fleettools/fleettools/internal/privpath"
	"github.com/spf13/cobra"
)

// backupSuffix names the copy --fix keeps of the original, next to the file.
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
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxInput+1))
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
func printTable(out io.Writer, res privpath.Result) {
	fmt.Fprintf(out, "\nREPLACED STRINGS (%d replacement(s), %d distinct) — \"clean\" certifies privacy, NOT readability; read this table:\n", res.Total(), len(res.Replacements))
	for _, r := range res.Replacements {
		fmt.Fprintf(out, "  %5d  %s  ->  %s\n", r.Count, r.From, r.To)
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
scanned; any home path or account name left removes OUT and exits 1. A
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
	return c
}

func runExport(out, errOut io.Writer, o options, src, dst string) int {
	// OUT existing is refused here, which also covers SRC == OUT (a path, a
	// symlink or a hard link: SRC exists, so OUT does). A separate same-file test
	// was removed as redundant: no input reached it that this check did not stop.
	if _, err := os.Lstat(dst); err == nil {
		fmt.Fprintf(errOut, "privscan export: %s exists; refusing to overwrite it\n", dst)
		return 2
	}
	b, err := readBounded(src)
	if err != nil {
		fmt.Fprintf(errOut, "privscan export: %v\n", err)
		return 2
	}
	text := string(b)
	known := append([]string{}, o.names...)
	if o.self {
		known = append(known, privpath.SelfNames()...)
	}
	res := rewriteText(errOut, o, known, text)
	if err := writeNew(dst, []byte(res.Text), 0o644); err != nil {
		fmt.Fprintf(errOut, "privscan export: %v\n", err)
		return 2
	}
	printTable(out, res)

	// ⛔ The re-scan reads OUT back from disk, not the string in memory, and
	// holds the accounts from BEFORE the rewrite (Scan cannot learn them from
	// paths that are gone).
	back, err := readBack(dst)
	if err != nil {
		os.Remove(dst)
		fmt.Fprintf(errOut, "privscan export: %v\n", err)
		return 2
	}
	rest := privpath.ScanKnown(string(back), append(known, privpath.Accounts(text)...))
	if len(rest) > 0 {
		os.Remove(dst)
		fmt.Fprintf(errOut, "privscan export: REFUSED — %d home path or account match(es) remain in the rewrite; %s was removed\n", len(rest), dst)
		for _, f := range rest {
			fmt.Fprintf(errOut, "  %s\n", f.String())
		}
		return 1
	}
	sum := sha256.Sum256(back)
	if err := writeMarker(hex.EncodeToString(sum[:]), len(back)); err != nil {
		os.Remove(dst)
		fmt.Fprintf(errOut, "privscan export: cannot record the provenance marker (%v); %s was removed\n", err, dst)
		return 2
	}
	fmt.Fprintf(out, "privscan export: wrote %s (sha256 %s), %d replacement(s)\n", dst, hex.EncodeToString(sum[:]), res.Total())
	return 0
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
