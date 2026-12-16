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
				w.dyn = true
				i += 2 + j
			case c == '$' && i+1 < len(raw) && raw[i+1] == '(':
				j := skipParen(raw, i+1)
				if j < 0 {
					return nil, "a $( ) that does not close"
				}
				w.dyn = true
				i = j
			case c == '$' && i+1 < len(raw) && raw[i+1] == '{':
				j := strings.IndexByte(raw[i:], '}')
				if j < 0 {
					return nil, "a ${ } that does not close"
				}
				w.dyn = true
				i += max(j, 0) + 1
			case c == '<' && i+1 < len(raw) && raw[i+1] == '(':
				j := skipParen(raw, i+1)
				if j < 0 {
					return nil, "a <( ) that does not close"
				}
				w.dyn = true
				i = j
			case c == '$' || c == '*' || c == '?' || c == '[':
				w.dyn = true // a variable or a glob: the value is not the text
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
			w.dyn = false // the test command, not a glob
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
	inRedirRE   = regexp.MustCompile(`^\d*<`)
	hereStrRE   = regexp.MustCompile(`^\d*<<<$`)
	outOpOnlyRE = regexp.MustCompile(`^(?:\d*>>?|&>>?)$`)
	outRedirRE  = regexp.MustCompile(`^(?:\d*>|&>)`)
)

