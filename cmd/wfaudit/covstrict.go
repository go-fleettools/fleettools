package main

import (
	"regexp"
	"strings"
)

// The gate of a cover-total step may be replaced only if every command in it is
// fully understood. This file is an allow-list: a filter is read word by word,
// and anything it does not recognise (an option, a quoting, a program text) is
// a refusal with its reason, not a case to deny one by one.

// lword is a word of a simple command, read the way the shell reads it.
type lword struct {
	src    string // as written
	val    string // the value with its quotes removed; meaningful unless dyn
	dyn    bool   // holds an expansion, so its value is unknown
	quoted bool   // some of it is quoted
	single bool   // exactly one single-quoted span: the word is literal text
	split  bool   // holds an expansion or a glob outside double quotes: field splitting and pathname expansion apply (POSIX XCU 2.6.5, 2.6.6)
}

func isSp(c byte) bool { return c == ' ' || c == '\t' || c == '\n' }

// skipParen returns the index after the ) that closes the ( at s[i], or -1.
func skipParen(s string, i int) int {
	depth := 0
	for ; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '\'':
			j := closeSingle(s, i)
			if j < 0 {
				return -1
			}
			i = max(i, j) // never back: a lost guard must not loop
		case '"':
			j, _ := scanDouble(s, i+1)
			if j < 0 {
				return -1
			}
			i = max(i, j)
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i + 1
			}
		}
	}
	return -1
}

// scanDouble returns the index of the quote that closes the double quote whose
// text starts at s[i], and whether the text holds an expansion; -1 if none.
func scanDouble(s string, i int) (int, bool) {
	dyn := false
	for ; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\\':
			i++
		case c == '"':
			return i, dyn
		case c == '`':
			dyn = true
			j := strings.IndexByte(s[i+1:], '`')
			if j < 0 {
				return -1, dyn
			}
			i += 1 + j
		case c == '$' && i+1 < len(s) && s[i+1] == '(':
			dyn = true
			j := skipParen(s, i+1)
			if j < 0 {
				return -1, dyn
			}
			i = j - 1
		case c == '$' && i+1 < len(s) && s[i+1] == '{':
			dyn = true
			j := strings.IndexByte(s[i:], '}')
			if j < 0 {
				return -1, dyn
			}
			i += max(j, 0)
		case c == '$':
			dyn = true
		}
	}
	return -1, dyn
}

// lwords splits the text of a simple command into words. A non-empty reason
// means the text cannot be read with certainty (an unquoted backslash, which
// the skeleton drops, or a quote that does not close).
func lwords(raw string) ([]lword, string) {
	var out []lword
	for i := 0; i < len(raw); {
		for i < len(raw) && isSp(raw[i]) {
			i++
		}
		if i >= len(raw) {
			break
		}
		start := i
		var val strings.Builder
		w := lword{}
	word:
		for i < len(raw) && !isSp(raw[i]) {
			c := raw[i]
			switch {
			case c == '\\':
				if i+1 < len(raw) && raw[i+1] == '\n' {
					i += 2
					continue
				}
				return nil, "a backslash outside quotes changes the words"
			case c == '\'':
				j := closeSingle(raw, i)
				if j < 0 {
					return nil, "a quote that does not close"
				}
				if i > 0 && raw[i-1] == '$' {
					w.dyn = true
				}
				val.WriteString(raw[i+1 : j])
				w.quoted = true
				i = j + 1
			case c == '"':
				j, dyn := scanDouble(raw, i+1)
				if j < 0 {
					return nil, "a quote that does not close"
				}
				w.dyn = w.dyn || dyn
				w.quoted = true
				val.WriteString(raw[i+1 : j])
				i = j + 1
			case c == '`':
				j := strings.IndexByte(raw[i+1:], '`')
				if j < 0 {
					return nil, "a backquote that does not close"
				}
				w.dyn, w.split = true, true
				i += 2 + j
			case c == '$' && i+1 < len(raw) && raw[i+1] == '(':
				j := skipParen(raw, i+1)
				if j < 0 {
					return nil, "a $( ) that does not close"
				}
				w.dyn, w.split = true, true
				i = j
			case c == '$' && i+1 < len(raw) && raw[i+1] == '{':
				j := strings.IndexByte(raw[i:], '}')
				if j < 0 {
					return nil, "a ${ } that does not close"
				}
				w.dyn, w.split = true, true
				i += max(j, 0) + 1
			case c == '<' && i+1 < len(raw) && raw[i+1] == '(':
				j := skipParen(raw, i+1)
				if j < 0 {
					return nil, "a <( ) that does not close"
				}
				w.dyn, w.split = true, true
				i = j
			case c == '$' || c == '*' || c == '?' || c == '[':
				w.dyn, w.split = true, true // a variable or a glob: the value is not the text
				val.WriteByte(c)
				i++
			default:
				val.WriteByte(c)
				i++
			}
			if i > len(raw) {
				break word
			}
		}
		w.src = raw[start:min(i, len(raw))]
		w.val = val.String()
		if w.src == "[" || w.src == "[[" {
			w.dyn, w.split = false, false // the test command, not a glob
		}
		w.single = !w.dyn && len(w.src) >= 2 && w.src[0] == '\'' && closeSingle(w.src, 0) == len(w.src)-1
		out = append(out, w)
	}
	return out, ""
}

