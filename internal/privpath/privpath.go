// Package privpath finds, and redacts, the paths, account names and document
// names of a person's own file system in text that is about to be published.
//
// ⛔⛔ WHY IT EXISTS. On 2026-11-09 three issues were filed on go-tex/engine
// whose bodies each carried `/Users/<account>/Documents/<project>/<file>.tex` —
// the reporter's home directory, their account name, their directory layout and
// the name of a document they had not published. Nobody noticed until the user
// asked "did you leak my name". Editing the bodies does not undo it: GitHub
// keeps the original under "edited" for anyone who opens the history, so the
// only real remedy is to delete and re-create.
//
// The prose was accurate and useful; the path was decoration. That is the shape
// to catch — a citation of WHERE a measurement was taken, on a machine nobody
// else can reach, where the measurement itself is the content.
//
// ⛔ The rule it enforces, in the user's words: "pas de leak de nom ni de
// chemin/nom de fichier sur un file system utilisateur". User decision
// 2026-12-10: the account, the host and the share (UNC) are PRIVATE; the
// private PREFIX of a path is replaced, while document and folder names are
// KEPT (they are public text a reader needs). Each private identity also has
// to be caught ON ITS OWN, away from the path that revealed it: the leak had
// the path in the measurement section and the bare account in a session label
// below.
//
// ⛔ It is a GATE and not a lint, so its default is refusal. Every program that
// sends a body to a forge asks this package first, before the call, because the
// cost of a false negative is unrecallable and the cost of a false positive is
// one flag.
package privpath

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Finding is one place a text names a person's own file system.
type Finding struct {
	Line  int    // 1-indexed
	Col   int    // 1-indexed byte column, so an author can find it without being shown it
	Match string // the exact text matched
	Kind  string // "home path", "unc path", "account name", "document name", "name"
	Why   string // what a reader of the refusal needs to know
	// Account is WHOSE file system this finding names, when that is knowable.
	//
	// ⛔ It is here because a count cannot answer the question a sweep is run to
	// answer. "126 findings over six repositories" says nothing about whether
	// one of them is the owner of this machine, and that is the whole question.
	// Measured 2026-11-09: of ten accounts named across four organisations, one
	// was ours — and reading that from a list of 126 line numbers was not
	// possible until the findings carried whose they were.
	Account string
}

// String describes the finding WITHOUT reprinting what it found.
//
// ⛔ A refusal is printed where the body was going to go, and that is sometimes
// a CI log on a public repository. A gate against publishing a path must not
// publish the path in the course of refusing it. The line and column locate it
// in a file the author already has; Reveal is for a local run that asks.
func (f Finding) String() string {
	return fmt.Sprintf("line %d, col %d: %s — %s", f.Line, f.Col, f.Kind, f.Why)
}

// Reveal is String with the matched text, for a local run on the author's own
// machine (privscan --show). Never for a log.
func (f Finding) Reveal() string {
	return fmt.Sprintf("line %d, col %d: %s (%s) — %s", f.Line, f.Col, f.Match, f.Kind, f.Why)
}

// The home-path pattern (homePath, in home.go) matches a home directory with the account name inside it AND the rest
// of the path after it: the account is the first capture because it identifies a
// person, the tail is the second because it names their projects and documents.
//
// ⛔ The account is required. `/Users/` or `/home/` alone is a convention, not a
// disclosure — "`/Users/runner` is the GitHub runner's home directory" is a
// sentence a report may legitimately need, and refusing it would teach the
// reader to pass the waiver by reflex, which is how a gate stops being one.
// ⛔ The account may not begin with a dot. Measured on 2026-11-09 over 60
// repositories: a package manager's own prefix — `/home/.zpkg/<domain>/<pkg>/
// v<version>/bin/<tool>`, and the `.pkgx` spelling its older issue bodies still
// carry — was read as the home directory of a person by that name, and one body
// alone produced 38 findings: the tool's prefix taken for an account, and every
// package name along the path hunted as that person's document. No account name
// starts with a dot; a dotted first component is a tool's directory.
// ⛔ CASE MATTERS, and a blanket (?i) cost five more false positives. Measured
// 2026-11-09 in go-widgets/toolkit#495 and #421: `Home/End/Space` — a list of
// KEYBOARD KEYS — matched as the home directory of a person called `End`, and
// `End` was then hunted bare through those bodies. `/home` is lowercase on every
// Unix and `/Users` is capitalised on macOS; only the Windows spelling is
// genuinely case-insensitive, so only it is folded. The loss is `/HOME/x` and
// macOS's case-insensitive `/users/x`, which nobody writes.
//
// ⛔ A Windows separator may be DOUBLED (`C:\\Users\\alicia`): that is how a path
// reads inside JSON and a Go string literal. The account alphabet holds `_` and
// `@` (`alicia_dupont`, `alicia@corp.example`): the match used to stop at them
// and publish the rest of the name.
//
// ⛔ The classes hold combining marks (\p{M}): a name decomposed (NFD, UAX #15 —
// what macOS file APIs return) is a base letter and a mark, and a class without
// the mark stops the account at the base letter and publishes the rest.
//
// (The pattern itself, the spaced-account reading and the `..` escape are in home.go.)

