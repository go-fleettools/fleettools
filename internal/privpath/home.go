package privpath

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// homePath finds a home path in the spellings a text holds it in.
//
// Groups: 1 the account (private), 2 the tail (kept).
//
// ⛔ Round 4 matched one spelling (`/Users/`, `/home/`, `C:\Users\`, the JSON
// double backslash) and every other one went through the gate unreported, then
// out of the fix unrewritten, then was CERTIFIED by the residual scan, which only
// knows what the first scan learned. The separator is now a run of either kind
// (`C:\\\Users\\\roberto`, `/Users//roberto`, `\home\roberto`), the Windows
// spelling is case-insensitive, and the account holds the characters real
// accounts hold: `.`, `_`, `@`, `-`, `~` (the 8.3 short name `ALICIA~1`) and an
// apostrophe inside a name (`O'Brien`, but not the possessive `alicia's`).
//
// `/home` is lower case only (`/Home/End` is a key binding). `/users` in lower
// case is accepted by homeAll only where a path begins: `https://x.example/users/
// octocat` is a URL.
var homePath = regexp.MustCompile(homePrefix + `(` + homeAcct + `)((?:[/\\]{1,8}[\p{L}\p{M}\p{N}._-]+)*)`)

const homePrefix = `(?:[A-Za-z]:[/\\]{1,8}(?i:users|home)|[/\\]{1,8}(?i:users)|[/\\]{1,8}home)[/\\]{1,8}`

const homeAcct = `[\p{L}\p{N}](?:[\p{L}\p{M}\p{N}._@~-]|'\p{L}{3})*`

// homeAll returns the home paths of text, as FindAllStringSubmatchIndex does.
func homeAll(text string) [][]int { return homeAllRe(homePath, text) }

// homeAllRe is homeAll with the pattern chosen: homePath for the gate, rewritePath
// (a wider tail alphabet) for the fix.
func homeAllRe(re *regexp.Regexp, text string) [][]int {
	all := re.FindAllStringSubmatchIndex(text, -1)
	out := all[:0]
	for _, l := range all {
		if !homeOK(text, l) {
			continue
		}
		out = append(out, l)
	}
	return out
}

// homeOK judges the prefix a pattern accepted too freely: a lower-case `/users/`
// begins a path, it does not continue a URL.
func homeOK(text string, l []int) bool {
	p := text[l[0]:l[2]]
	i := 0
	for i < len(p) && (p[i] == '/' || p[i] == '\\') {
		i++
	}
	if strings.HasPrefix(p[i:], "users") && !strings.Contains(p[:i], `\`) {
		// lower case, forward slashes only
		if l[0] > 0 {
			c, _ := utf8.DecodeLastRuneInString(text[:l[0]])
			if unicode.IsLetter(c) || unicode.IsDigit(c) || strings.ContainsRune("/\\._-:%", c) {
				return false
			}
		}
	}
	return true
}

var (
	spacedAny  = regexp.MustCompile(`^((?: [\p{L}\p{M}\p{N}._-]+)+)[/\\]`)
	spacedCap  = regexp.MustCompile(`^((?: \p{Lu}[\p{L}\p{M}\p{N}._-]*)+)[/\\]`)
	spacedEnd  = regexp.MustCompile("^((?: \\p{Lu}[\\p{L}\\p{M}\\p{N}._-]*){1,3})(?:(?m:$)|[\"'`)\\]>,;])")
	tailRe     = regexp.MustCompile(`^(?:[/\\]{1,8}[\p{L}\p{M}\p{N}._@+!~-]+)*`)
	tailNarrow = regexp.MustCompile(`^(?:[/\\]{1,8}[\p{L}\p{M}\p{N}._-]+)*`)
)

// spacedWords reads the words of a spaced account (`C:\Users\Jean Dupont\…`) after
// the first word, which the account pattern stopped at. text[accEnd:] begins at
// the space. A Windows account may be several words of any case when a separator
// follows; a capitalised one may also end a line or sit before a closing quote
// (`cd C:\Users\Jean Dupont`); a Unix one only when every word is capitalised and
// a separator follows. A generic first word is never extended.
func spacedWords(text string, l []int) (words []string, end int) {
	account := trimAccount(text[l[2]:l[3]])
	if account == "" || genericAccounts[account] || l[3] >= len(text) || text[l[3]] != ' ' {
		return nil, l[3]
	}
	win := strings.ContainsAny(text[l[0]:l[2]], `\:`)
	first, _ := utf8.DecodeRuneInString(account)
	var m []int
	rest := text[l[3]:]
	switch {
	case win:
		if m = spacedAny.FindStringSubmatchIndex(rest); m == nil && unicode.IsUpper(first) {
			m = spacedEnd.FindStringSubmatchIndex(rest)
		}
	case unicode.IsUpper(first):
		m = spacedCap.FindStringSubmatchIndex(rest)
	}
	if m == nil {
		return nil, l[3]
	}
	return strings.Fields(rest[m[2]:m[3]]), l[3] + m[3]
}

// homeHit is one home path with everything the gate, the fix and the identities
// need to agree on.
type homeHit struct {
	start, end int      // the span to replace, the tail included
	head       string   // text[start:accountEnd], the spaced words included
	tail       string   // what is kept, `..` escapes applied
	account    string   // the first word of the account
	words      []string // the following words of a spaced account
	escaped    []string // accounts reached by climbing out of the home with `..`
	comps      []string // tail components, for Names
}

