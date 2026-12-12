package privpath

import (
	"bufio"
	"errors"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// maxCloneRead bounds every file the resolver reads: a go.mod or a git config is
// small, and the path being resolved comes from untrusted text.
const maxCloneRead = 1 << 20

// maxCloneCache bounds the memo, for the same reason.
const maxCloneCache = 4096

var errNotRegular = errors.New("not a regular file")

var modulePathOK = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._~/-]*$`)

// FSClone returns an Env.Clone that reads the real file system: the nearest
// go.mod above the path names the module, and a repository root without one
// names its `origin` remote. A path that does not exist, or holds a `.`/`..`
// component, or whose module path is not a plausible one, is not a clone.
func FSClone() func(p, stop string) (string, string, bool) {
	type res struct {
		root, mod string
		ok        bool
	}
	cache := map[string]res{}
	return func(p, stop string) (string, string, bool) {
		if !filepath.IsAbs(p) || p == stop || !strings.HasPrefix(p, stop+"/") {
			return "", "", false
		}
		for _, c := range strings.Split(p, "/") {
			if c == "." || c == ".." {
				return "", "", false
			}
		}
		dir := p
		for dir != stop && dir != "/" && dir != "." {
			if r, ok := cache[dir]; ok {
				return r.root, r.mod, r.ok
			}
			if root, mod, ok, stopHere := inspectDir(dir, stop); stopHere {
				if len(cache) < maxCloneCache {
					cache[dir] = res{root, mod, ok}
				}
				return root, mod, ok
			}
			dir = filepath.Dir(dir)
		}
		return "", "", false
	}
}

// inspectDir reports whether dir settles the question: a go.mod, or a git root.
func inspectDir(dir, stop string) (root, mod string, ok, settled bool) {
	if b, err := readSmall(filepath.Join(dir, "go.mod")); err == nil {
		if m := goModule(string(b)); m != "" {
			return dir, m, true, true
		}
	}
	if fi, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
		if m := originModule(dir, stop, fi); m != "" {
			return dir, m, true, true
		}
		return "", "", false, true
	}
	return "", "", false, false
}

// readSmall reads a regular file of at most maxCloneRead bytes.
//
// ⛔ The path comes from untrusted text, so the file may be a FIFO planted under
// the home: os.Open on one blocks for ever, and the bound on the bytes read says
// nothing about the open. Only a regular file is opened.
func readSmall(p string) ([]byte, error) {
	fi, err := os.Lstat(p)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, errNotRegular
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, maxCloneRead))
}

// goModule reads the module path from go.mod text.
func goModule(src string) string {
	sc := bufio.NewScanner(strings.NewReader(src))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) >= 2 && f[0] == "module" {
			return cleanModule(strings.Trim(f[1], `"`))
		}
	}
	return ""
}

func cleanModule(m string) string {
	if len(m) > 256 || !modulePathOK.MatchString(m) || strings.Contains(m, "..") {
		return ""
	}
	// The module path is published, so its first element must be a PUBLIC host,
	// as for a remote: `alicia-nas.local/git/x`, `192.168.1.10/x` and a dotless
	// `fileserver/x` name a private machine. (A dotless first element is legal
	// for a module nobody fetches, go.dev/ref/mod#go-mod-file-module, which is
	// exactly a module that has no public name to keep.)
	host, _, _ := strings.Cut(m, "/")
	if privateHost(host) {
		return ""
	}
	return m
}

// originModule reads the origin remote of the repository at dir, for a
// checkout or a linked worktree (whose .git is a file naming the real one).
//
// ⛔ A `.git` FILE is a pointer written by whoever made the directory, and the
// path being resolved comes from untrusted text. gitdir and commondir are
// followed only while they stay under stop (the home): otherwise a planted
// pointer makes the rewrite publish the origin of any repository on the disk.
func originModule(dir, stop string, fi os.FileInfo) string {
	gitdir := filepath.Join(dir, ".git")
	if !fi.IsDir() {
		// An unreadable .git file reads as empty, which is not a pointer: the
		// error needs no branch of its own.
		b, _ := readSmall(gitdir)
		l := strings.TrimSpace(string(b))
		if !strings.HasPrefix(l, "gitdir:") {
			return ""
		}
		gitdir = strings.TrimSpace(strings.TrimPrefix(l, "gitdir:"))
		if !filepath.IsAbs(gitdir) {
			gitdir = filepath.Join(dir, gitdir)
		}
		if gitdir = within(gitdir, stop); gitdir == "" {
			return ""
		}
		if c, err := readSmall(filepath.Join(gitdir, "commondir")); err == nil {
			cd := strings.TrimSpace(string(c))
			if !filepath.IsAbs(cd) {
				cd = filepath.Join(gitdir, cd)
			}
			if gitdir = within(cd, stop); gitdir == "" {
				return ""
			}
		}
	}
	// An unreadable config reads as empty, and an empty one names no remote.
	b, _ := readSmall(filepath.Join(gitdir, "config"))
	return remoteModule(string(b))
}