// uncPath matches a Windows share, which names a machine as well as a person.
//
// ⛔⛔ IT USED TO MATCH TeX. `\\` is a line break in LaTeX and an escaped
// backslash in every Go string literal, so in this fleet's TeX engine tracker
// the pattern `\\ + name + \ + name` matched things like `\\hbox\scriptstyle`
// and captured `s` as a share. That one-letter capture was then hunted as a name
// through all 60 repositories of a sweep, which is where 276 of its 509
// findings came from — a measurement of my own regex, reported as a population.
// Length alone does not separate them — `\\hbox\scriptstyle` has a four-letter
// "host" and an eleven-letter "share". What separates them is that this package
// is about a PATH ON A FILE SYSTEM, and a path has a path in it: a third
// component is required. `\\par\noindent` and `\\hbox\scriptstyle` have two;
// `\\FILESERVER\alicia$\thesis\main.tex` has four. A bare share root is given
// up deliberately, and a chain of three backslash-separated control words is not
// how TeX is written, braces being what groups its arguments.
//
// Groups: 1 the host (the server, private), 2 the share (private), 3 the tail
// (the document path, kept). The patterns are in unc.go, in the plain and the
// escaped (doubled backslashes) spelling; uncAll reads both.

// genericAccounts are the home-directory names that identify a ROLE rather than
// a person: a runner, a container, a documentation example. They are the reason
// the account is captured rather than the prefix matched.
//
// ⛔ THE TEST IS IDENTIFIABILITY, NOT EXISTENCE. An earlier version of this
// comment refused to list "user" and "admin" on the grounds that they are real
// account names on real machines — which is true and measures the wrong thing.
// The harm this package exists to prevent is a text naming WHO someone is;
// `/home/user` and `/home/admin` name nobody, so publishing one discloses
// nothing, whether or not a machine somewhere has that account. What the list
// may not hold is a name that merely looks conventional while still pointing at
// a person.
//
// ⛔ Its cost, stated: a generic account's path is skipped WHOLE, so a document
// name in the tail (`/home/user/Documents/thesis.tex`) goes unreported too. That
// is the deliberate trade — reporting the tail of every such path is what made
// one sweep produce 38 findings on a single body of package names.
var genericAccounts = map[string]bool{
	// CI images and containers.
	"runner": true, "root": true, "ubuntu": true, "vagrant": true,
	"docker": true, "circleci": true, "travis": true, "jenkins": true,
	"ec2-user": true, "azureuser": true, "pi": true, "nobody": true,
	// Placeholders documentation uses.
	"USERNAME": true, "username": true, "you": true, "me": true,
	"<user>": true, "<name>": true, "example": true, "someone": true,
	"user": true, "admin": true, "Administrator": true,
	"test": true, "demo": true,
	// Service accounts named after their role (a Gitea or GitLab host): they
	// identify no one, and as a bare word they would erase `git` from prose.
	"git": true, "gitlab": true, "gitea": true, "postgres": true, "www-data": true,
	// Shared, not personal. Measured 2026-11-09: `/Users/Shared/axc/work`, in
	// go-tex/engine#715, is macOS's directory for everyone on the machine.
	"Shared": true, "Guest": true, "linuxbrew": true, "homebrew": true,
}

