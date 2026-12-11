package privpath

import (
	"path"
	"regexp"
	"sort"
	"strings"
)

// rewritePath is homePath with a wider TAIL alphabet. The tail of a module
// cache path holds `@` (`toolchain@v0.0.1-go1.27.4.darwin-arm64`), which homePath
// cannot read, so a rewrite built on it would stop at `toolchain` and leave
// `@v0.0.1…` dangling in the prose. The account group is identical, so both
// regexes agree on WHERE a home path starts and WHOSE it is.
var rewritePath = regexp.MustCompile(`(?:/Users|/home|(?:[A-Za-z]:)?\\{1,2}(?i:Users))(?:\\{1,2}|/)([\p{L}\p{N}][\p{L}\p{N}._@-]*)((?:(?:\\{1,2}|/)[\p{L}\p{N}._@+!~-]+)*)`)

// Env is everything Rewrite needs to know about the machine, as data, so that a
// test and a fuzz target can supply it without touching a file system.
type Env struct {
	// ModCaches are extra module-cache roots (GOMODCACHE, GOPATH/pkg/mod). The
	// default `<home>/go/pkg/mod` is always recognised.
	ModCaches []string
	// GOROOT, when set, is rewritten to `$GOROOT`.
	GOROOT string
	// Clone maps a path to the root of the clone holding it and that clone's
	// public module path. stop is the home directory, never climbed to.
	Clone func(path, stop string) (root, module string, ok bool)
	// HuntDir reports whether a PRIVATE directory name (a clone directory that
	// differs from its public name) may be elided from the prose. nil = never.
	HuntDir func(name string) bool
}

// Replacement is one distinct replaced string and how often it was replaced.
type Replacement struct {
	From, To string
	Count    int
}

// Result is what Rewrite did.
type Result struct {
	Text         string
	Replacements []Replacement // sorted by Count, descending
	PrivateDirs  []string      // clone directory names that differ from the public name
	Hunted       []string      // those of them elided from the prose
}

// Total is the number of replacements made.
func (r Result) Total() int {
	n := 0
	for _, x := range r.Replacements {
		n += x.Count
	}
	return n
}

type piece struct {
	start, end int
	out        string
}

// Rewrite removes the PRIVATE PREFIX of every home path in text and nothing
// else.
//
// ⛔⛔ THE PATH AFTER THE PREFIX IS PUBLIC TEXT. The first --fix learned every
// component of a path as "a name along the path" and elided each occurrence in
// the whole document: on 2026-12-10 a 32 KB security report lost 301 words
// (layer4, server.go…) and was reported "clean". Components after the prefix
// are kept, and are never hunted as bare words. Bare-word hunting stays for the
// account name (known, plus every account a path showed) and, only when
// env.HuntDir allows it, a clone directory name that is private.
//
// Spellings: a toolchain in the module cache → $GOROOT/…; the module cache →
// $GOMODCACHE/…; a path in a local clone → the clone's module path + the path
// relative to the clone; anything else under home → ~/….
func Rewrite(text string, known []string, env Env) Result {
	names := map[string]bool{}
	for _, k := range known {
		if k != "" && !genericAccounts[k] && len(k) >= minBareAccount {
			names[k] = true
		}
	}
	// ⛔ Every identity the text discloses is hunted bare: accounts, and the host
	// and share of a UNC path (a path that is replaced whole still leaves its
	// host in the prose around it otherwise).
	for _, k := range Identities(text) {
		names[k] = true
	}
	counts := map[[2]string]int{}
	var pieces []piece
	var dirs []string
	seenDir := map[string]bool{}

	// UNC paths are replaced whole, and found FIRST: a home-path match that
	// overlaps one (`\\host\share\Users\x`) is part of that share, not a second path.
	// Only the host and the share are private: the document path after them is
	// kept, as for a home path.
	var uncSpans [][]int
	for _, loc := range uncPath.FindAllStringSubmatchIndex(text, -1) {
		uncSpans = append(uncSpans, []int{loc[0], loc[1]})
		pieces = append(pieces, piece{loc[0], loc[5], Placeholder})
		counts[[2]string{text[loc[0]:loc[5]], Placeholder}]++
	}
	overlapsUNC := func(a, b int) bool {
		for _, u := range uncSpans {
			if a < u[1] && u[0] < b {
				return true
			}
		}
		return false
	}

	for _, loc := range rewritePath.FindAllStringSubmatchIndex(text, -1) {
		if overlapsUNC(loc[0], loc[1]) {
			continue
		}
		account := trimAccount(text[loc[2]:loc[3]])
		if account == "" || genericAccounts[account] {
			continue
		}
		for _, p := range accountParts(account) {
			if len(p) >= minBareAccount && !genericAccounts[p] {
				names[p] = true
			}
		}
		m := text[loc[0]:loc[1]]
		head := m[:loc[3]-loc[0]]
		tail := m[loc[4]-loc[0]:]
		out, from, to, dir := rewriteOne(head, tail, env)
		pieces = append(pieces, piece{loc[0], loc[1], out})
		counts[[2]string{from, to}]++
		if dir != "" && !seenDir[dir] {
			seenDir[dir] = true
			dirs = append(dirs, dir)
		}
	}
	sort.Strings(dirs)

	var hunted []string
	for _, d := range dirs {
		if env.HuntDir != nil && len(d) >= minBareName && !genericAccounts[d] && env.HuntDir(d) {
			names[d] = true
			hunted = append(hunted, d)
		}
	}

	ordered := make([]string, 0, len(names))
	for k := range names {
		ordered = append(ordered, k)
	}
	// The automaton keeps the longest match at each start, so the order of the
	// names only has to be deterministic.
	sort.Strings(ordered)

	sort.SliceStable(pieces, func(i, j int) bool { return pieces[i].start < pieces[j].start })

	var b strings.Builder
	set := newNameSet(ordered)
	prose := func(seg string) {
		at := 0
		for _, h := range set.findWords(seg) {
			b.WriteString(seg[at:h.start])
			b.WriteString(NamePlaceholder)
			counts[[2]string{ordered[h.name], NamePlaceholder}]++
			at = h.end
		}
		b.WriteString(seg[at:])
	}
	at := 0
	for _, p := range pieces {
		prose(text[at:p.start])
		b.WriteString(p.out)
		at = p.end
	}
	prose(text[at:])

	res := Result{Text: b.String(), PrivateDirs: dirs, Hunted: hunted}
	for k, c := range counts {
		res.Replacements = append(res.Replacements, Replacement{From: k[0], To: k[1], Count: c})
	}
	sort.Slice(res.Replacements, func(i, j int) bool {
		a, c := res.Replacements[i], res.Replacements[j]
		if a.Count != c.Count {
			return a.Count > c.Count
		}
		if a.From != c.From {
			return a.From < c.From
		}
		return a.To < c.To
	})
	return res
}

