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
	var out [][]int
	for pos := 0; pos <= len(text); {
		l := re.FindStringSubmatchIndex(text[pos:])
		if l == nil {
			break
		}
		for k := range l {
			if l[k] >= 0 {
				l[k] += pos
			}
		}
		if letterDrive(text, l[0]) {
			// `file:///Users/x`: the `e:` is the end of a word, not a drive.
			// Look again from the colon on, where the path begins.
			pos = l[0] + 2
			continue
		}
		pos = l[1]
		if l[1] == l[0] {
			pos++
		}
		if homeOK(text, l) {
			out = append(out, l)
		}
	}
	return out
}

// letterDrive reports whether the match at i opens with a drive letter that
// follows another letter (`file:`, `http:`): that is a scheme, not a drive (N1).
func letterDrive(text string, i int) bool {
	// A scheme is followed by `//`; `host:/home/x` (scp) is not one, and its last
	// letter is kept as the drive it has always been read as.
	if i+3 >= len(text) || text[i+1] != ':' || text[i+2] != '/' || text[i+3] != '/' || i == 0 {
		return false
	}
	r, _ := utf8.DecodeLastRuneInString(text[:i])
	return unicode.IsLetter(r)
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
			if c == ':' && strings.HasSuffix(strings.ToLower(text[:l[0]]), "file:") && i >= 3 {
				return true // `file:///users/x`: a local path (N1)
			}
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
	return spacedWordsWin(text, l, strings.ContainsAny(text[l[0]:l[2]], `\:`))
}