// genericComponents are path components that say nothing about a person: the
// directories every account has, and the file names every repository has. A
// component on this list is still redacted inside a path — the path as a whole
// is the disclosure — but it is not hunted for on its own, because "Documents"
// or "README.md" in a sentence is prose.
var genericComponents = map[string]bool{
	"Documents": true, "Desktop": true, "Downloads": true, "Library": true,
	"Projects": true, "Developer": true, "Applications": true, "Public": true,
	"go": true, "src": true, "bin": true, "lib": true, "pkg": true, "tmp": true,
	"build": true, "dist": true, "target": true, "vendor": true, "node_modules": true,
	"localhost": true, "repos": true, "code": true, "work": true, "git": true,
	"README.md": true, "LICENSE": true, "go.mod": true, "go.sum": true,
	"main.tex": true, "main.go": true, "Makefile": true, "index.html": true,
}

// minBareName is the shortest learned component this package will hunt for on
// its own.
//
// ⛔ It exists so the bare-name pass cannot fire on prose. A path teaches it
// tokens; short ones like "a", "doc" or "out" occur in English sentences, and a
// gate that refuses those is one its author switches off. Anything shorter than
// this is still redacted INSIDE its path — only the standalone hunt is skipped.
const minBareName = 5

// minBareAccount is the shortest ACCOUNT this package will hunt on its own. It
// is lower than minBareName because the account is the person's name and the
// rule is centrally about it, but it is not 1.
//
// ⛔ Measured on 2026-11-09: a one-character name learned from a false path was
// hunted through 60 repositories and produced 276 of a sweep's 509 findings.
// Whatever the source, a name of one or two characters matches prose everywhere,
// and a gate that fires everywhere is one its author turns off. A shorter
// account is still reported INSIDE its path, where it is unambiguous.
const minBareAccount = 3

// Scan reports every place text names a person's own file system.
func Scan(text string) []Finding { return ScanKnown(text, nil) }

// Names returns the account, project and document names text discloses through
// a path, in the form the bare-name pass hunts for.
//
// ⛔⛔ IT EXISTS BECAUSE Scan CANNOT BE ITS OWN ORACLE. Scan learns that a word
// is a name BY READING IT IN A PATH, so once a redaction has removed the path,
// a surviving bare name is invisible to Scan — re-scanning redacted output
// reports clean no matter what survived. Measured on 2026-11-09: with the
// bare-name replacement deliberately disabled, a "nothing left for Scan to find"
// test stayed GREEN on every body. Whatever checks a redaction must hold the
// names from BEFORE it.
func Names(text string) []string {
	seen := map[string]bool{}
	var out []string
	keep := func(n string) {
		if n == "" || genericAccounts[n] || seen[n] || len(n) < minBareAccount {
			return
		}
		seen[n] = true
		out = append(out, n)
	}
	// ⛔ An ACCOUNT is hunted at any length, a component only from minBareName
	// up. The asymmetry is the rule's: the account IS the person's name, so
	// every occurrence of it is the disclosure the user asked to stop, however
	// short it is — while a 3-letter directory is a word in English sentences.
	add := func(n string) {
		if genericComponents[n] || len(n) < minBareName {
			return
		}
		keep(n)
	}
	for _, v := range views(text) {
		namesOf(v, keep, add)
	}
	sort.Strings(out)
	return out
}

// namesOf feeds keep the accounts and add the path components of one reading of
// a text.
func namesOf(text string, keep, add func(string)) {
	for _, h := range homeScan(text) {
		if genericAccounts[h.account] && len(h.escaped) == 0 {
			continue
		}
		for _, id := range h.ids() {
			keep(id)
		}
		// ⛔ NOTHING UNDER A DOT-DIRECTORY IS HUNTED BARE. A component beginning
		// with a dot is a TOOL's directory, and everything below it belongs to
		// that tool's layout, not to the person. Measured 2026-11-09 on the one
		// text in the fleet that really did disclose this machine:
		// go-zpkg/packages#128 carried `/Users/<account>/.pkgx/llvm.org/v22.1.8/
		// bin/clang-22`, and hunting its tail bare produced seven further
		// findings for `llvm.org` and `v22.1.8` — public package coordinates,
		// named six times in prose that IS the report. Redacting those would have
		// left a bug report nobody can read, which is the failure Placeholder's
		// comment warns about, applied to the very issue this package exists for.
		//
		// The path as a whole is still redacted, so the account is still
		// protected. The cost, stated: a genuinely private document under a
		// dot-directory (`~/.config/notes.md`) is caught in its path but not on
		// its own.
		for _, c := range h.comps {
			if strings.HasPrefix(c, ".") {
				break
			}
			add(c)
		}
	}
	for _, m := range uncAll(text) {
		for _, id := range uncIDs(m) {
			keep(id)
		}
		for _, c := range tailComponents(m.tail()) {
			add(c)
		}
	}
}

