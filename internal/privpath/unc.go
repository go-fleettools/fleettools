package privpath

import (
	"regexp"
	"sort"
	"strings"
)

// A Windows share, in every spelling a text holds it in.
//
// ⛔ The alphabets are Unicode letters, combining marks and digits: a host or a
// share is as often written in the user's language as an account is
// (`\\serveur\josé$\…`), and a decomposed (NFD) name carries marks (UAX #15).
//
// ⛔ ONE pattern, tolerant of the spelling, and the spelling is judged after:
//   - the lead is two or more separators of either kind (`\\`, the JSON-escaped
//     `\\\\`, the Go-literal `\\\\\\\\`, the forward `//host/share/…`, a mix), or
//     the long form `\\?\UNC\`;
//   - between the host, the share and the tail the separator is any run of
//     either kind (`\\host\\share\\x`, `\\host\share/x`);
//   - a share may be several words (`\\host\Alicia Dupont\x`).
//
// Round 4 had a pattern per spelling and every spelling it had not listed went
// through unreported; the gate then certified the output. RE2 has no look-behind,
// so the character before the lead is CAPTURED and judged in Go.
//
// ⛔⛔ IT MUST NOT MATCH TeX. `\\` is a line break in LaTeX and an escaped
// backslash in every Go string literal, so `\\hbox\scriptstyle` has a four-letter
// "host" and an eleven-letter "share". What separates them is that this package
// is about a PATH ON A FILE SYSTEM, and a path has a path in it: a third
// component is required (`\\par\noindent` has two, `\\FILESERVER\alicia$\thesis\
// main.tex` has four).
//
// ⛔ A lead made only of forward slashes (`//host/share/x`) is also a comment, a
// URL without its scheme and a Go import alias. It needs exactly two slashes, no
// word character, colon or separator before it, and a host that is not a
// directory every Unix has.
const (
	uncHost  = `[\p{L}\p{M}\p{N}._-]{2,}`
	uncShare = `[\p{L}\p{M}\p{N}._$-]{2,}(?: [\p{L}\p{M}\p{N}._$-]+){0,2}`
	uncComp  = `[\p{L}\p{M}\p{N}._-]+`
	uncSep   = `[/\\]{1,8}`
)

// uncServer is a host name, or an IPv6 literal (`\\[fe80::1]\share`), with the
// WebDAV suffixes `@SSL`, `@SSL@443`, `@8080` (not part of the name).
const (
	uncServer = `(` + uncHost + `|\[[0-9A-Fa-f:.]{2,45}\])(?:@(?i:ssl)(?:@[0-9]+)?|@[0-9]+)?`
)

// The tail is optional: `net use Z: \\host\acct$` names a share root. uncAll
// refuses a root that is not unmistakably a share (TeX: `\\par\noindent`).
var uncRe = regexp.MustCompile(`(^|[\s\S])(\\\\\?\\UNC\\|[/\\]{2,16})` + uncServer + uncSep + `(` + uncShare + `)((?:` + uncSep + uncComp + `)*)`)

// uncSchemeRe is a share written as a URL: `file://host/share/x`,
// `smb://host/share`, RFC 8089 section 3 (the host of a file URI).
var uncSchemeRe = regexp.MustCompile(`(?i)(?:^|[^\p{L}\p{N}])(?:file|smb|cifs|afp|dav|davs)://` + uncServer + `/(` + `[\p{L}\p{M}\p{N}._$-]{2,}` + `)((?:/` + uncComp + `)*)`)

// uncDirs are the top-level directories of a Unix system: `//usr/lib/x` is a
// path with a doubled slash, not a server called `usr`.
var uncDirs = map[string]bool{
	"usr": true, "etc": true, "var": true, "home": true, "tmp": true, "opt": true,
	"bin": true, "dev": true, "proc": true, "sys": true, "mnt": true, "lib": true,
	"srv": true, "root": true, "sbin": true, "run": true, "boot": true, "media": true,
	"users": true, "volumes": true, "library": true, "applications": true,
	"system": true, "private": true,
}