// cmdWords reads the words of a segment from the command word on: the leading
// keywords and assignments are dropped, as rawSegments drops them.
func cmdWords(s rawSeg) ([]lword, string) {
	ws, why := lwords(s.raw)
	if why != "" {
		return nil, why
	}
	for len(ws) > 0 && !ws[0].quoted && (shellKeywords[ws[0].src] || assignWord.MatchString(ws[0].src)) {
		ws = ws[1:]
	}
	if len(ws) == 0 || ws[0].dyn || ws[0].quoted || len(s.words) == 0 || ws[0].val != s.words[0] {
		return nil, "the command word cannot be read"
	}
	return ws, ""
}

// setPlusE matches a set option cluster that turns errexit off (+e, +eu, +ue).
var setPlusE = regexp.MustCompile(`^\+[a-zA-Z]*e[a-zA-Z]*$`)

var (
	hereStrRE   = regexp.MustCompile(`^\d*<<<$`)
	outOpOnlyRE = regexp.MustCompile(`^(?:\d*>>?|&>>?)$`)
	outStartRE  = regexp.MustCompile(`^(?:\d*>|&>)`)
)

// operands separates the words of a command from its redirections: a here-string
// is input (its word is skipped), a > redirection writes (the redirect module of
// planGate judges where), and any other < reads a file, which is refused.
func operands(ws []lword) (args []lword, herestr bool, why string) {
	return operandsIn(ws, false)
}

// operandsIn is operands for the words of a command; dbl is true inside [[ ]],
// where the shell does no field splitting and no pathname expansion, except on
// the pattern at the right of ==, = or != (the word after such an operator keeps
// its split flag).
func operandsIn(ws []lword, dbl bool) (args []lword, herestr bool, why string) {
	for k := 0; k < len(ws); k++ {
		a := ws[k]
		in, out := wordRedirs(a.src)
		switch {
		case hereStrRE.MatchString(a.src):
			herestr = true
			k++
		case in:
			return nil, false, "it reads a file through a < redirection (" + a.src + ")"
		case outOpOnlyRE.MatchString(a.src):
			k++
		case out && outStartRE.MatchString(a.src):
		case out:
			return nil, false, "a word has a > glued to a file name (" + a.src + "), so the name before it is an operand the check cannot count"
		case a.split && dbl && !(k > 0 && (ws[k-1].src == "==" || ws[k-1].src == "=" || ws[k-1].src == "!=")):
			args = append(args, a)
		case a.split:
			return nil, false, "an unquoted expansion or glob (" + a.src + ") is split into words and expanded to file names, so how many words it is is unknown"
		default:
			args = append(args, a)
		}
	}
	return args, herestr, ""
}

// wordRedirs says whether the text of a word holds an unquoted < (input, here
// document, here-string, process substitution) or > (output): quotes, $( ) and
// backquotes are skipped, so '<' and "$(a < b)" are not redirections of this
// word but "2"<f and 0<'f' are.
func wordRedirs(src string) (in, out bool) {
	for i := 0; i < len(src); i++ {
		switch c := src[i]; {
		case c == '\\':
			i++
		case c == '\'':
			j := closeSingle(src, i)
			if j < 0 {
				return true, true
			}
			i = max(i, j)
		case c == '"':
			j, _ := scanDouble(src, i+1)
			if j < 0 {
				return true, true
			}
			i = max(i, j)
		case c == '`':
			j := strings.IndexByte(src[i+1:], '`')
			if j < 0 {
				return true, true
			}
			i += 1 + j
		case c == '$' && i+1 < len(src) && src[i+1] == '(':
			j := skipParen(src, i+1)
			if j < 0 {
				return true, true
			}
			i = max(i, j-1)
		case c == '<':
			in = true
		case c == '>':
			out = true
		}
	}
	return in, out
}