// shortHost reports whether a host name is short enough to occur inside an
// ordinary word by chance (`mac` in « macOS »). A longer host inside a word
// stays a substring finding: `fileserverfoo` still names `fileserver`.
func shortHost(n string) bool { return len([]rune(n)) < 5 }

// uncIDs are the private names of a share: the host, and the share unless it is
// a role, each with the words it is made of. A SHORT host is not an identity
// (a substring rule on `\\Mac\Home\…` turned « macOS » into « <name elided>OS »
// in round 5): Rewrite hunts it as a whole word, and the gate reads it as a
// document name, a whole token.
func uncIDs(m uncMatch) []string {
	h := strings.TrimSuffix(m.host(), "$")
	var out []string
	if !shortHost(h) {
		out = append(out, h)
	}
	for _, p := range namePieces(h) {
		if !shortHost(p) {
			out = append(out, p)
		}
	}
	if s := strings.TrimSuffix(m.share(), "$"); !genericShare(s) {
		out = append(out, s)
		out = append(out, namePieces(s)...)
	}
	return out
}

// SelfNames returns the name of the account running the program, as a list to
// be handed to ScanKnown or RedactKnown.
//
// ⛔ Every gate hunts it whether or not a path in the text revealed it, because
// the sweep's and the gate's hardest case is a text that names the account with
// NO path in it: a session label, a signature, a sentence. A scanner that can
// only learn names from paths calls such a text clean, and that is most of what
// there is to read. The 2026-11-09 leak was exactly this shape — the path in the
// measurement section, the bare account in a label further down.
//
// ⛔ A generic account returns nothing. On a CI runner the home directory is
// /home/runner, and hunting "runner" would refuse every sentence about the
// runner — the false positive that teaches a reader to waive by reflex.
func SelfNames() []string {
	if name, generic := Self(); name != "" && !generic {
		return []string{name}
	}
	return nil
}

// Self returns this machine's account name and whether it is a generic one.
//
// ⛔⛔ THE THREE STATES ARE DIFFERENT AND MUST NOT PRINT ALIKE. Caught by CI on
// 2026-11-09, which is the only place this shows: on a GitHub runner the home
// directory is `/home/runner`, so SelfNames returns nothing — and a caller that
// has only SelfNames cannot tell "I could not read who I am" from "I read it,
// and it is a name that identifies nobody". The command printed the first
// sentence while the second was true, which is an instrument whose two outcomes
// read the same. Self reports them apart:
//
//	"", false     the home directory could not be read
//	"runner", true  read, and generic: nothing of this machine's to disclose
//	"alicia", false read, and personal: the name a sweep must look for
func Self() (name string, generic bool) {
	// An unreadable home directory returns "" with an error, and Base("") is
	// ".", which the test below refuses: one guard, not two.
	h, _ := os.UserHomeDir()
	a := filepath.Base(h)
	if a == "" || a == "." || a == string(filepath.Separator) {
		return "", false
	}
	return a, genericAccounts[a]
}

// Accounts returns only the account names, for a caller that wants to say whose
// machine a text named.
func Accounts(text string) []string {
	seen := map[string]bool{}
	var out []string
	for _, v := range views(text) {
		for _, h := range homeScan(v) {
			for _, a := range append([]string{h.account}, h.escaped...) {
				a = trimAccount(a)
				if a == "" || genericAccounts[a] {
					continue
				}
				// One account however it is spelled: the reader's view of a text
				// composes what the text decomposes.
				if k, _ := canon(a); !seen[k] {
					seen[k] = true
					out = append(out, a)
				}
			}
		}
	}
	sort.Strings(out)
	return out
}

