package privpath

import (
	"html"
	"net/url"
	"regexp"
	"strconv"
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
var homePath = regexp.MustCompile(homePrefix + `(` + homeAcct + `)((?:[/\\]{1,8}[\p{L}\p{M}\p{N}._` + invisible + `-]+)*)`)

// (A division or fraction slash, U+2215 and U+2044, is folded to `/` by
// normView: those paths are read in the view, not here.)
const homePrefix = `(?:[A-Za-z]:[/\\]{1,8}(?i:users|home)|[/\\]{1,8}(?i:users)|[/\\]{1,8}home)[/\\]{1,8}`

// invisible is the class of characters that draw nothing (see ignorable). An
// account `a<U+200B>licia` is one account to the reader: the pattern must not
// stop at the character the name set already learned to skip (round 5).
const invisible = `\x{AD}\x{34F}\x{61C}\x{115F}\x{1160}\x{180B}-\x{180F}\x{200B}-\x{200F}\x{202A}-\x{202E}\x{2060}-\x{206F}\x{3164}\x{FE00}-\x{FE0F}\x{FEFF}\x{FFA0}\x{FFF0}-\x{FFF8}\x{E0000}-\x{E0FFF}`

const homeAcct = `[\p{L}\p{N}](?:[\p{L}\p{M}\p{N}._@~` + invisible + `-]|'\p{L}{3})*`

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
	tailRe     = regexp.MustCompile(`^(?:[/\\]{1,8}[\p{L}\p{M}\p{N}._@+!~` + invisible + `-]+)*`)
	tailNarrow = regexp.MustCompile(`^(?:[/\\]{1,8}[\p{L}\p{M}\p{N}._` + invisible + `-]+)*`)
	// A lower-case spaced account (`/home/jean dupont/x`, `cd C:\Users\jean
	// dupont`): at most two further words, none a word of prose.
	spacedLow    = regexp.MustCompile(`^((?: [\p{L}\p{M}\p{N}._-]+){1,2})[/\\]`)
	spacedLowEnd = regexp.MustCompile("^((?: [\\p{L}\\p{M}\\p{N}._-]+){1,2})(?:(?m:$)|[\"'`)\\]>,;])")
)

// proseWords are words that follow an account in a sentence, never part of one:
// `C:\Users\alice is here` is not the account « alice is here ».
var proseWords = map[string]bool{
	"is": true, "are": true, "was": true, "were": true, "the": true, "and": true,
	"or": true, "to": true, "in": true, "on": true, "at": true, "for": true,
	"with": true, "from": true, "of": true, "a": true, "an": true, "it": true,
	"not": true, "but": true, "has": true, "have": true, "can": true, "will": true,
	"est": true, "et": true, "le": true, "la": true, "les": true, "de": true,
	"du": true, "des": true, "un": true, "une": true, "ou": true, "dans": true,
	"sur": true, "pour": true, "que": true, "qui": true, "ne": true, "pas": true,
}