// optionOf classifies an argument: an option (written as one), or an operand. A
// quoted or expanded word whose value could be taken for an option is refused,
// because the shell removes the quotes before the command sees it.
func optionOf(a lword) (isOpt bool, why string) {
	switch {
	case a.dyn:
		if strings.HasPrefix(a.src, "-") {
			return false, "an option built from an expansion (" + a.src + ")"
		}
		return false, ""
	case a.val == "-" || !strings.HasPrefix(a.val, "-"):
		return false, ""
	case strings.HasPrefix(a.src, "-"):
		return true, ""
	}
	return false, "a quoted word that reads as an option (" + a.src + ")"
}

var (
	grepClusterRE = regexp.MustCompile(`^-[EFGPiqsvwxcoaIn]+$`)
	sedClusterRE  = regexp.MustCompile(`^-[nEr]+$`)
	headClusterRE = regexp.MustCompile(`^-[0-9]+$`)
	bcClusterRE   = regexp.MustCompile(`^-[lq]+$`)
	trClusterRE   = regexp.MustCompile(`^-[dsc]+$`)
	cutOptRE      = regexp.MustCompile(`^-[dfcb]`)
)

// filterShape reads the words of a filter (grep, sed, awk, cut, head, tail, bc,
// tr) and says how many files it is given to read, whether it reads no input at
// all (an awk with only BEGIN blocks) and whether its input is a here-string. A
// non-empty reason means a word is not one the parser understands.
func filterShape(cw []lword) (files int, begin, herestr bool, why string) {
	name := cw[0].val
	args, herestr, why := operands(cw[1:])
	if why != "" {
		return 0, false, herestr, why
	}
	var ops []lword
	needsValue := func(k *int) (lword, bool) {
		if *k+1 >= len(args) {
			return lword{}, false
		}
		*k++
		return args[*k], true
	}
	bad := func(a lword) string { return name + " option " + a.src + " is not one the check understands" }
	switch name {
	case "grep", "egrep":
		hasE := false
		for k := 0; k < len(args); k++ {
			a := args[k]
			isOpt, w := optionOf(a)
			switch {
			case w != "":
				return 0, false, herestr, w
			case !isOpt:
				ops = append(ops, a)
			case a.val == "-e":
				if _, ok := needsValue(&k); !ok {
					return 0, false, herestr, "grep -e has no pattern"
				}
				hasE = true
			case grepClusterRE.MatchString(a.val) && !a.quoted:
			default:
				return 0, false, herestr, bad(a)
			}
		}
		files = len(ops)
		if !hasE && files > 0 {
			files-- // the first operand is the pattern
		}
	case "sed":
		hasE := false
		var progs []lword
		for k := 0; k < len(args); k++ {
			a := args[k]
			isOpt, w := optionOf(a)
			switch {
			case w != "":
				return 0, false, herestr, w
			case !isOpt:
				ops = append(ops, a)
			case a.val == "-e":
				p, ok := needsValue(&k)
				if !ok {
					return 0, false, herestr, "sed -e has no program"
				}
				hasE = true
				progs = append(progs, p)
			case sedClusterRE.MatchString(a.val) && !a.quoted:
			default:
				return 0, false, herestr, bad(a)
			}
		}
		if !hasE && len(ops) > 0 {
			progs = append(progs, ops[0])
			ops = ops[1:]
		}
		if len(progs) == 0 {
			return 0, false, herestr, "a sed with no program"
		}
		for _, p := range progs {
			if !p.single {
				return 0, false, herestr, "a sed program that is not a single-quoted word, so what it does is unknown (" + p.src + ")"
			}
			if why := sedProgramWhy(p.val); why != "" {
				return 0, false, herestr, "a sed program the check does not understand: " + why
			}
		}
		files = len(ops)
	case "awk", "gawk":
		var call awkCall
		addVar := func(s string) {
			name, _, _ := strings.Cut(s, "=")
			call.vars = append(call.vars, name)
		}
		for k := 0; k < len(args); k++ {
			a := args[k]
			isOpt, w := optionOf(a)
			switch {
			case w != "":
				return 0, false, herestr, w
			case !isOpt:
				ops = append(ops, a)
			case (a.val == "-F" || a.val == "-v") && !a.quoted:
				v, ok := needsValue(&k)
				if !ok {
					return 0, false, herestr, "awk " + a.val + " has no value"
				}
				if a.val == "-v" {
					addVar(v.val)
				} else {
					call.fs = true
				}
			case len(a.val) > 2 && (strings.HasPrefix(a.val, "-F") || strings.HasPrefix(a.val, "-v")) && !strings.HasPrefix(a.val, "-v-"):
				if a.val[1] == 'v' {
					addVar(a.val[2:])
				} else {
					call.fs = true
				}
			default:
				return 0, false, herestr, bad(a)
			}
		}
		if len(ops) == 0 || !ops[0].single {
			return 0, false, herestr, "an awk program is not a single-quoted word, so what it does is unknown"
		}
		for _, o := range ops[1:] {
			if assignWord.MatchString(o.src) {
				call.assigns = true
			} else {
				files++
			}
		}
		why, begin = awkProgramWhy(ops[0].val, call)
		if why != "" {
			return 0, false, herestr, why
		}
	case "cut":
		for k := 0; k < len(args); k++ {
			a := args[k]
			isOpt, w := optionOf(a)
			switch {
			case w != "":
				return 0, false, herestr, w
			case !isOpt:
				ops = append(ops, a)
			case cutOptRE.MatchString(a.val) && !a.quoted:
				if len(a.val) == 2 {
					if _, ok := needsValue(&k); !ok {
						return 0, false, herestr, "cut " + a.val + " has no value"
					}
				}
			case (a.val == "-s" || a.val == "-n") && !a.quoted:
			default:
				return 0, false, herestr, bad(a)
			}
		}
		files = len(ops)
	case "head", "tail":
		for k := 0; k < len(args); k++ {
			a := args[k]
			isOpt, w := optionOf(a)
			switch {
			case w != "":
				return 0, false, herestr, w
			case !isOpt:
				ops = append(ops, a)
			case (a.val == "-n" || a.val == "-c") && !a.quoted:
				if _, ok := needsValue(&k); !ok {
					return 0, false, herestr, name + " " + a.val + " has no value"
				}
			case len(a.val) > 2 && (strings.HasPrefix(a.val, "-n") || strings.HasPrefix(a.val, "-c")) && !a.quoted, headClusterRE.MatchString(a.val) && !a.quoted:
			default:
				return 0, false, herestr, bad(a)
			}
		}
		files = len(ops)
	case "bc":
		for _, a := range args {
			isOpt, w := optionOf(a)
			switch {
			case w != "":
				return 0, false, herestr, w
			case !isOpt:
				files++
			case bcClusterRE.MatchString(a.val) && !a.quoted:
			default:
				return 0, false, herestr, bad(a)
			}
		}
	case "tr":
		for _, a := range args {
			isOpt, w := optionOf(a)
			switch {
			case w != "":
				return 0, false, herestr, w
			case !isOpt:
			case trClusterRE.MatchString(a.val) && !a.quoted:
			default:
				return 0, false, herestr, bad(a)
			}
		}
	default:
		return 0, false, herestr, name + " is not a filter the check understands"
	}
	return files, begin, herestr, ""
}