// trimAccount drops the dots a sentence puts after a path. The account class
// admits dots ("first.last"), so "/Users/alice." in prose read as the account
// "alice." and the bare name "alice" was never hunted.
func trimAccount(a string) string { return strings.TrimRight(a, ".") }

// accountParts returns an account and, for a network account `name@realm`, its
// two halves: the realm is as private as the name.
func accountParts(a string) []string {
	out := []string{a}
	if i := strings.IndexByte(a, '@'); i > 0 {
		out = append(out, a[:i])
		if r := strings.Trim(a[i+1:], "."); r != "" {
			out = append(out, r)
		}
	}
	return out
}

// genericShares are share names that say nothing about a person: a system share
// or a word every file server has. They are replaced inside their path but
// never hunted through the prose, where `share` and `Users` are English and
// directory names. Compared in lower case, without a trailing `$`.
var genericShares = map[string]bool{
	"share": true, "shares": true, "shared": true, "users": true, "user": true,
	"home": true, "homes": true, "data": true, "public": true, "common": true,
	"files": true, "docs": true, "documents": true, "backup": true, "backups": true,
	"projects": true, "temp": true, "tmp": true, "admin": true, "ipc": true,
	"print": true, "netlogon": true, "sysvol": true, "profiles": true,
	"software": true, "apps": true, "media": true, "archive": true, "www": true,
	"web": true, "src": true, "git": true,
}

func genericShare(s string) bool {
	return genericShares[strings.ToLower(strings.TrimSuffix(s, "$"))]
}

// Identities returns every name a text discloses that a redaction must have
// removed: accounts (without a sentence's trailing dot), UNC hosts and UNC
// share names. Document names are not included: a kept document name is a
// separate decision.
//
// ⛔ Every checker of a redaction (fix, export, the re-scan after Rewrite) holds
// this list from BEFORE the rewrite, because Scan cannot see a name once its
// path is gone.
func Identities(text string) []string {
	seen := map[string]bool{}
	var out []string
	keep := func(n string) {
		if n == "" || genericAccounts[n] || seen[n] || len(n) < minBareAccount {
			return
		}
		seen[n] = true
		out = append(out, n)
	}
	for _, v := range views(text) {
		for _, h := range homeScan(v) {
			if genericAccounts[h.account] && len(h.escaped) == 0 {
				continue
			}
			for _, id := range h.ids() {
				keep(id)
			}
		}
		for _, m := range uncAll(v) {
			for _, id := range uncIDs(m) {
				keep(id)
			}
		}
	}
	sort.Strings(out)
	return out
}