// operands separates the words of a command from its redirections: a here-string
// is input (its word is skipped), a > redirection writes (the redirect module of
// planGate judges where), and any other < reads a file, which is refused.
func operands(ws []lword) (args []lword, herestr bool, why string) {
	for k := 0; k < len(ws); k++ {
		a := ws[k]
		switch {
		case a.quoted && !strings.HasPrefix(a.src, "'") && !strings.HasPrefix(a.src, "\""):
			args = append(args, a)
		case hereStrRE.MatchString(a.src):
			herestr = true
			k++
		case inRedirRE.MatchString(a.src):
			return nil, false, "it reads a file through a < redirection (" + a.src + ")"
		case outOpOnlyRE.MatchString(a.src):
			k++
		case outRedirRE.MatchString(a.src):
		default:
			args = append(args, a)
		}
	}
	return args, herestr, ""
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
		for k := 0; k < len(args); k++ {
			a := args[k]
			isOpt, w := optionOf(a)
			switch {
			case w != "":
				return 0, false, herestr, w
			case !isOpt:
				ops = append(ops, a)
			case (a.val == "-F" || a.val == "-v") && !a.quoted:
				if _, ok := needsValue(&k); !ok {
					return 0, false, herestr, "awk " + a.val + " has no value"
				}
			case len(a.val) > 2 && (strings.HasPrefix(a.val, "-F") || strings.HasPrefix(a.val, "-v")) && !strings.HasPrefix(a.val, "-v-"):
			default:
				return 0, false, herestr, bad(a)
			}
		}
		if len(ops) == 0 || !ops[0].single {
			return 0, false, herestr, "an awk program is not a single-quoted word, so what it does is unknown"
		}
		why, begin = awkProgramWhy(ops[0].val)
		if why != "" {
			return 0, false, herestr, why
		}
		for _, o := range ops[1:] {
			if !assignWord.MatchString(o.src) {
				files++
			}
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
	args, _, why := operands(cw[1:])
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

// awkStrip replaces the string and regular-expression literals of an awk
// program by one byte each and drops the comments, so that what is left is code.
// A string naming /dev/stderr, /dev/stdout or /dev/null reads as awkDev.
const (
	awkStr = '\x01'
	awkRe  = '\x02'
	awkDev = '\x03'
)

func awkRegexAllowed(t string) bool {
	t = strings.TrimRight(t, " \t")
	if t == "" {
		return true
	}
	c := t[len(t)-1]
	switch {
	case c == ')' || c == ']' || c == awkStr || c == awkRe || c == awkDev || c >= '0' && c <= '9':
		return false
	case isWordByte(c):
		j := len(t)
		for j > 0 && isWordByte(t[j-1]) {
			j--
		}
		switch t[j:] {
		case "print", "printf", "return", "else", "do":
			return true
		}
		return false
	}
	return true
}

func awkStrip(p string) (string, string) {
	var b strings.Builder
	for i := 0; i < len(p); {
		c := p[i]
		switch {
		case c == '"':
			j := i + 1
			for j < len(p) && p[j] != '"' {
				if p[j] == '\\' {
					j++
				}
				if j < len(p) && p[j] == '\n' {
					return "", "a string that runs over a line"
				}
				j++
			}
			if j >= len(p) {
				return "", "a string that does not close"
			}
			switch p[i+1 : j] {
			case "/dev/stderr", "/dev/stdout", "/dev/null":
				b.WriteByte(awkDev)
			default:
				b.WriteByte(awkStr)
			}
			i = j + 1
		case c == '/' && awkRegexAllowed(b.String()):
			j := i + 1
			for j < len(p) && p[j] != '/' {
				switch {
				case p[j] == '\n':
					return "", "a regular expression that runs over a line"
				case p[j] == '\\':
					j++
				case p[j] == '[':
					j++
					if j < len(p) && p[j] == '^' {
						j++
					}
					if j < len(p) && p[j] == ']' {
						j++
					}
					for j < len(p) && p[j] != ']' && p[j] != '\n' {
						if p[j] == '\\' {
							j++
						}
						j++
					}
				}
				j++
			}
			if j >= len(p) {
				return "", "a regular expression that does not close"
			}
			b.WriteByte(awkRe)
			i = j + 1
		case c == '#':
			for i < len(p) && p[i] != '\n' {
				i++
			}
		default:
			b.WriteByte(c)
			i++
		}
	}
	return b.String(), ""
}

var (
	awkWordRE  = regexp.MustCompile(`\b(?:getline|system|ENVIRON|ARGV|ARGC)\b`)
	awkPrintRE = regexp.MustCompile(`\b(?:print|printf)\b`)
)

// awkProgramWhy reads an awk program as code and refuses what a filter that only
// computes and prints must not do: read a file or a command (getline, ARGV),
// run one (system, a pipe), write a file (print >), read the environment, or
// load something (@). begin reports a program of BEGIN blocks only, which reads
// no input.
func awkProgramWhy(p string) (why string, begin bool) {
	t, w := awkStrip(p)
	if w != "" {
		return "an awk program the check cannot read (" + w + ")", false
	}
	if m := awkWordRE.FindString(t); m != "" {
		switch m {
		case "ENVIRON":
			return "an awk program reads the environment (ENVIRON): a switch from outside that covblocks --max 0 would drop", false
		case "ARGV", "ARGC":
			return "an awk program names ARGV/ARGC, so it may read a file the command line does not name", false
		}
		return "an awk program writes a file or runs a command (" + m + ")", false
	}
	if strings.Contains(t, "@") {
		return "an awk program uses @, which loads or calls something the check cannot see", false
	}
	for i := 0; i < len(t); i++ {
		if t[i] != '|' {
			continue
		}
		if i+1 < len(t) && t[i+1] == '|' {
			i++
			continue
		}
		return "an awk program writes a file or runs a command (a pipe)", false
	}
	if loc := awkPrintRE.FindStringIndex(t); loc != nil {
		rest := t[loc[1]:]
		for i := 0; i < len(rest); i++ {
			if rest[i] != '>' {
				continue
			}
			j := i + 1
			if j < len(rest) && rest[j] == '>' {
				j++
			}
			tail := strings.TrimLeft(rest[j:], " \t")
			if tail == "" || tail[0] != awkDev {
				return "an awk program writes a file or runs a command (a print redirection)", false
			}
			after := strings.TrimLeft(tail[1:], " \t")
			if after != "" && after[0] != ';' && after[0] != '}' && after[0] != '\n' {
				return "an awk program writes a file or runs a command (a print redirection)", false
			}
			i = j
		}
	}
	return "", onlyBegin(t)
}

// onlyBegin reports whether code is a sequence of BEGIN blocks and nothing else.
func onlyBegin(t string) bool {
	n := 0
	for i := 0; ; {
		for i < len(t) && (isSp(t[i]) || t[i] == ';') {
			i++
		}
		if i >= len(t) {
			return n > 0
		}
		if !strings.HasPrefix(t[i:], "BEGIN") {
			return false
		}
		i += len("BEGIN")
		for i < len(t) && isSp(t[i]) {
			i++
		}
		if i >= len(t) || t[i] != '{' {
			return false
		}
		depth := 0
		for ; i < len(t); i++ {
			if t[i] == '{' {
				depth++
			} else if t[i] == '}' {
				depth--
				if depth == 0 {
					i++
					break
				}
			}
		}
		if depth != 0 {
			return false
		}
		n++
	}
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