// uncMatch is one share found in a text, by byte offsets.
type uncMatch struct {
	start, end     int // the whole path
	hostS, hostE   int // the server (private)
	shareS, shareE int // the share (private)
	tailS, tailE   int // the document path (kept)
	text           string
}

func (u uncMatch) host() string  { return u.text[u.hostS:u.hostE] }
func (u uncMatch) share() string { return u.text[u.shareS:u.shareE] }
func (u uncMatch) tail() string  { return u.text[u.tailS:u.tailE] }
func (u uncMatch) whole() string { return u.text[u.start:u.end] }

// uncAll returns every share in text, in order, without overlaps.
func uncAll(text string) []uncMatch {
	var all []uncMatch
	for _, l := range uncRe.FindAllStringSubmatchIndex(text, -1) {
		lead := text[l[4]:l[5]]
		start := l[4]
		if !strings.Contains(lead, "/") && len(lead)%2 == 1 && len(lead) >= 3 {
			// An odd run: a stray backslash (an escape or a line break) glued
			// to a UNC lead. Judge the even run that starts one byte later, never
			// drop the share (round 5: `\\\host\acct$\x` leaked the account).
			start++
			lead = lead[1:]
		}
		if !uncLeadOK(text, l, lead) {
			continue
		}
		m := uncMatch{start, l[1], l[6], l[7], l[8], l[9], l[10], l[11], text}
		if m.tailS == m.tailE && !shareRoot(&m) {
			continue
		}
		all = append(all, m)
	}
	for _, l := range uncSchemeRe.FindAllStringSubmatchIndex(text, -1) {
		host := strings.ToLower(text[l[2]:l[3]])
		if host == "localhost" || uncDirs[host] {
			continue
		}
		m := uncMatch{l[2], l[1], l[2], l[3], l[4], l[5], l[6], l[7], text}
		if m.tailS == m.tailE && strings.HasSuffix(strings.ToLower(text[l[0]:l[2]]), "file://") {
			continue // `file://host/dir` with no document: a plain host
		}
		all = append(all, m)
	}
	if len(all) > 1 {
		sort.Slice(all, func(i, j int) bool { return all[i].start < all[j].start })
		kept := all[:1]
		for _, m := range all[1:] {
			if m.start >= kept[len(kept)-1].end {
				kept = append(kept, m)
			}
		}
		all = kept
	}
	return all
}

// shareRoot judges a share written with no document path: only a share name
// ending in `$` (an administrative or hidden share) or one the text quotes is a
// share; `\\par\noindent` is TeX. The share is cut at its first word.
func shareRoot(m *uncMatch) bool {
	s := m.share()
	if i := strings.IndexByte(s, ' '); i >= 0 {
		s = s[:i]
		m.shareE = m.shareS + i
		m.end = m.shareE
		m.tailS, m.tailE = m.shareE, m.shareE
	}
	if strings.HasSuffix(s, "$") {
		return true
	}
	t := m.text
	q := m.start > 0 && (t[m.start-1] == '"' || t[m.start-1] == '\'')
	return q && m.end < len(t) && (t[m.end] == '"' || t[m.end] == '\'')
}

// uncLeadOK judges the lead and the character before it (group 1).
func uncLeadOK(text string, l []int, lead string) bool {
	if !strings.Contains(lead, "/") {
		// Backslashes only. An odd run (`\\\hbox`) is a TeX line break glued to a
		// control sequence, so the run must be even: the plain `\\`, the JSON
		// `\\\\` and the Go-literal `\\\\\\\\`.
		return len(lead)%2 == 0
	}
	if before := text[l[2]:l[3]]; before != "" {
		c := before[0]
		if c == ':' || c == '/' || c == '\\' || c == '.' || c == '_' || c == '-' || c >= 0x80 || isASCIIWord(c) {
			return false
		}
	}
	if !strings.Contains(lead, `\`) {
		if len(lead) != 2 {
			return false
		}
		host := strings.ToLower(text[l[6]:l[7]])
		if uncDirs[host] {
			return false
		}
	}
	return true
}

func isASCIIWord(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// tailComponents splits a share's document path, in any spelling.
func tailComponents(tail string) []string {
	return strings.FieldsFunc(tail, func(r rune) bool { return r == '\\' || r == '/' })
}