// ScanKnown is Scan with names supplied from outside.
//
// ⛔ The fleet sweep needs it: an issue body can name the account or the
// document with no path anywhere in it — the 2026-11-09 leak had the path in one
// section and the bare account in a session label further down, and a body
// holding only the label is exactly as disclosed. A scanner that can only infer
// names from paths finds nothing in such a body and reports it clean.
func ScanKnown(text string, known []string) []Finding {
	var out []Finding

	// name → what the scanner can honestly call it.
	//
	// ⛔ A name supplied from outside is labelled "name", not "account name":
	// the caller said to look for it, not what it is. Guessing the kind from the
	// text being scanned is what the first version did, and on redacted text —
	// where every path is already gone — it called every account a "document
	// name". A refusal that misnames what it holds sends the author looking for
	// the wrong thing.
	names := map[string]string{}
	// ⛔ identity is the set of names held to the SUBSTRING rule: a supplied name,
	// an account, a UNC host and a non-generic share. Main's gate searched every
	// name as a substring; the whole-token rule of the first fix made the gate
	// certify `Alicias-MacBook-Pro`, `id_rsa_alicia.pub`, `alicia_dev` and
	// `alicia2` — an account inside a larger token. An identity is never
	// certified away because a letter touches it; only the exemptions of
	// genericAccounts and genericShares (a role is not a person) stay out. A
	// document name keeps the whole-token rule: `README` is not a finding because
	// a project is called `read`.
	identity := map[string]bool{}
	for _, n := range known {
		if n != "" && !genericAccounts[n] && len(n) >= minBareAccount {
			names[n] = "name"
			identity[n] = true
		}
	}

	// A text written in an escaped or look-alike spelling (`&#47;`, `%2F`, a
	// Cyrillic `а`) discloses names its raw form hides from the path patterns:
	// what the reader's view of it names is held to the same rule.
	if v := normView(text); v != text {
		for _, n := range Names(v) {
			if names[n] == "" {
				names[n] = "document name"
			}
		}
	}
	for _, n := range Identities(text) {
		identity[n] = true
		if names[n] == "" || names[n] == "document name" {
			names[n] = "name"
		}
	}

	lines := strings.Split(text, "\n")
	var viewLines []string
	if v := normView(text); v != text {
		viewLines = strings.Split(v, "\n")
	}
	for i, line := range lines {
		var homeF, uncF []Finding
		if i < len(viewLines) && viewLines[i] != line {
			for _, h := range viewOnlyHomes(homePath, line, viewLines[i]) {
				homeF = append(homeF, Finding{
					Line: i + 1, Col: 1, Match: viewLines[i][h.start:h.end], Kind: "home path", Account: h.account,
					Why: "a home directory, spelled in an escaped or look-alike form, names its account holder; the column is the line's first (the view has other offsets)",
				})
			}
		}
		// ⛔ Round 8 (D1): a brace list after a home root that braceList cannot
		// read is refused, not guessed at: `/Users/{alicia, bobbyx` left bobbyx in
		// the text, unknown to Identities, and the gate was silent.
		vl := line
		if i < len(viewLines) {
			vl = viewLines[i]
		}
		if opens := braceOpens(line); len(opens) > braceRead(vl) {
			homeF = append(homeF, Finding{
				Line: i + 1, Col: opens[0][0] + 1, Match: line[opens[0][0]:opens[0][1]], Kind: "home path",
				Why: "a brace list of accounts after a home root that cannot be read: refusing rather than guessing",
			})
		}
		for _, h := range homeScan(line) {
			if genericAccounts[h.account] && len(h.escaped) == 0 {
				continue
			}
			m := line[h.start:h.end]
			mine := map[string]bool{}
			for _, id := range h.ids() {
				mine[id] = true
			}
			for _, n := range Names(m) {
				if mine[n] {
					identity[n] = true
					names[n] = "account name"
				} else if names[n] == "" {
					names[n] = "document name"
				}
			}
			homeF = append(homeF, Finding{
				Line: i + 1, Col: h.start + 1, Match: m, Kind: "home path", Account: h.account,
				Why: "a home directory names its account holder, their layout and their documents; the measurement is the content, the path is not",
			})
		}
		for _, u := range uncAll(line) {
			m := u.whole()
			for _, n := range Names(m) {
				if names[n] == "" {
					names[n] = "name"
				}
			}
			for _, n := range uncIDs(u) {
				if names[n] != "" && !genericAccounts[n] && !genericShare(n) {
					identity[n] = true
				}
			}
			uncF = append(uncF, Finding{
				Line: i + 1, Col: u.start + 1, Match: m, Kind: "unc path",
				Why: "a Windows share names a machine as well as a person",
			})
		}
		out = append(out, mergeFindings(homeF, uncF)...)
	}

	// Second pass: the bare names, now that the paths have said which they are.
	// A name is only hunted once a path has shown it, so this never guesses at
	// which words are people or projects.
	// ONE automaton for every name, run once per line: the cost is the text's
	// plus the hits', not names x lines. The hunt ignores letter case and Unicode
	// normalisation (see canon), and matches whole tokens only, like Rewrite.
	ordered := make([]string, 0, len(names))
	for name := range names {
		ordered = append(ordered, name)
	}
	sort.Strings(ordered)
	// Two automata over one index space: identities are searched as substrings,
	// document names as whole tokens. A name is in exactly one of them.
	var idNames, docNames []string
	for _, n := range ordered {
		if identity[n] {
			idNames = append(idNames, n)
		} else {
			docNames = append(docNames, n)
		}
	}
	idSet, docSet := newNameSet(idNames), newNameSet(docNames)
	var bare []Finding
	// ⛔ A name spelled in an escaped or look-alike form (`**`, `&shy;`, a Greek
	// omicron) is invisible to the raw hunt below: the READER's view of each line
	// is hunted too, and a name the raw line did not already give is a finding
	// (round 5). The column is the line's first: the view has other offsets.
	var vlines []string
	if v := normView(text); v != text {
		vlines = strings.Split(v, "\n")
	}
	for i, line := range lines {
		if i < len(vlines) && vlines[i] != line {
			rawHit := map[int]bool{}
			for _, h := range idSet.find(line) {
				rawHit[h.name] = true
			}
			vspans := pathSpans(vlines[i])
			vreach := spanReach(vspans)
			for _, h := range idSet.find(vlines[i]) {
				if rawHit[h.name] || inSpans(vreach, vspans, h.start) {
					continue
				}
				name := idNames[h.name]
				bare = append(bare, Finding{
					Line: i + 1, Col: 1, Match: name, Kind: names[name], Account: name,
					Why: "a name from a path, standing on its own, in an escaped or look-alike spelling",
				})
			}
		}
		// No length or generic filter here: Names already applied it, and a name
		// a caller supplied explicitly is one it means. One filter, one place —
		// two copies of a predicate is how a gate and its fix drift apart.
		var idHits, docHits []nameHit
		for _, h := range idSet.find(line) {
			h.name = sort.SearchStrings(ordered, idNames[h.name])
			idHits = append(idHits, h)
		}
		for _, h := range docSet.findWords(line) {
			h.name = sort.SearchStrings(ordered, docNames[h.name])
			docHits = append(docHits, h)
		}
		if len(idHits)+len(docHits) == 0 {
			continue
		}
		hits := mergeHits(idHits, docHits)
		spans := pathSpans(line)
		reach := spanReach(spans)
		for _, h := range hits {
			// Skip occurrences that sit inside a path already reported on
			// this line, so one disclosure is not counted twice.
			if inSpans(reach, spans, h.start) {
				continue
			}
			name := ordered[h.name]
			kind := names[name]
			f := Finding{
				Line: i + 1, Col: h.start + 1, Match: name, Kind: kind,
				Why: "a name from a path, standing on its own",
			}
			if kind == "account name" || kind == "name" {
				f.Account = name
			}
			bare = append(bare, f)
		}
	}
	return mergeFindings(out, bare)
}