// rewriteOne rewrites one home path. head is `/Users/<account>`, tail the rest.
// It returns the new text, the private prefix replaced, what replaced it, and a
// private clone directory name when the path sat in a clone.
func rewriteOne(head, tail string, env Env) (out, from, to, privDir string) {
	// Trailing dots are sentence punctuation the alphabet swallowed.
	suffix := ""
	for strings.HasSuffix(tail, ".") {
		tail = tail[:len(tail)-1]
		suffix += "."
	}
	if tail == "" && strings.HasSuffix(head, ".") {
		// `/Users/alicia.` — the dot belongs to the sentence.
		for strings.HasSuffix(head, ".") {
			head = head[:len(head)-1]
			suffix += "."
		}
	}
	hn := strings.ReplaceAll(head, `\`, "/")
	for strings.Contains(hn, "//") {
		hn = strings.ReplaceAll(hn, "//", "/")
	}
	var comps []string
	odd := false
	for _, c := range strings.FieldsFunc(tail, func(r rune) bool { return r == '/' || r == '\\' }) {
		if c == "." || c == ".." {
			odd = true
		}
		comps = append(comps, c)
	}
	t := ""
	if len(comps) > 0 {
		t = "/" + strings.Join(comps, "/")
	}
	full := hn + t

	if !odd {
		caches := append(append([]string{}, env.ModCaches...), hn+"/go/pkg/mod")
		for _, mod := range caches {
			mod = strings.TrimRight(strings.ReplaceAll(mod, `\`, "/"), "/")
			if mod == "" {
				continue
			}
			if full == mod {
				return "$GOMODCACHE" + suffix, mod, "$GOMODCACHE", ""
			}
			if !strings.HasPrefix(full, mod+"/") {
				continue
			}
			rest := full[len(mod)+1:]
			parts := strings.SplitN(rest, "/", 3)
			if len(parts) >= 2 && parts[0] == "golang.org" && strings.HasPrefix(parts[1], "toolchain@") {
				after := ""
				if len(parts) == 3 {
					after = parts[2]
				}
				return "$GOROOT/" + after + suffix, mod + "/golang.org/" + parts[1] + "/", "$GOROOT/", ""
			}
			return "$GOMODCACHE/" + rest + suffix, mod + "/", "$GOMODCACHE/", ""
		}
		if g := strings.TrimRight(strings.ReplaceAll(env.GOROOT, `\`, "/"), "/"); g != "" && strings.HasPrefix(full, g+"/") {
			return "$GOROOT/" + full[len(g)+1:] + suffix, g + "/", "$GOROOT/", ""
		}
		if env.Clone != nil && t != "" {
			if root, mod, ok := env.Clone(full, hn); ok && (full == root || strings.HasPrefix(full, root+"/")) {
				rel := full[len(root):]
				base := path.Base(root)
				pub := path.Base(mod)
				if len(pub) >= 2 && pub[0] == 'v' && isDigits(pub[1:]) {
					pub = path.Base(path.Dir(mod))
				}
				if base != pub {
					privDir = base
				}
				return mod + rel + suffix, root, mod, privDir
			}
		}
	}
	if t == "" {
		return "~" + suffix, hn, "~", ""
	}
	return "~" + t + suffix, hn + "/", "~/", ""
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