func hasProseWord(s string) bool {
	for _, w := range strings.Fields(s) {
		if proseWords[strings.ToLower(w)] {
			return true
		}
	}
	return false
}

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
		if m == nil {
			if m = spacedLowEnd.FindStringSubmatchIndex(rest); m != nil && hasProseWord(rest[m[2]:m[3]]) {
				m = nil
			}
		}
	case unicode.IsUpper(first):
		m = spacedCap.FindStringSubmatchIndex(rest)
	}
	if m == nil && !win {
		if m = spacedLow.FindStringSubmatchIndex(rest); m != nil && hasProseWord(rest[m[2]:m[3]]) {
			m = nil
		}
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

// viewOnlyHomes returns the home paths a reader sees in vline (the normalised view
// of line) whose account the raw line does not show as such: a path spelled in
// escapes (`%2FUsers%2Falicia`), or an account an escape cuts in two
// (`/Users/a&#108;icia`, raw account `a`, seen account `alicia`).
//
// ⛔ Round 6: the gate scanned the raw line for paths and the view for names only,
// so a path that exists only in the view was no finding, and a fix that rewrote
// the first piece of such an account was certified by a re-scan that found the
// rest unrecognisable.
func viewOnlyHomes(re *regexp.Regexp, line, vline string) []homeHit {
	raw := map[string]bool{}
	for _, h := range homeScanRe(re, line) {
		raw[h.account] = true
	}
	var out []homeHit
	for _, h := range homeScanRe(re, vline) {
		if raw[h.account] || (genericAccounts[h.account] && len(h.escaped) == 0) {
			continue
		}
		out = append(out, h)
	}
	return out
}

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
		if len(h.words) == 0 && len(h.escaped) == 0 && len(h.comps) > 0 && !genericAccounts[account] && !genericAccounts[strings.ToLower(account)] && domainLike(account) && !genericName(h.comps[0]) {
			// `/home/CONTOSO/jdupont/…` (winbind): the first component is the
			// account, the one before it is only the realm.
			h.escaped = []string{h.comps[0]}
			h.comps = h.comps[1:]
		}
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

// realmTLDs end a DNS realm written as a home directory.
var realmTLDs = map[string]bool{
	"com": true, "org": true, "net": true, "edu": true, "gov": true, "local": true,
	"lan": true, "corp": true, "internal": true, "example": true, "test": true,
	"fr": true, "de": true, "uk": true, "io": true, "eu": true, "intra": true,
}

// domainLike reports whether an account is a Windows domain or a DNS realm
// (`CONTOSO`, `contoso.example`) that a winbind home directory puts before the
// account: three or more capitals, or labels ending in a known top level.
func domainLike(a string) bool {
	if len(a) >= 3 && a == strings.ToUpper(a) && strings.ToLower(a) != a {
		return true
	}
	if i := strings.LastIndexByte(a, '.'); i > 0 {
		return realmTLDs[strings.ToLower(a[i+1:])]
	}
	return false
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

var (
	// numEnt is an HTML numeric reference in any padding and any length
	// (`&#47;`, `&#047;`, `&#x002F;`): HTML 5, section 13.2.5.80, reads digits
	// without a bound.
	//
	// ⛔ Round 6: the closing `;` is optional (a parse error, still decoded) and the
	// padding has no bound. ParseUint gives its largest value on overflow, which
	// decodeRune refuses, so a long run of zeros is read in linear time.
	numEnt = regexp.MustCompile(`(?i)&#(?:x([0-9a-f]+)|([0-9]+));?`)
	// namedEnt is a named reference a path is spelled with (WHATWG named
	// character references).
	namedEnt = regexp.MustCompile(`&(?:sol|bsol|lowbar|hyphen|dash|period|commat|nbsp|shy|Tab|plus|ast|midast);`)
	// anyNamedEnt is every other `&name;`, decoded by html.UnescapeString
	// (`&eacute;` in an account is part of the account).
	anyNamedEnt = regexp.MustCompile(`&[A-Za-z][A-Za-z0-9]{1,31};`)
	pctRun      = regexp.MustCompile(`(?:%[0-9A-Fa-f]{2})+`)
	uEsc        = regexp.MustCompile(`\\u([0-9a-fA-F]{4})`)
	emphasis    = regexp.MustCompile(`([\p{L}\p{N}])\*{1,3}([\p{L}\p{N}])`)
	plusJoin    = regexp.MustCompile(`(\p{L})\+(\p{L})`)
)

var namedEntValue = map[string]string{
	"&sol;": "/", "&bsol;": `\`, "&lowbar;": "_", "&hyphen;": "-", "&dash;": "-",
	"&period;": ".", "&commat;": "@", "&nbsp;": " ", "&shy;": "", "&Tab;": " ",
	"&plus;": "+", "&ast;": "*", "&midast;": "*",
}

// decodeRune turns a code point into text, or keeps the original when it is a
// control character (a decoded newline would move every line of the view) or not
// a character.
func decodeRune(n uint64, orig string) string {
	if n < 0x20 || n == 0x7f || n > 0x10FFFF || !utf8.ValidRune(rune(n)) {
		return orig
	}
	return string(rune(n))
}

// decodeEscapes reads the spellings a text hides a character in: numeric and
// named HTML references, percent escapes (also doubly encoded: `%252F`) and the
// JSON `\uXXXX`.
func decodeEscapes(v string) string {
	v = numEnt.ReplaceAllStringFunc(v, func(s string) string {
		m := numEnt.FindStringSubmatch(s)
		var n uint64
		var err error
		if m[1] != "" {
			n, err = strconv.ParseUint(m[1], 16, 32)
		} else {
			n, err = strconv.ParseUint(m[2], 10, 32)
		}
		_ = err // out of range: ParseUint gives its largest value, which decodeRune refuses
		return decodeRune(n, s)
	})
	v = namedEnt.ReplaceAllStringFunc(v, func(s string) string { return namedEntValue[s] })
	v = anyNamedEnt.ReplaceAllStringFunc(v, func(s string) string {
		d := html.UnescapeString(s)
		if d == s || strings.ContainsAny(d, "\x00\x01\x02\x03\x04\x05\x06\x07\x08\x09\x0a\x0b\x0c\x0d\x7f") || len(d) > len(s) {
			return s // unknown, or a control (a decoded newline would move every line)
		}
		return d
	})
	for i := 0; i < 3 && strings.Contains(v, "%25"); i++ {
		v = strings.ReplaceAll(v, "%25", "%")
	}
	v = pctRun.ReplaceAllStringFunc(v, func(s string) string {
		d, err := url.PathUnescape(s)
		if err != nil || strings.ContainsAny(d, "\x00\x01\x02\x03\x04\x05\x06\x07\x08\x09\x0a\x0b\x0c\x0d\x7f") {
			return s
		}
		return d
	})
	return uEsc.ReplaceAllStringFunc(v, func(s string) string {
		// Four hex digits always parse; a surrogate is refused by decodeRune.
		n, _ := strconv.ParseUint(s[2:], 16, 32)
		return decodeRune(n, s)
	})
}

// normView is the text as a reader sees it: the escapes a path is written with in
// HTML and in a URL decoded, the markdown escape of an underscore removed, the
// characters that draw nothing dropped, a letter that is drawn like a Latin one
// written as that one, and compatibility forms (fullwidth, ligatures) composed.
// It is ONLY read for the names a text discloses: its offsets are not the text's.
func normView(text string) string {
	// Plain ASCII holding no escape is its own view: do not copy a text the size of
	// the input four times to learn it.
	if !strings.ContainsAny(text, `%&\*+`) && isASCII(text) {
		return text
	}
	v := decodeEscapes(text)
	v = mdEscape.ReplaceAllString(v, "$1$2")
	v = emphasis.ReplaceAllString(v, "$1$2")
	v = plusJoin.ReplaceAllString(v, "$1 $2")
	v = strings.Map(func(r rune) rune {
		if ignorable(r) {
			return -1
		}
		switch r {
		case 0x2215, 0x2044, 0x29F8: // division slash, fraction slash, big solidus
			return '/'
		case 0x2216, 0x29F5: // set minus, reverse solidus operator
			return '\\'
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

var mdEscape = regexp.MustCompile(`([\p{L}\p{N}])\\([_. -])`)

// views returns text and, when it differs, its normalised view.
func views(text string) []string {
	if v := normView(text); v != text {
		return []string{text, v}
	}
	return []string{text}
}