// testOps are the operators of a comparison; a test of any other shape (a file
// or string primary, -a or -o, a negation, a group) is more than the comparison.
var testOps = map[string]bool{"-eq": true, "-ne": true, "-lt": true, "-le": true, "-gt": true, "-ge": true, "=": true, "==": true, "!=": true}

// cmpShape accepts a [ ], [[ ]] or test whose words are exactly one comparison
// of two values.
func cmpShape(cw []lword) string {
	name := cw[0].val
	args, _, why := operandsIn(cw[1:], name == "[[")
	if why != "" {
		return why
	}
	closer := map[string]string{"[": "]", "[[": "]]"}[name]
	if closer != "" {
		if len(args) == 0 || args[len(args)-1].src != closer {
			return "the gate holds a " + name + " test cut by && or ||, so a primary of it is not checked"
		}
		args = args[:len(args)-1]
	}
	if len(args) != 3 || args[1].dyn || args[1].quoted || !testOps[args[1].val] {
		return "the gate holds a test that is not one comparison of two values: a primary or a connective besides the comparison is an independent check or a bypass that covblocks --max 0 would drop (" + srcOf(cw) + ")"
	}
	return ""
}

func srcOf(ws []lword) string {
	parts := make([]string, len(ws))
	for i, w := range ws {
		parts[i] = w.src
	}
	return strings.Join(parts, " ")
}