// homeScan reads every home path of text.
func homeScan(text string) []homeHit { return homeScanRe(homePath, text) }

func homeScanRe(re *regexp.Regexp, text string) []homeHit {
	var out []homeHit
	last := 0
	tr := tailNarrow
	if re == rewritePath {
		tr = tailRe
	}
	for _, l := range homeAllRe(re, text) {
		if l[0] < last {
			continue
		}
		account := trimAccount(text[l[2]:l[3]])
		if account == "" {
			continue
		}
		h := homeHit{start: l[0], account: account}
		words, accEnd := spacedWords(text, l)
		end, tailS, tailE := l[1], l[4], l[5]
		if len(words) > 0 {
			h.words = words
			t := tr.FindStringIndex(text[accEnd:])
			end, tailS, tailE = accEnd+t[1], accEnd, accEnd+t[1]
		} else {
			accEnd = l[3]
		}
		h.end = end
		h.head = text[l[0]:accEnd]
		h.tail = text[tailS:tailE]
		h.comps, h.escaped = tailWithoutEscapes(tailComponents(h.tail))
		if len(h.escaped) > 0 {
			h.tail = ""
			if len(h.comps) > 0 {
				h.tail = "/" + strings.Join(h.comps, "/")
			}
		}
		last = end
		out = append(out, h)
	}
	return out
}

// tailWithoutEscapes reads a tail's `.` and `..`. A `..` that climbs out of the
// home directory names ANOTHER account (`/Users/alicia/../roberto/x`): the
// component after it is that account, everything up to it is dropped, and the
// rest is the kept tail. A `..` that stays inside the home is left as written.
func tailWithoutEscapes(comps []string) (kept, accounts []string) {
	depth := 0
	escaped := false
	for _, c := range comps {
		if c == ".." {
			if depth--; depth < -1 {
				depth = -1
			}
		} else if c != "." {
			depth++
		}
		if depth < 0 {
			escaped = true
			break
		}
	}
	if !escaped {
		return comps, nil
	}
	depth = 0
	for _, c := range comps {
		switch {
		case c == ".":
		case c == "..":
			if len(kept) > 0 {
				kept = kept[:len(kept)-1]
			} else {
				depth = -1
			}
		case depth < 0:
			accounts = append(accounts, c)
			depth = 0
		default:
			kept = append(kept, c)
		}
	}
	return kept, accounts
}

// namePieces are the words an account is made of: `alicia.dupont` is two people's
// worth of name, and a text that signs `Dupont` discloses the same account.
// Pieces shorter than four bytes are prose.
func namePieces(a string) []string {
	var out []string
	for _, p := range strings.FieldsFunc(a, func(r rune) bool {
		return strings.ContainsRune("_.-@'~ ", r)
	}) {
		if len(p) >= 4 && !isDigits(p) && !genericName(p) {
			out = append(out, p)
		}
	}
	return out
}

func genericName(p string) bool {
	l := strings.ToLower(p)
	return genericAccounts[p] || genericAccounts[l] || genericComponents[p] || genericComponents[l] || genericShare(p)
}

// ids returns every identity of the hit: each account word, the halves of a
// network account, and the pieces of all of them.
func (h homeHit) ids() []string {
	var out []string
	for _, a := range append(append([]string{h.account}, h.words...), h.escaped...) {
		a = trimAccount(a)
		if genericAccounts[a] {
			continue
		}
		out = append(out, accountParts(a)...)
		out = append(out, namePieces(a)...)
	}
	return out
}

var viewEsc = regexp.MustCompile(`(?i)&#(?:x2f|47|x5c|92|x5f|95|x2d|45|x2e|46|x40|64|x20|32);|%(?:2f|5c|5f|2d|2e|20|40)`)

// normView is the text as a reader sees it: the escapes a path is written with in
// HTML and in a URL decoded, the markdown escape of an underscore removed, the
// characters that draw nothing dropped, a letter that is drawn like a Latin one
// written as that one, and compatibility forms (fullwidth, ligatures) composed.
// It is ONLY read for the names a text discloses: its offsets are not the text's.
func normView(text string) string {
	// Plain ASCII holding no escape is its own view: do not copy a text the size of
	// the input four times to learn it.
	if !strings.ContainsAny(text, `%&\`) && isASCII(text) {
		return text
	}
	v := viewEsc.ReplaceAllStringFunc(text, func(s string) string {
		switch strings.ToLower(s) {
		case "&#x2f;", "&#47;", "%2f":
			return "/"
		case "&#x5c;", "&#92;", "%5c":
			return `\`
		case "&#x5f;", "&#95;", "%5f":
			return "_"
		case "&#x2d;", "&#45;", "%2d":
			return "-"
		case "&#x2e;", "&#46;", "%2e":
			return "."
		case "&#x40;", "&#64;", "%40":
			return "@"
		}
		return " "
	})
	v = mdEscape.ReplaceAllString(v, "$1$2")
	v = strings.Map(func(r rune) rune {
		if ignorable(r) {
			return -1
		}
		if c, ok := confusables[unicode.ToLower(r)]; ok {
			if unicode.IsUpper(r) {
				return unicode.ToUpper(c)
			}
			return c
		}
		return r
	}, v)
	return norm.NFKC.String(v)
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

var mdEscape = regexp.MustCompile(`([\p{L}\p{N}])\\([_.-])`)

// views returns text and, when it differs, its normalised view.
func views(text string) []string {
	if v := normView(text); v != text {
		return []string{text, v}
	}
	return []string{text}
}