// spacedWordsWin is spacedWords with the Windows reading decided by the caller,
// so a caller that walks many accounts of one line scans the prefix once
// (Round 13: rescanning it from the start of the tail was quadratic).
func spacedWordsWin(text string, l []int, win bool) (words []string, end int) {
	account := trimAccount(text[l[2]:l[3]])
	if account == "" || genericAccounts[account] || l[3] >= len(text) || text[l[3]] != ' ' {
		return nil, l[3]
	}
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

// braceAcct is one account of a brace list, anchored where it is tried.
// braceOpen finds a `{` that opens a list right after a home root, in the raw
// line, with the account that follows it (group 1) when there is one.
var (
	braceAcct = regexp.MustCompile(`^[\p{L}\p{N}](?:[\p{L}\p{M}\p{N}._@~` + invisible + `-])*`)
	braceOpen = regexp.MustCompile(homePrefix + `(?:\.[/\\]{1,8}|[\t"'` + "`" + `\[(<{])*\{[ \t{]*(` + homeAcct + `)?`)
)

// braceList reads the rest of a brace list after its first account, as the view
// reads it (the opening braces are dropped there): `,bob,carol}`, `, bob}`,
// `,{bob,carol}}`, or just `}` for a list of one. It returns the bytes up to the
// last closing brace of the list and the accounts after the first.
//
// ⛔ Round 8 (D1): the first version took only `,acct` with no space and no
// nesting; `{alicia, bobbyx}` left bobbyx in the text and the gate silent. A
// separator is any run of spaces, tabs, commas and braces; a closing brace ends
// the list unless the run goes on with a comma or an opening brace.
func braceList(s string) (n int, accts []string) {
	var pend []string
	end := 0
	for pos := 0; pos < len(s); {
		j, last, more := pos, -1, false
		for j < len(s) && strings.IndexByte(" \t,{}", s[j]) >= 0 {
			switch s[j] {
			case '}':
				last, more = j, false
			case ',', '{':
				more = true
			}
			j++
		}
		if j == pos || (last < 0 && !more) {
			break // no separator, or only blanks: the list is over
		}
		if last >= 0 {
			n, accts = last+1, append([]string(nil), pend...)
			if !more {
				break
			}
		}
		a := braceAcct.FindString(s[j:])
		if a == "" {
			break
		}
		pend = append(pend, trimAccount(a))
		pos = j + len(a)
		if n == 0 {
			// No closing brace yet: an unclosed list still names these accounts, and
			// hunting them is the safe reading (`{alicia, bobbyx/notes`).
			end, accts = pos, append([]string(nil), pend...)
		}
	}
	if n == 0 {
		n = end
	}
	return n, accts
}

// braceOpens counts the lists of a raw line that the reader would see opening
// after a home root, with an account that is not generic or none at all: each
// must be read by braceList, or the line is refused (D1).
func braceOpens(line string) [][2]int {
	var out [][2]int
	for _, l := range braceOpen.FindAllStringSubmatchIndex(line, -1) {
		// No account after the brace (`{{ .User }}`, a template): nothing to hunt.
		if l[2] < 0 || genericAccounts[strings.ToLower(trimAccount(line[l[2]:l[3]]))] {
			continue
		}
		out = append(out, [2]int{l[0], l[1]})
	}
	return out
}

// braceRead counts the lists homeScan read in line (a view), by their first account.
func braceRead(line string) int {
	k := 0
	for _, h := range homeScan(line) {
		if h.listLen > 0 && !genericAccounts[strings.ToLower(h.listFirst)] {
			k++
		}
	}
	return k
}

// homeHit is one home path with everything the gate, the fix and the identities
// need to agree on.
type homeHit struct {
	start, end int      // the span to replace, the tail included
	head       string   // text[start:accountEnd], the spaced words included
	tail       string   // what is kept, `..` escapes applied
	account    string   // the first word of the account
	words      []string // the following words of a spaced account
	more       []string // the other accounts of a brace list `{a,b}` (#581)
	listFirst  string   // the first token of the brace list, before any promotion
	listLen    int      // bytes from the end of head to the closing brace, or 0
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
	// ⛔ Round 7: counted, not a set. `/Users/alicia/x and /Users/a&#108;icia/y`
	// holds the account twice in the view and once in the raw line: the second
	// occurrence is the one the escape hides, and a set would pass it.
	raw := map[string]int{}
	for _, h := range homeScanRe(re, line) {
		raw[h.account]++
	}
	var out []homeHit
	for _, h := range homeScanRe(re, vline) {
		if genericAccounts[h.account] && len(h.escaped) == 0 {
			continue
		}
		if raw[h.account] > 0 {
			raw[h.account]--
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
		if len(words) == 0 {
			// ⛔ #581: `/Users/{alicia,bob}/x`. The view drops the `{` (prefixNoise), so
			// the list reaches here as `alicia,bob}`: every account in it is hunted
			// and the head covers the whole list, so no account is left and nothing
			// of the list is left half-written.
			if n, accts := braceList(text[l[3]:]); n > 0 {
				h.more = accts
				h.listLen = n
				h.listFirst = account
				if genericAccounts[strings.ToLower(account)] {
					// `{user, alicia}`: the list is private for its other accounts.
					for k, a := range accts {
						if !genericAccounts[strings.ToLower(a)] {
							h.account = a
							h.more = append(append([]string(nil), accts[:k]...), accts[k+1:]...)
							break
						}
					}
				}
				t := tr.FindStringIndex(text[l[3]+n:])
				end, tailS, tailE = l[3]+n+t[1], l[3]+n, l[3]+n+t[1]
			}
		}
		h.end = end
		h.head = text[l[0]:accEnd]
		h.tail = text[tailS:tailE]
		raw := tailComponents(h.tail)
		var endsInAccount bool
		h.comps, h.escaped, endsInAccount = tailLevels(raw)
		// ⛔ Round 10: an account reached by climbing out of the home may be several
		// words (`/Users/a/../Jean Dupont/x`); the tail pattern stops at the space,
		// so the same multi-word reading as for a direct account applies here.
		// The words and what follows them are read again as the rest of the tail.
		// ⛔ Round 13: ONCE was not enough. The re-read tail may climb again and
		// reach a second multi-word account, so the read repeats while the last
		// component is an account; every pass consumes at least one word, so the
		// passes are bounded by the length of the text.
		// The walk over the components and the Windows test are carried from pass to
		// pass, so the whole loop is linear in the line.
		if endsInAccount && tailE < len(text) && len(raw) > 0 {
			var w levelWalk
			for _, c := range raw {
				w.feed(c)
			}
			var extra []string
			pos, scanned, win := tailE, tailS, false
			for w.lastAcct && pos < len(text) {
				lastComp := raw[len(raw)-1]
				as := pos - len(lastComp)
				if as < tailS || text[as:pos] != lastComp {
					break
				}
				if as > scanned {
					win = win || strings.ContainsAny(text[scanned:as], `\:`)
					scanned = as
				}
				ws, wEnd := spacedWordsWin(text, []int{as, as, as, pos}, win)
				if len(ws) == 0 {
					break
				}
				t := tr.FindStringIndex(text[wEnd:])
				more := tailComponents(text[wEnd : wEnd+t[1]])
				raw = append(raw, more...)
				for _, c := range more {
					w.feed(c)
				}
				extra = append(extra, ws...)
				pos = wEnd + t[1]
				end = pos
				h.end = end
			}
			h.comps, h.escaped = w.kept, append(w.accounts, extra...)
		}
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
	kept, accounts, _ = tailLevels(comps)
	return kept, accounts
}

// tailLevels is tailWithoutEscapes that also says whether the LAST component is
// an account: the one place a multi-word account may continue past the tail.
func tailLevels(comps []string) (kept, accounts []string, lastIsAccount bool) {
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
		return comps, nil, false
	}
	// level 0: inside a home; -1: in the home root (`/home`), the next name is an
	// account; -2: at `/`, where POSIX 4.16 lets `..` refer to the root itself, so
	// any number of further climbs stays here. At `/` a `home` or `Users` is the
	// home root again; any other name is skipped while looking for that root (the
	// account may hide behind it: `/mnt/home/b`) but is NOT hunted: only the name in
	// the account position is an account, so `share` and `doc` stay words of prose.
	// When no account follows, the tail is not rebuilt and the name stays in the
	// printed path (`~/../../srv/x`): a name under `/srv` is not a home.
	var w levelWalk
	for _, c := range comps {
		w.feed(c)
	}
	return w.kept, w.accounts, w.lastAcct
}

// levelWalk is the second half of tailLevels as a state that takes one component
// at a time, so a caller that extends the tail reads each component once.
type levelWalk struct {
	level    int
	kept     []string
	accounts []string
	lastAcct bool // the component just fed was an account
}

func (w *levelWalk) feed(c string) {
	w.lastAcct = false
	switch {
	case c == ".":
	case c == "..":
		if w.level == 0 && len(w.kept) > 0 {
			w.kept = w.kept[:len(w.kept)-1]
		} else if w.level > -2 {
			w.level--
		}
	case w.level == -2:
		if homeRootName(c) {
			w.level = -1
		}
	case w.level == -1:
		w.accounts = append(w.accounts, c)
		w.level = 0
		w.lastAcct = true
	default:
		w.kept = append(w.kept, c)
	}
}

// homeRootName reports whether c is the POSIX directory that holds the homes.
func homeRootName(c string) bool {
	return strings.EqualFold(c, "home") || strings.EqualFold(c, "Users")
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
	for _, a := range append(append(append([]string{h.account}, h.words...), h.more...), h.escaped...) {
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
	anyNamedEnt = regexp.MustCompile(`&[A-Za-z][A-Za-z0-9]{1,31};?`)
	pctRun      = regexp.MustCompile(`(?:%[0-9A-Fa-f]{2})+`)
	uEsc        = regexp.MustCompile(`\\u([0-9a-fA-F]{4})`)
	emphasis    = regexp.MustCompile(`([\p{L}\p{N}_])\*+([\p{L}\p{N}_])`)
	plusJoin    = regexp.MustCompile(`(\p{L})\+(\p{L})`)
	// pct25 is a run of encoded percent signs: `%252F` read to a fixpoint is `%2F`
	// whatever the depth, in one linear pass (round 7: the loop stopped at three).
	pct25 = regexp.MustCompile(`%(?:25)+`)
	// prefixNoise is what a reader skips between the root of a home path and its
	// account: `.` components, quotes, a code-span or list opener, a tab. The
	// account is the next letter. prefixLink is a markdown link in that place.
	prefixNoise = regexp.MustCompile(`(` + homePrefix + `)((?:\.[/\\]{1,8}|[\t"'` + "`" + `{\[(<])+)([\p{L}\p{N}])`)
	prefixLink  = regexp.MustCompile(`(` + homePrefix + `)\[([^\]\n]{1,64})\]\([^)\n]{0,256}\)`)
)

// prefixNoiseValue and prefixLinkValue keep the root and the account the reader
// reads, and drop what stands between.
func prefixNoiseValue(s string) string {
	m := prefixNoise.FindStringSubmatch(s)
	return m[1] + m[3]
}

func prefixLinkValue(s string) string {
	m := prefixLink.FindStringSubmatch(s)
	return m[1] + m[2]
}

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
	v = numEnt.ReplaceAllStringFunc(v, numEntValue)
	v = namedEnt.ReplaceAllStringFunc(v, func(s string) string { return namedEntValue[s] })
	v = anyNamedEnt.ReplaceAllStringFunc(v, anyNamedValue)
	if strings.Contains(v, "%25") {
		v = pct25.ReplaceAllString(v, "%")
	}
	v = pctRun.ReplaceAllStringFunc(v, pctValue)
	return uEsc.ReplaceAllStringFunc(v, uEscValue)
}

func numEntValue(s string) string {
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
}

func anyNamedValue(s string) string {
	d := html.UnescapeString(s)
	if d == s || strings.ContainsAny(d, "\x00\x01\x02\x03\x04\x05\x06\x07\x08\x09\x0a\x0b\x0c\x0d\x7f") || len(d) > len(s) {
		return s // unknown, or a control (a decoded newline would move every line)
	}
	return d
}

func pctValue(s string) string {
	d, err := url.PathUnescape(s)
	if err != nil || strings.ContainsAny(d, "\x00\x01\x02\x03\x04\x05\x06\x07\x08\x09\x0a\x0b\x0c\x0d\x7f") {
		return s
	}
	return d
}

func uEscValue(s string) string {
	// Four hex digits always parse; a surrogate is refused by decodeRune.
	n, _ := strconv.ParseUint(s[2:], 16, 32)
	return decodeRune(n, s)
}

// viewRune is the per-character step of normView.
func viewRune(r rune) rune {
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
}

// normView is the text as a reader sees it: the escapes a path is written with in
// HTML and in a URL decoded, the markdown escape of an underscore removed, the
// characters that draw nothing dropped, a letter that is drawn like a Latin one
// written as that one, and compatibility forms (fullwidth, ligatures) composed.
// It is ONLY read for the names a text discloses: its offsets are not the text's.
func normView(text string) string {
	// Plain ASCII holding no escape is its own view: do not copy a text the size of
	// the input four times to learn it.
	// The prefix stages need one of their marks: a text with none is not matched
	// against them (a regex pass over a big line allocates its state).
	if !strings.ContainsAny(text, `%&\*+`) && isASCII(text) &&
		(!strings.ContainsAny(text, ".\t\"'`{[(<") || (!prefixNoise.MatchString(text) && !prefixLink.MatchString(text))) {
		return text
	}
	v := decodeEscapes(text)
	// ⛔ Round 7: a mark consumes the letter after it, so two in a row (`a*l*icia`,
	// `ali\_\_cia`) were half stripped. Strip to a fixpoint: every pass that changes
	// the text shortens it.
	for {
		n := mdEscape.ReplaceAllString(v, "$1$2")
		n = mdDrop.ReplaceAllString(n, "$1")
		n = emphasis.ReplaceAllString(n, "$1$2")
		if n == v {
			break
		}
		v = n
	}
	v = plusJoin.ReplaceAllString(v, "$1 $2")
	v = strings.Map(viewRune, v)
	v = norm.NFKC.String(v)
	v = prefixNoise.ReplaceAllStringFunc(v, prefixNoiseValue)
	return prefixLink.ReplaceAllStringFunc(v, prefixLinkValue)
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// mdEscape is a backslash escape of an ASCII punctuation mark (CommonMark 2.4),
// the slash and the backslash excepted: they are path separators. The mark before
// it may itself be punctuation, an escape just stripped.
var mdEscape = regexp.MustCompile(`([\p{L}\p{N}_.-])\\([_. -])`)

// mdDrop is the escape of any other punctuation mark (`a\!licia`, `a\*licia`): no
// account holds it, so the reader's view drops it, and the account reads whole.
var mdDrop = regexp.MustCompile("([\\p{L}\\p{N}_.-])\\\\[!-,:-@\\[\\]-^`{-~]")

// views returns text and, when it differs, its normalised view.
func views(text string) []string {
	if v := normView(text); v != text {
		return []string{text, v}
	}
	return []string{text}
}