// An awk program is accepted only if it is one of a few fixed templates, token by
// token after the white space is collapsed: no lexer reads it, so there is no
// regular expression or string for the check to mistake for the other. A program
// outside the templates is refused, whatever it does (POSIX awk is too large a
// language to read in a gate check; every round of a general lexer leaked).
const (
	awkAtom   = `(?:\$(?:[0-9]+|NF)|[a-z][a-z0-9]*|[0-9]+(?:\.[0-9]+)?)(?:\+0)?`
	awkStrLit = `"[A-Za-z0-9 %:._-]*"`
	awkValue  = `(?:` + awkAtom + `|` + awkStrLit + `)`
	awkArgs   = awkValue + `(?: ` + awkValue + `)*`
	awkSimple = `(?:print(?: ` + awkArgs + `)?(?: > "/dev/(?:stderr|stdout|null)")?|[a-z][a-z0-9]* ?= ?` + awkValue + `)`
	awkSeq    = awkSimple + `(?: ?; ?` + awkSimple + `)*(?: ?;)?`
	// awkNum: a comparison is numeric only if each side is a number or has +0; a
	// bare $3 holding 85.0% is a string, compared as text with 100 (POSIX awk,
	// Expressions in awk: a field is a numeric string only if it looks like a number).
	// A -v variable (p) is a numeric string when its text is a number, as the fleet's
	// gates make it (the % is cut first); a field is judged by its +0.
	awkNum    = `(?:\$(?:[0-9]+|NF)\+0|[a-z][a-z0-9]*(?:\+0)?|[0-9]+(?:\.[0-9]+)?)`
	awkCmp    = `\( ?` + awkNum + ` ?(?:<|<=|>|>=|==|!=) ?` + awkNum + ` ?\)`
	awkStmt   = `(?:if ?` + awkCmp + ` ?(?:` + awkSimple + `|\{ ?` + awkSeq + ` ?\})|` + awkSimple + `)`
	awkAction = awkStmt + `(?: ?;? ?` + awkStmt + `)*(?: ?;)?`
	awkPat    = `(?:BEGIN|END|/[A-Za-z0-9:^$._ -]+/)`
	awkBlock  = `(?:` + awkPat + ` ?)?\{ ?` + awkAction + ` ?\}`
)

var (
	awkProgRE  = regexp.MustCompile(`^` + awkBlock + `(?: ?` + awkBlock + `)*$`)
	awkWordRE  = regexp.MustCompile(`getline|system|ENVIRON|ARGV|ARGC`)
	awkPrintRE = regexp.MustCompile(`\bprintf?\b[^;}]*>`)
	awkSpaceRE = regexp.MustCompile(`\s+`)
	// A program that contains the text exit is a gate, and a gate is accepted only
	// if it is exactly one of the three shapes the fleet writes, each one comparison
	// of two coerced numbers (a field or a -v variable with +0, or a literal):
	//
	//	{ if (A < B) exit 1 }       A is the measure, B the threshold (or the mirror)
	//	{ exit !(A >= B) }          exits 1 when A is below B
	//	{ exit (A >= B) ? 0 : 1 }
	//
	// with an optional BEGIN before the block. No END block, no assignment, no other
	// statement: any of them can make the gate unable to fail, and no round of
	// refusing them one by one has ended.
	gateMeas = `\$(?:[0-9]+|NF)\+0`
	gateThr  = `(?:[0-9]+(?:\.[0-9]+)?|([a-z][a-z0-9]*)\+0)`
	// the only pattern prefix: it matches the line go tool cover -func prints for
	// the total, which starts with total:
	gatePre      = `^(?:/\^total:/ ?)?\{ ?;? ?`
	gateTotalPre = `^/\^total:/ ?\{ ?;? ?`
	// awkNewlineRE: the white space around a newline (a statement end in awk).
	awkNewlineRE = regexp.MustCompile(`[ \t]*\n\s*`)
	// an exit that passes ends awk at the FIRST line it runs on, so the two exit
	// forms judge the total only if the pattern lets nothing else through: they
	// take the /^total:/ prefix, not an optional one (found by running them on a
	// table of two lines)
	gateIfRE   = regexp.MustCompile(gatePre + `if ?\( ?` + gateMeas + ` ?< ?` + gateThr + ` ?\) ?exit 1 ?;? ?\}$`)
	gateNotRE  = regexp.MustCompile(gateTotalPre + `exit ?! ?\( ?` + gateMeas + ` ?>= ?` + gateThr + ` ?\) ?;? ?\}$`)
	gateTernRE = regexp.MustCompile(gateTotalPre + `exit ?\( ?` + gateMeas + ` ?>= ?` + gateThr + ` ?\) ?\? ?0 ?: ?1 ?;? ?\}$`)
)