// remoteModule extracts host/owner/repo from the origin URL of a git config.
func remoteModule(cfg string) string {
	in := false
	for _, line := range strings.Split(cfg, "\n") {
		l := strings.TrimSpace(line)
		if strings.HasPrefix(l, "[") {
			in = l == `[remote "origin"]`
			continue
		}
		if !in || !strings.HasPrefix(l, "url") {
			continue
		}
		_, v, ok := strings.Cut(l, "=")
		if !ok {
			continue
		}
		return cleanModule(normalizeRemote(strings.TrimSpace(v)))
	}
	return ""
}

// within resolves symlinks in p and in root and returns p's real path when it
// lies under root's, "" otherwise (or when either cannot be resolved).
func within(p, root string) string {
	// A p that cannot be resolved reads as "" below, which lies under no root.
	rp, _ := filepath.EvalSymlinks(p)
	rr, err := filepath.EvalSymlinks(root)
	if err != nil {
		return ""
	}
	if rp != rr && !strings.HasPrefix(rp, strings.TrimRight(rr, "/")+"/") {
		return ""
	}
	return rp
}

var (
	// scheme://[user@]host[:port]/path
	remoteURL = regexp.MustCompile(`^(?:ssh|git|https?|git\+ssh|ssh\+git)://(?:[^@/\s]+@)?([A-Za-z0-9.-]+)(?::[0-9]+)?/(.+)$`)
	// [user@]host:path (scp-like: no scheme, a colon before any slash)
	remoteSCP = regexp.MustCompile(`^(?:[^@/\s:]+@)?([A-Za-z0-9.-]+):([^/].*|/.+)$`)
)

// privateSuffixes are the names that only resolve on a private network: mDNS,
// a router's or an organisation's own zone (RFC 6762, RFC 8375 home.arpa, RFC
// 6761 localhost, and the names the IETF and ICANN reserved or warned about).
var privateSuffixes = []string{
	".local", ".lan", ".internal", ".intranet", ".private", ".corp", ".home",
	".home.arpa", ".localdomain", ".localhost",
}

// privateHost reports whether a remote's host names a machine that is not on
// the public Internet: a private-use suffix, a single label, or an IP literal
// that is private, loopback, link-local, carrier-grade NAT, unspecified or not
// an address at all (a dotted run of digits).
//
// ⛔ "Dotted" is not "public": `alicia-nas.local` and `192.168.1.10` both
// contain a dot, and both were written into the text as a module path.
func privateHost(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(host, "."))
	if !strings.Contains(h, ".") {
		return true
	}
	for _, s := range privateSuffixes {
		if strings.HasSuffix(h, s) {
			return true
		}
	}
	last := h[strings.LastIndexByte(h, '.')+1:]
	if last != "" && last[0] >= '0' && last[0] <= '9' {
		// A top-level label is never numeric: an IP literal or a mistake.
		ip, err := netip.ParseAddr(h)
		if err != nil {
			return true
		}
		cgnat := netip.MustParsePrefix("100.64.0.0/10")
		return ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() || cgnat.Contains(ip)
	}
	return false
}

// normalizeRemote turns an origin URL into host/owner/repo, or "" when it does
// not name a PUBLIC-looking host.
//
// ⛔ Only two shapes are accepted: a URL with a known scheme, and an scp-like
// `[user@]host:path`; and in both the host must be dotted. `alicia-nas:git/x.git`
// (an ssh alias of a private machine) and `backup/mirrors/x` (a path on this
// disk) used to be accepted and were written into the text as a module path,
// which is the disclosure the rewrite exists to remove.
func normalizeRemote(u string) string {
	var host, rest string
	if m := remoteURL.FindStringSubmatch(u); m != nil {
		host, rest = m[1], m[2]
	} else if m := remoteSCP.FindStringSubmatch(u); m != nil {
		host, rest = m[1], strings.TrimLeft(m[2], "/")
	} else {
		return ""
	}
	if !strings.Contains(host, ".") || strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") || privateHost(host) {
		return ""
	}
	rest = strings.TrimSuffix(strings.TrimSuffix(rest, "/"), ".git")
	if rest == "" {
		return ""
	}
	return host + "/" + rest
}
