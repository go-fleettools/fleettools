package privpath

import (
	"bufio"
	"io"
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
			if root, mod, ok, stopHere := inspectDir(dir); stopHere {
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
func inspectDir(dir string) (root, mod string, ok, settled bool) {
	if b, err := readSmall(filepath.Join(dir, "go.mod")); err == nil {
		if m := goModule(string(b)); m != "" {
			return dir, m, true, true
		}
	}
	if fi, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
		if m := originModule(dir, fi); m != "" {
			return dir, m, true, true
		}
		return "", "", false, true
	}
	return "", "", false, false
}

func readSmall(p string) ([]byte, error) {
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
	return m
}

// originModule reads the origin remote of the repository at dir, for a
// checkout or a linked worktree (whose .git is a file naming the real one).
func originModule(dir string, fi os.FileInfo) string {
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
		if c, err := readSmall(filepath.Join(gitdir, "commondir")); err == nil {
			cd := strings.TrimSpace(string(c))
			if !filepath.IsAbs(cd) {
				cd = filepath.Join(gitdir, cd)
			}
			gitdir = cd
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

func normalizeRemote(u string) string {
	if i := strings.Index(u, "://"); i >= 0 {
		u = u[i+3:]
	}
	if i := strings.Index(u, "@"); i >= 0 {
		u = u[i+1:]
	}
	u = strings.Replace(u, ":", "/", 1)
	u = strings.TrimSuffix(u, "/")
	return strings.TrimSuffix(u, ".git")
}