// awkCall is what the command line of an awk gives its program: the names of the
// -v variables, whether -F changes the field separator, and whether an operand
// assigns a variable (awk '...' c=100).
type awkCall struct {
	vars    []string
	fs      bool
	assigns bool
}

// gateShapes is the one list of what the check accepts, for the message.
const gateShapes = `{ if ($N+0 < T) exit 1 } (optionally after /^total:/), /^total:/ { exit !($N+0 >= T) }, /^total:/ { exit ($N+0 >= T) ? 0 : 1 }, where $N is a field of the input line ($3, $NF) and T a number or the one -v variable of the command`

// gateWhy judges t, a program (white space collapsed) that contains exit, against
// the closed list of gate shapes. The meaning is fixed by the shape: the measure
// is a field of the input line (never a variable, never a literal), the threshold
// a number or the one -v variable, and the gate exits 1 when the measure is below
// the threshold. The field separator is the default, and no operand assigns.
func gateWhy(t string, c awkCall) string {
	var m []string
	switch {
	case gateIfRE.MatchString(t):
		m = gateIfRE.FindStringSubmatch(t)
	case gateNotRE.MatchString(t):
		m = gateNotRE.FindStringSubmatch(t)
	case gateTernRE.MatchString(t):
		m = gateTernRE.FindStringSubmatch(t)
	default:
		return "an awk program with an exit that is not one of the gate shapes (accepted: " + gateShapes + "): " + t
	}
	if c.fs || c.assigns {
		return "an awk gate with -F or an operand assignment: the field or the threshold may not be what the program says (accepted: " + gateShapes + ")"
	}
	if m[1] == "" {
		if len(c.vars) > 0 {
			return "an awk gate with a -v variable its program does not use as the threshold (accepted: " + gateShapes + ")"
		}
		return ""
	}
	if len(c.vars) != 1 || c.vars[0] != m[1] {
		return "an awk gate whose threshold " + m[1] + " is not the one -v variable of the command (accepted: " + gateShapes + ")"
	}
	return ""
}

// awkProgramWhy reads an awk program as code and refuses what a filter that only
// computes and prints must not do: read a file or a command (getline, ARGV),
// run one (system, a pipe), write a file (print >), read the environment, or
// load something (@). begin reports a program of BEGIN blocks only, which reads
// no input.
func awkProgramWhy(p string, call awkCall) (why string, begin bool) {
	if m := awkWordRE.FindString(p); m != "" {
		switch m {
		case "ENVIRON":
			return "an awk program reads the environment (ENVIRON): a switch from outside that covblocks --max 0 would drop", false
		case "ARGV", "ARGC":
			return "an awk program names ARGV/ARGC, so it may read a file the command line does not name", false
		}
		return "an awk program writes a file or runs a command (" + m + ")", false
	}
	if strings.Contains(p, "@") {
		return "an awk program uses @, which loads or calls something the check cannot see", false
	}
	if strings.Contains(p, "|") {
		return "an awk program writes a file or runs a command (a pipe)", false
	}
	t := strings.TrimSpace(awkSpaceRE.ReplaceAllString(p, " "))
	if awkPrintRE.MatchString(t) && !strings.Contains(t, `> "/dev/`) {
		return "an awk program writes a file or runs a command (a print redirection)", false
	}
	if strings.Contains(p, "exit") {
		// a newline ends a statement in awk, so it is read as ;: exit and its 1 on
		// two lines is an exit with no number, which exits 0
		if why := gateWhy(awkSpaceRE.ReplaceAllString(awkNewlineRE.ReplaceAllString(strings.TrimSpace(p), " ; "), " "), call); why != "" {
			return why, false
		}
		return "", false
	}
	if !awkProgRE.MatchString(t) {
		return "an awk program that is none of the known gate templates (a pattern and a block of print, exit, assignments and if (a op b)): refused, whatever it does", false
	}
	return "", onlyBegin(t)
}