// mergeFindings merges two lists, each already in (line, column) order, into one,
// the first list's finding first on a tie. It replaces a sort: the two passes
// emit in order, so the merge is linear.
func mergeFindings(a, b []Finding) []Finding {
	if len(b) == 0 {
		return a
	}
	if len(a) == 0 {
		return b
	}
	out := make([]Finding, 0, len(a)+len(b))
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		if b[j].Line < a[i].Line || (b[j].Line == a[i].Line && b[j].Col < a[i].Col) {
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

// mergeHits merges two lists of hits ordered by start, the first list's hit first
// on a tie.
func mergeHits(a, b []nameHit) []nameHit {
	out := make([]nameHit, 0, len(a)+len(b))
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

// mergeSpans merges two lists of spans ordered by start.
func mergeSpans(a, b [][2]int) [][2]int {
	out := make([][2]int, 0, len(a)+len(b))
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		if b[j][0] < a[i][0] {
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

// pathSpans returns the byte ranges of every path match in line, and of every
// placeholder a fix left there, sorted by start. It is computed ONCE per line:
// asking the regexes again for every occurrence of a name made a line of n
// occurrences cost n x its length.
//
// ⛔ A placeholder is a span: `<name elided>` holds `eli` and `<path elided>`
// holds `pat`, and an account of that name made every redacted text refuse
// itself.
func pathSpans(line string) [][2]int {
	var home, unc, ph [][2]int
	for _, h := range homeScan(line) {
		// ⛔ A generic-account path (`/home/runner/work/…`) is reported by nobody,
		// so it hides nothing: an account glued to a word in its tail
		// (`/home/runner/work/xalicia-notes`) was passed by --fix (round 5).
		if genericAccounts[h.account] && len(h.escaped) == 0 {
			continue
		}
		home = append(home, [2]int{h.start, h.end})
	}
	for _, u := range uncAll(line) {
		unc = append(unc, [2]int{u.start, u.end})
	}
	ph = mergeSpans(occurrences(line, Placeholder), occurrences(line, NamePlaceholder))
	return mergeSpans(mergeSpans(home, unc), ph)
}

// occurrences returns the spans of every non-overlapping occurrence of s in line.
func occurrences(line, s string) [][2]int {
	var out [][2]int
	for at := 0; ; {
		i := strings.Index(line[at:], s)
		if i < 0 {
			return out
		}
		out = append(out, [2]int{at + i, at + i + len(s)})
		at += i + len(s)
	}
}

// inSpans reports whether the byte at index sits inside one of spans (sorted by
// start): the nearest span at or before index is not enough once spans overlap,
// so the longest reach among those starting at or before index is tracked.
func inSpans(reach []int, spans [][2]int, index int) bool {
	k := sort.Search(len(spans), func(i int) bool { return spans[i][0] > index })
	return k > 0 && reach[k-1] > index
}

// spanReach returns, for each span, the furthest end among the spans up to it.
func spanReach(spans [][2]int) []int {
	reach := make([]int, len(spans))
	far := 0
	for i, s := range spans {
		if s[1] > far {
			far = s[1]
		}
		reach[i] = far
	}
	return reach
}

// Placeholder is what a redaction leaves where a path was.
//
// ⛔ It is deliberately not an empty string: a sentence that said "measured on
// /Users/alice/thesis/main.tex" must still read as a sentence afterwards, or the
// redaction produces prose nobody can follow and the next person restores the
// path to make it legible again.
const Placeholder = "<path elided>"

// NamePlaceholder replaces a bare name, and is distinct from Placeholder
// because the two read differently in a sentence: one stood where a location
// was, the other where a person or a document was.
const NamePlaceholder = "<name elided>"

// Redact rewrites text with every finding replaced, and reports how many.
//
// ⛔ It is a SEPARATE act from Scan, and both exist because neither is enough:
// scanning without redacting leaves the author to edit prose by hand at the
// moment they are most impatient, and redacting without scanning hides what was
// there. The count is returned so a caller can say what it changed rather than
// claim it was clean.
//
// ⛔⛔ IT MUST REMOVE EVERYTHING ScanKnown REFUSES, bare names included. The
// first version replaced the paths only, which made the gate and its fix
// disagree: `privscan --fix` would rewrite the body, the gate would refuse the
// result over the account name still in a session label, and the author — who
// had just run the fix — would reach for the waiver believing the gate broken.
// TestRedactLeavesNothingToFind is that contract, and it is checked against the
// names from before the redaction, because Scan goes blind once the path is
// gone.
func Redact(text string) (string, int) { return RedactKnown(text, nil) }

// RedactKnown is Redact with names supplied from outside, so that the fix
// covers exactly what ScanKnown refuses.
func RedactKnown(text string, known []string) (string, int) {
	n := 0
	names := map[string]bool{}
	for _, k := range known {
		if k != "" && !genericAccounts[k] && len(k) >= minBareAccount {
			names[k] = true
		}
	}

	var hb strings.Builder
	hat := 0
	for _, h := range homeScan(text) {
		if genericAccounts[h.account] && len(h.escaped) == 0 {
			continue
		}
		for _, k := range Names(text[h.start:h.end]) {
			names[k] = true
		}
		n++
		hb.WriteString(text[hat:h.start])
		hb.WriteString(Placeholder)
		hat = h.end
	}
	hb.WriteString(text[hat:])
	out := hb.String()
	var rb strings.Builder
	at := 0
	for _, u := range uncAll(out) {
		for _, k := range Names(u.whole()) {
			names[k] = true
		}
		n++
		rb.WriteString(out[at:u.start])
		rb.WriteString(Placeholder)
		at = u.end
	}
	rb.WriteString(out[at:])
	out = rb.String()

	// The bare names, now that the paths have said which they are. Longest
	// first, so a name that contains another is not half-replaced — the leak's
	// own path held both `fairshare-b300` and `fairshare-b300.tex`.
	ordered := make([]string, 0, len(names))
	for k := range names {
		ordered = append(ordered, k)
	}
	sort.Slice(ordered, func(i, j int) bool { return len(ordered[i]) > len(ordered[j]) })
	for _, k := range ordered {
		if c := strings.Count(out, k); c > 0 {
			out = strings.ReplaceAll(out, k, NamePlaceholder)
			n += c
		}
	}
	return out, n
}
