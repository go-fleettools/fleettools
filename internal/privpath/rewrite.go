package privpath

import (
	"path"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// invisibleEnt is a soft hyphen spelled as an HTML reference: it renders as
// nothing, so it is removed before the names are hunted (`ali&shy;cia`).
var invisibleEnt = regexp.MustCompile(`(?i)&shy;|&#(?:173|x0*ad);`)

// rewritePath is homePath with a wider TAIL alphabet. The tail of a module
// cache path holds `@` (`toolchain@v0.0.1-go1.27.4.darwin-arm64`), which homePath
// cannot read, so a rewrite built on it would stop at `toolchain` and leave
// `@v0.0.1…` dangling in the prose. The account group is identical, so both
// regexes agree on WHERE a home path starts and WHOSE it is.
var rewritePath = regexp.MustCompile(homePrefix + `(` + homeAcct + `)((?:[/\\]{1,8}[\p{L}\p{M}\p{N}._@+!~` + invisible + `-]+)*)`)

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
	keep       int // the leading bytes of out that are a public literal, never hunted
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
	res := rewriteRaw(text, known, env)
	if normView(text) == text {
		return res
	}
	return rewriteView(text, res, known, env)
}

// rewriteView rewrites again the lines whose view shows an account the raw
// rewrite did not see: it puts the account, as the reader sees it, in the place of
// the raw bytes it was written with, and leaves every other byte as written.
//
// ⛔ Round 7: round 6 replaced the WHOLE line by its view. That decoded the
// unrelated escapes of the line (`&lt;script&gt;`, `q=a%26b`), folded its Cyrillic
// and dropped its emphasis. And it skipped an account already seen once as plain
// text, so `/Users/alicia/x and /Users/a&#108;icia/y` kept its second path.
func rewriteView(text string, res Result, known []string, env Env) Result {
	names := huntedNames(text, known)
	lines := strings.Split(text, "\n")
	changed := false
	for i, l := range lines {
		if out := rereadLine(l, names); out != l {
			lines[i] = out
			changed = true
		}
	}
	if !changed {
		return res
	}
	return rewriteRaw(strings.Join(lines, "\n"), known, env)
}

// huntedNames are the names rewriteRaw hunts bare, lower case.
func huntedNames(text string, known []string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(k string) {
		if k = strings.ToLower(k); k != "" && !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	for _, k := range known {
		if !genericAccounts[k] && len(k) >= minBareAccount {
			add(k)
		}
	}
	for _, k := range Identities(text) {
		add(k)
	}
	return out
}

// rereadLine returns line with every home path head and every hunted name, as the
// reader sees them, written in the view's spelling.
func rereadLine(line string, names []string) string {
	if normView(line) == line {
		return line
	}
	if len(line) > mapLimit {
		// Too long to map: the view of the line stands for the line, when it holds a hit.
		if v := normView(line); len(viewSpans(v, names)) > 0 {
			return v
		}
		return line
	}
	m := viewMap(line)
	// No span: splice copies the line whole (TestR7SpliceWithoutSpansIsTheLine).
	return m.splice(line, viewSpans(m.s, names))
}

func rewriteRaw(text string, known []string, env Env) Result {
	if strings.ContainsAny(text, "&") {
		text = invisibleEnt.ReplaceAllString(text, "")
	}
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
	uncs := uncAll(text)
	var uncPieces, homePieces []piece
	for _, u := range uncs {
		uncPieces = append(uncPieces, piece{u.start, u.shareE, Placeholder, len(Placeholder)})
		counts[[2]string{text[u.start:u.shareE], Placeholder}]++
	}
	// Both lists are sorted and hold no overlap, so one moving index answers every
	// query in order: the cost is the two lists', not their product.
	ui := 0
	overlapsUNC := func(a, b int) bool {
		for ui < len(uncs) && uncs[ui].end <= a {
			ui++
		}
		return ui < len(uncs) && uncs[ui].start < b
	}

	acctNames := map[string]bool{}
	for _, h := range homeScanRe(rewritePath, text) {
		if overlapsUNC(h.start, h.end) {
			continue
		}
		if genericAccounts[h.account] && len(h.escaped) == 0 {
			continue
		}
		for _, p := range h.ids() {
			acctNames[p] = true
			if len(p) >= minBareAccount && !genericAccounts[p] {
				names[p] = true
			}
		}
		out, from, to, dir := rewriteOne(h.head, h.tail, env)
		keep := 0
		if strings.HasPrefix(out, to) {
			keep = len(to)
		}
		homePieces = append(homePieces, piece{h.start, h.end, out, keep})
		counts[[2]string{from, to}]++
		if dir != "" && !seenDir[dir] {
			seenDir[dir] = true
			dirs = append(dirs, dir)
		}
	}
	sort.Strings(dirs)

	// A name that is only the host of a share (not an account, not a share, not
	// a known name) is hunted as a whole word: a substring of « macOS » is not a
	// machine.
	hostOnly := map[string]bool{}
	if len(uncs) > 0 {
		other := map[string]bool{}
		for _, k := range known {
			other[k] = true
		}
		for p := range acctNames {
			other[p] = true
		}
		for _, u := range uncs {
			h := strings.TrimSuffix(u.host(), "$")
			if !hostOnly[h] && shortHost(h) {
				hostOnly[h] = true
				for _, p := range namePieces(h) {
					if shortHost(p) {
						hostOnly[p] = true
					}
				}
			}
			if s := strings.TrimSuffix(u.share(), "$"); !genericShare(s) && !other[s] {
				other[s] = true
				for _, p := range namePieces(s) {
					other[p] = true
				}
			}
		}
		for p := range other {
			delete(hostOnly, p)
		}
		for p := range hostOnly {
			if len(p) >= minBareAccount && !genericAccounts[p] {
				names[p] = true
			} else {
				delete(hostOnly, p)
			}
		}
	}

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

	pieces = mergePieces(uncPieces, homePieces)

	var b strings.Builder
	set := newNameSet(ordered)
	prose := func(seg string) {
		at := 0
		for _, h := range set.findTokens(seg) {
			if hostOnly[ordered[h.name]] && !wholeWord(seg, h.start, h.end) {
				continue
			}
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
		// ⛔ The kept tail is hunted too: `~/alicia-cv.pdf` holds the account. The
		// literal prefix (`~/`, a module path) is not: a module path equal to a
		// name stays public.
		b.WriteString(p.out[:p.keep])
		prose(p.out[p.keep:])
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

// wholeWord reports whether seg[a:b] has no letter or digit right before or
// right after it.
func wholeWord(seg string, a, b int) bool {
	if a > 0 {
		r, _ := utf8.DecodeLastRuneInString(seg[:a])
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return false
		}
	}
	if b < len(seg) {
		r, _ := utf8.DecodeRuneInString(seg[b:])
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

// mergePieces merges two lists of pieces ordered by start into one, the first
// list's piece first on a tie.
func mergePieces(a, b []piece) []piece {
	out := make([]piece, 0, len(a)+len(b))
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		if b[j].start < a[i].start {
			out = append(out, b[j])
			j++
		} else {
			out = append(out, a[i])
			i++
		}
	}
	out = append(out, a[i:]...)
	return append(out, b[j:]...)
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