// onlyBegin reports whether t, a program the templates matched, is made of BEGIN
// blocks only (it reads no input). The templates hold no brace in a string or a
// regular expression, so counting braces is exact.
func onlyBegin(t string) bool {
	depth, start := 0, 0
	for i := 0; i < len(t); i++ {
		switch t[i] {
		case '{':
			if depth == 0 && strings.TrimSpace(t[start:i]) != "BEGIN" {
				return false
			}
			depth++
		case '}':
			depth--
			if depth == 0 {
				start = i + 1
			}
		}
	}
	return depth == 0 && start > 0
}

// sedDelimited returns the index after the delimiter that closes the text
// starting at s[i], or -1 and a reason. A delimiter inside a bracket expression
// reads differently in the sed implementations, so it is refused.
func sedDelimited(s string, i int, delim byte, brackets bool) (int, string) {
	for i < len(s) {
		switch c := s[i]; {
		case c == '\\':
			i += 2
		case brackets && c == '[':
			j := i + 1
			if j < len(s) && s[j] == '^' {
				j++
			}
			if j < len(s) && s[j] == ']' {
				j++
			}
			for ; j < len(s) && s[j] != ']'; j++ {
				if s[j] == delim {
					return -1, "the delimiter inside a bracket expression is read differently by sed implementations"
				}
			}
			i = j + 1
		case c == delim:
			return i + 1, ""
		case c == '\n' && brackets:
			return -1, "a newline in a pattern"
		default:
			i++
		}
	}
	return -1, "a text that does not close"
}

// sedProgramWhy accepts a sed program made of addresses, braces and the commands
// that only select or edit the text (p d D n N P g G h H x = q Q, s and y):
// not the commands that write (w W), read (r R), run (e), or append text.
func sedProgramWhy(p string) string {
	i := 0
	for i < len(p) {
		if c := p[i]; isSp(c) || c == ';' || c == '{' || c == '}' {
			i++
			continue
		}
	addr:
		for i < len(p) {
			switch c := p[i]; {
			case c >= '0' && c <= '9':
				for i < len(p) && p[i] >= '0' && p[i] <= '9' {
					i++
				}
			case c == '$':
				i++
			case c == '/':
				j, why := sedDelimited(p, i+1, '/', true)
				if j < 0 {
					return why
				}
				i = j
				for i < len(p) && (p[i] == 'I' || p[i] == 'M') {
					i++
				}
			default:
				break addr
			}
			if i < len(p) && (p[i] == ',' || p[i] == '~') {
				i++
				continue
			}
			break
		}
		for i < len(p) && (isSp(p[i]) || p[i] == '!') {
			i++
		}
		if i >= len(p) {
			return ""
		}
		switch c := p[i]; c {
		case 'p', 'd', 'D', 'n', 'N', 'P', 'g', 'G', 'h', 'H', 'x', '=', '{', '}':
			i++
		case 'q', 'Q':
			i++
			for i < len(p) && p[i] >= '0' && p[i] <= '9' {
				i++
			}
		case 's', 'y':
			if i+1 >= len(p) || isSp(p[i+1]) || p[i+1] == '\\' || isWordByte(p[i+1]) {
				return "a " + string(c) + " command with an unusual delimiter"
			}
			delim := p[i+1]
			j, why := sedDelimited(p, i+2, delim, true)
			if j < 0 {
				return why
			}
			j, why = sedDelimited(p, j, delim, false)
			if j < 0 {
				return why
			}
			i = j
			if c == 's' {
				for i < len(p) && strings.IndexByte("gpiImM0123456789", p[i]) >= 0 {
					i++
				}
				if i < len(p) && !isSp(p[i]) && p[i] != ';' && p[i] != '}' {
					return "the flag " + string(p[i]) + " of an s command (w writes, e runs)"
				}
			}
		default:
			return "the command " + string(c) + " (it may write, read, run or append)"
		}
	}
	return ""
}
