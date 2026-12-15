package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
	"golang.org/x/mod/modfile"
)

// The fixer for cover-total-rounded. A step that gates coverage on the rounded
// total of `go tool cover -func` (99.95% prints as 100.0%) is rewritten to
//
//	env "$(go -C "${{ github.workspace }}/tools/covblocks" tool -n github.com/go-fleettools/fleettools/cmd/covblocks)" --max 0 cover.out
//
// the form go-notebook/notebook ci.yml uses. The gate is what the original
// said and nothing else: the lines that print, pick and compare the total are
// replaced by that one command, which exits 1 on one uncovered block. The
// side module tools/covblocks is made by the machinery of the go run/install
// fixer (buildModules), so the version is frozen the same way.
//
// Every refusal leaves the file untouched and says why, because a gate that is
// deleted by mistake is a CI that passes with no coverage check at all.

const covblocksPkg = "github.com/go-fleettools/fleettools/cmd/covblocks"

// covblocksQuery is the version `go get -tool` is asked for. A query, not a
// number: the existing floating-version path freezes it at what it resolves to
// and prints `pinned pkg@latest → vX`, which is the latest release. Tests
// replace it.
var covblocksQuery = "latest"

// covblocksCommand is the line that replaces a gate.
func covblocksCommand(profile string) string {
	return `env "$(go -C "${{ github.workspace }}/tools/covblocks" tool -n ` + covblocksPkg + `)" --max 0 ` + profile + ` || exit 1`
}

var (
	profileRE   = regexp.MustCompile(`--?coverprofile(?:=|\s+)["']?([^\s"';|&)]+)`)
	funcFileRE  = regexp.MustCompile(`-func(?:=|\s+)["']?([^\s"';|&)]+)`)
	plainPathRE = regexp.MustCompile(`^[A-Za-z0-9_./-]+$`)

	cmpNumRE = regexp.MustCompile(`(-lt|-le|-ge|-gt|-eq|-ne|<=|>=|<|>|!=|==)\s*\(?["']?\s*(-?[0-9]+(?:\.[0-9]+)?)`)
	bcRE     = regexp.MustCompile(`\|\s*bc\b`)
	eqNumRE  = regexp.MustCompile(`(?:^|[^=!<>-])=\s*["']?\s*([0-9]+(?:\.[0-9]+)?)`)
	cmpVarRE = regexp.MustCompile(`(-lt|-le|-ge|-gt|-eq|-ne|<=|>=|<|>|!=|==)\s*\(?["']?\s*\$`)

	displayRE  = regexp.MustCompile(`(?i)GITHUB_(STEP_SUMMARY|OUTPUT|ENV|PATH)|badge`)
	redirectRE = regexp.MustCompile(`\d*>>?\s*([^=\s]\S*)`)
	fdDupRE    = regexp.MustCompile(`\d*>&\d+|&>`)
	assignRE   = regexp.MustCompile(`(?:^|[;&|\s({])([A-Za-z_]\w*)=`)
	ifRE       = regexp.MustCompile(`(?:^|[;&|\s{(])if\s`)
	fiRE       = regexp.MustCompile(`(?:^|[;&|\s{(])fi(?:$|[;&|\s})])`)
	segSplitRE = regexp.MustCompile(`[;|&\n]+`)
	assignWord = regexp.MustCompile(`^[A-Za-z_]\w*=`)

	// failRE: an exit that can be non-zero (exit 1, exit !(...), exit $x).
	// It is matched against the skeleton, so a quoted argument reads as Q.
	failRE = regexp.MustCompile(`\bexit\s*(?:[1-9]|!|\(|\$|Q)`)
	// exitWordRE: the command word exit, outside quotes (skeleton).
	exitWordRE = regexp.MustCompile(`(?:^|[\s;&|({])exit\b`)
	// bareTestRE: a test/[ command, which fails the step by its status when it
	// is not the condition of an if (ifRE).
	bareTestRE = regexp.MustCompile(`(?:^|[;&|(]|\$\()\s*(?:test|\[\[?)\s`)
	// orRE: what follows a || up to the end of its line.
	orRE = regexp.MustCompile(`\|\|([^\n]*)`)
)

// displayOnly reports whether a unit only prints the cover table: go tool
// cover -func, alone or piped to tail/head, setting nothing and testing nothing.
func displayOnly(u unit) bool {
	if len(assignedVars(u.skel)) > 0 || ifDepth(u.skel) != 0 || coverTotalRE.MatchString(u.text) || coverCmpRE.MatchString(u.text) {
		return false
	}
	segs := segments(u.skel)
	for _, w := range segs {
		isCover := w[0] == "go" && len(w) >= 3 && w[1] == "tool" && w[2] == "cover"
		if !isCover && w[0] != "tail" && w[0] != "head" {
			return false
		}
	}
	return len(segs) > 0
}

// coverVocabulary is every command a gate may hold: the ones that print, pick
// and compare the total. A gate with another command in it shares its line
// with unrelated work, and deleting it would delete that work.
var coverVocabulary = map[string]bool{
	"tail": true, "head": true, "grep": true, "egrep": true, "awk": true, "gawk": true,
	"sed": true, "cut": true, "tr": true, "read": true, "[": true, "[[": true, "test": true,
	"exit": true, "echo": true, "printf": true, "true": true, ":": true, "bc": true, "expr": true,
}

var shellKeywords = map[string]bool{
	"if": true, "then": true, "else": true, "elif": true, "fi": true, "!": true,
	"while": true, "until": true, "do": true, "done": true, "{": true, "}": true,
}

// skeleton is a script line with its quoted text replaced by Q and the
// commands inside $( ) kept, each opening a new segment: what is left is the
// commands and their unquoted words, which is all the vocabulary check reads.
func skeleton(s string) string {
	var b strings.Builder
	stack := []byte{'c'}
	skip := func(i int, term string) int {
		if j := strings.Index(s[i:], term); j >= 0 {
			return i + j + len(term) - 1
		}
		return len(s)
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		top := stack[len(stack)-1]
		if top == 'd' {
			switch {
			case c == '\\':
				i++
			case c == '"':
				stack = stack[:len(stack)-1]
			case c == '`':
				b.WriteString(" BACKTICK ")
			case strings.HasPrefix(s[i:], "$("):
				stack = append(stack, 'p')
				b.WriteString(" ; ")
				i++
			case strings.HasPrefix(s[i:], "${{"):
				i = skip(i, "}}")
			case strings.HasPrefix(s[i:], "${"):
				i = skip(i, "}")
			}
			continue
		}
		switch {
		case c == '\\':
			b.WriteByte(' ')
			i++
		case c == '\'':
			if j := strings.IndexByte(s[i+1:], '\''); j < 0 {
				i = len(s)
			} else {
				i += j + 1
			}
			b.WriteByte('Q')
		case c == '"':
			stack = append(stack, 'd')
			b.WriteByte('Q')
		case c == '`':
			b.WriteString(" BACKTICK ")
		case strings.HasPrefix(s[i:], "$("):
			stack = append(stack, 'p')
			b.WriteString(" ; ")
			i++
		case strings.HasPrefix(s[i:], "${{"):
			i = skip(i, "}}")
			b.WriteByte('Q')
		case strings.HasPrefix(s[i:], "${"):
			i = skip(i, "}")
			b.WriteByte('Q')
		case c == '(':
			stack = append(stack, 'p')
			b.WriteString(" ; ")
		case c == ')':
			if top == 'p' && len(stack) > 1 {
				stack = stack[:len(stack)-1]
			}
			b.WriteByte(' ')
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// segments splits a skeleton into simple commands, each as its words with the
// leading keywords and assignments removed.
func segments(skel string) [][]string {
	skel = fdDupRE.ReplaceAllString(skel, "")
	var out [][]string
	for _, seg := range segSplitRE.Split(skel, -1) {
		w := strings.Fields(seg)
		for len(w) > 0 && (shellKeywords[w[0]] || assignWord.MatchString(w[0])) {
			w = w[1:]
		}
		if len(w) > 0 {
			out = append(out, w)
		}
	}
	return out
}

// unit is one shell command as written over one or more physical lines.
type unit struct {
	start, end int // script lines, inclusive
	text       string
	skel       string
}

// logicalUnits joins the lines of code that one command spans: a trailing
// backslash, a trailing | or && or ||, an open quote, or an open brace.
func logicalUnits(code []string) []unit {
	var us []unit
	for i := 0; i < len(code); {
		j := i
		for j+1 < len(code) && continues(strings.Join(code[i:j+1], "\n")) {
			j++
		}
		text := strings.Join(code[i:j+1], "\n")
		us = append(us, unit{i, j, text, skeleton(text)})
		i = j + 1
	}
	return us
}

// continues reports whether the command read so far wants another line.
func continues(s string) bool {
	t := strings.TrimRight(s, " \t")
	if strings.HasSuffix(t, "\\") || strings.HasSuffix(t, "|") || strings.HasSuffix(t, "&&") {
		return true
	}
	var q byte
	for i := 0; i < len(s); i++ {
		switch {
		case q == '\'':
			if s[i] == '\'' {
				q = 0
			}
		case q == '"':
			if s[i] == '\\' {
				i++
			} else if s[i] == '"' {
				q = 0
			}
		case s[i] == '\\':
			i++
		case s[i] == '\'' || s[i] == '"':
			q = s[i]
		}
	}
	if q != 0 {
		return true
	}
	sk := skeleton(s)
	return strings.Count(sk, " { ")+strings.Count(sk, "{ ") > strings.Count(sk, "}")+strings.Count(sk, " }")+strings.Count(sk, "; }")
}

func ifDepth(skel string) int {
	return len(ifRE.FindAllString(skel, -1)) - len(fiRE.FindAllString(skel, -1))
}

// assignedVars is the shell variables a unit sets: name=..., or read's words.
func assignedVars(skel string) []string {
	var vars []string
	for _, m := range assignRE.FindAllStringSubmatch(skel, -1) {
		vars = append(vars, m[1])
	}
	for _, w := range segments(skel) {
		if w[0] == "read" {
			for _, a := range w[1:] {
				if !strings.HasPrefix(a, "-") && a != "Q" {
					vars = append(vars, a)
				}
			}
		}
	}
	return vars
}

// refsVar reports whether text reads one of vars: $name or ${name...}.
func refsVar(text string, vars map[string]bool) bool {
	for _, n := range refNames(text) {
		if vars[n] {
			return true
		}
	}
	return false
}

var varRefRE = regexp.MustCompile(`\$\{?([A-Za-z_]\w*)`)

// refNames is the variable names text reads ($name, ${name...}), found in one
// pass: the cost of a lookup is the length of the text, not the number of
// variables.
func refNames(text string) []string {
	var out []string
	for _, m := range varRefRE.FindAllStringSubmatch(text, -1) {
		out = append(out, m[1])
	}
	return out
}

// awkPrograms returns the programs of the awk commands of s: the first
// single-quoted word after an unquoted awk/gawk. A program is code, so an exit
// in it is a real exit; every other quoted string is data (POSIX XCU 2.2: text
// inside quotes is not a command, and 2.3: only unquoted words are tokens that
// can name a command).
func awkPrograms(s string) []string {
	var progs []string
	inAwk := false
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == '\'':
			j := strings.IndexByte(s[i+1:], '\'')
			if j < 0 {
				return progs
			}
			if inAwk && (i == 0 || s[i-1] != '=') {
				progs = append(progs, s[i+1:i+1+j])
				inAwk = false
			}
			i += j + 2
		case c == '"':
			for i++; i < len(s) && s[i] != '"'; i++ {
				if s[i] == '\\' {
					i++
				}
			}
			i++
		case c == '\\':
			i += 2
		case c == ';' || c == '|' || c == '&' || c == '\n':
			inAwk = false
			i++
		case isWordByte(c) && (i == 0 || !isWordByte(s[i-1])):
			j := i
			for j < len(s) && isWordByte(s[j]) {
				j++
			}
			if w := s[i:j]; w == "awk" || w == "gawk" {
				inAwk = true
			}
			i = j
		default:
			i++
		}
	}
	return progs
}

func isWordByte(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

var (
	sedWriteRE = regexp.MustCompile(`(?:^|[\s;{}'"0-9$/])[we]\s+[\w./]|/[gp0-9]*w\s*[\w./]`)
	awkSideRE  = regexp.MustCompile(`\b(?:print|printf)\b[^;}\n]*>>?\s*[("$\w/.]|\bsystem\s*\(|\|\s*getline|\b(?:print|printf)\b[^;}\n]*\|\s*"`)
	sedFlagRE  = regexp.MustCompile(`^-[A-Za-z]*i|^--in-place`)
)

// sideEffect names what a sed or awk command of a gate does besides printing:
// edit a file in place, write to a file or run a command. A gate that does it
// cannot be replaced, because the replacement would drop that work.
func sideEffect(gt string, segs [][]string) string {
	for _, w := range segs {
		switch w[0] {
		case "sed":
			for _, a := range w[1:] {
				if sedFlagRE.MatchString(a) {
					return "sed " + a + " edits a file"
				}
			}
			if sedWriteRE.MatchString(gt) {
				return "a sed command writes or runs something"
			}
		case "awk", "gawk":
			if awkSideRE.MatchString(gt) {
				return "an awk program writes a file or runs a command"
			}
		}
	}
	return ""
}

// gatePlan is where a gate sits in its script and what replaces it.
type gatePlan struct {
	first   int   // script line that takes the covblocks command
	lines   []int // every script line of the gate, first included, ascending
	profile string
}

// planGate decides whether the gate of script (the lines flagged by
// coverTotalLines) can be replaced, and with what. earlier is the text of the
// steps before it in its job. A non-empty reason refuses.
func planGate(script string, flagged []int, earlier string) (gatePlan, string) {
	code := codeLines(script)
	units := logicalUnits(code)
	unitOf := make([]int, len(code))
	for ui, u := range units {
		for l := u.start; l <= u.end; l++ {
			unitOf[l] = ui
		}
	}
	gate := map[int]bool{}
	vars := map[string]bool{}
	join := func(ui int) {
		gate[ui] = true
		for _, v := range assignedVars(units[ui].skel) {
			vars[v] = true
		}
	}
	for _, l := range flagged {
		// a bare `go tool cover -func=PROFILE` that only prints the table is not
		// part of the gate: it stays, as it was
		if !displayOnly(units[unitOf[l]]) {
			join(unitOf[l])
		}
	}
	if len(gate) == 0 {
		return gatePlan{}, "its go tool cover -func lines only print the table, and what reads the total is not tied to them"
	}
	// the units that read what the gate computed are the gate's: the pick of the
	// total and the comparison with 100
	// the candidates and the names they read are computed once; each pass then
	// costs a map lookup per name, so a long script is not scanned per variable
	readers := map[string][]int{} // variable -> candidate units that read it
	for ui, u := range units {
		if !gate[ui] && (coverTotalRE.MatchString(u.text) || (coverCmpRE.MatchString(u.text) && !strings.Contains(u.text, "covblocks"))) {
			for _, n := range refNames(u.text) {
				readers[n] = append(readers[n], ui)
			}
		}
	}
	// a worklist over the variables: each variable is expanded once, so the
	// work is linear in the size of the script
	var queue []string
	for v := range vars {
		queue = append(queue, v)
	}
	for len(queue) > 0 {
		v := queue[0]
		queue = queue[1:]
		for _, ui := range readers[v] {
			if gate[ui] {
				continue
			}
			join(ui)
			queue = append(queue, assignedVars(units[ui].skel)...)
		}
	}
	// an if whose condition is in the gate takes its body, up to its fi
	for ui := 0; ui < len(units); ui++ {
		if !gate[ui] {
			continue
		}
		depth := ifDepth(units[ui].skel)
		for j := ui + 1; depth > 0 && j < len(units); j++ {
			gate[j] = true
			for _, v := range assignedVars(units[j].skel) {
				vars[v] = true
			}
			depth += ifDepth(units[j].skel)
		}
		if depth > 0 {
			return gatePlan{}, "an if of the gate has no fi"
		}
	}
	var uis []int
	for ui := range gate {
		uis = append(uis, ui)
	}
	sort.Ints(uis)
	inGate := make([]bool, len(code))
	var lines []int
	var gtext, gskel strings.Builder
	for _, ui := range uis {
		for l := units[ui].start; l <= units[ui].end; l++ {
			inGate[l] = true
			lines = append(lines, l)
		}
		gtext.WriteString(units[ui].text + "\n")
		gskel.WriteString(units[ui].skel + "\n")
	}
	first := len(code)
	for _, l := range lines {
		first = min(first, l)
	}
	gt, gs := gtext.String(), gskel.String()

	// 1, 2: the profile
	prior := earlier + "\n" + strings.Join(code[:first], "\n")
	var profiles []string
	for _, m := range profileRE.FindAllStringSubmatch(prior, -1) {
		if !slices.Contains(profiles, m[1]) {
			profiles = append(profiles, m[1])
		}
	}
	switch len(profiles) {
	case 0:
		return gatePlan{}, "no go test -coverprofile before the gate in its job, so the profile it reads is unknown"
	case 1:
	default:
		return gatePlan{}, "more than one coverprofile is written before the gate (" + strings.Join(profiles, ", ") + "), so which one it reads is unknown"
	}
	profile := profiles[0]
	if !plainPathRE.MatchString(profile) {
		return gatePlan{}, "the coverprofile " + profile + " is not a plain path"
	}
	for _, l := range flagged {
		if m := funcFileRE.FindStringSubmatch(code[l]); m != nil && m[1] != profile {
			return gatePlan{}, "go tool cover -func reads " + m[1] + ", not the profile " + profile
		}
	}

	// 3: the threshold
	hundred := false
	bcBool := bcRE.MatchString(gt)
	for _, m := range cmpNumRE.FindAllStringSubmatch(gt, -1) {
		v, err := strconv.ParseFloat(m[2], 64)
		if bcBool && (v == 0 || v == 1) && err == nil {
			// `[ "$(echo "$t < 100" | bc)" -eq 1 ]`: bc answers 0 or 1
			continue
		}
		if err != nil || v != 100 {
			return gatePlan{}, "its threshold is " + m[2] + ", not 100: covblocks --max 0 would be stricter"
		}
		hundred = true
	}
	if strings.ContainsAny(gt, "[") || strings.Contains(gt, "test ") {
		for _, m := range eqNumRE.FindAllStringSubmatch(gt, -1) {
			v, err := strconv.ParseFloat(m[1], 64)
			if err != nil || v != 100 {
				return gatePlan{}, "its threshold is " + m[1] + ", not 100: covblocks --max 0 would be stricter"
			}
			hundred = true
		}
	}
	if !hundred && coverCmpRE.MatchString(gt) {
		hundred = true
	}
	if !hundred {
		if cmpVarRE.MatchString(gt) {
			return gatePlan{}, "its threshold is a variable, not 100"
		}
		return gatePlan{}, "it compares nothing with 100, so it is not a 100% gate"
	}

	// 6: a ${{ }} expression
	if strings.Contains(gt, "${{") {
		return gatePlan{}, "its lines hold a ${{ }} expression, which the rewrite cannot keep in step"
	}

	// 5: the total is displayed or written elsewhere
	if displayRE.MatchString(gt) {
		return gatePlan{}, "the total is also written to GITHUB_STEP_SUMMARY/OUTPUT/ENV or a badge"
	}
	for _, w := range segments(gs) {
		if w[0] == "tee" {
			return gatePlan{}, "the total is also displayed (tee), and the rewrite would drop that"
		}
	}
	for _, m := range redirectRE.FindAllStringSubmatch(fdDupRE.ReplaceAllString(gs, ""), -1) {
		if m[1] != "/dev/null" {
			return gatePlan{}, "the total is also written to " + m[1]
		}
	}

	// 4: the lines hold only the gate
	for _, w := range segments(gs) {
		if w[0] == "go" && len(w) >= 3 && w[1] == "tool" && w[2] == "cover" {
			funcSeen := false
			for _, a := range w[3:] {
				switch {
				case a == "-func" || strings.HasPrefix(a, "-func="):
					funcSeen = true
				case strings.HasPrefix(a, "-"):
					return gatePlan{}, "the gate shares its lines with unrelated work (go tool cover " + a + ")"
				}
			}
			if !funcSeen {
				return gatePlan{}, "the gate shares its lines with unrelated work (go tool cover without -func)"
			}
			continue
		}
		if !coverVocabulary[w[0]] {
			return gatePlan{}, "the gate shares its lines with unrelated work (" + w[0] + ")"
		}
	}
	if heredocRE.MatchString(gt) {
		return gatePlan{}, "the gate holds a heredoc"
	}
	if why := sideEffect(gt, segments(gs)); why != "" {
		return gatePlan{}, "the gate shares its lines with unrelated work (" + why + ")"
	}
	// a variable the gate reads but does not set is a switch from outside (a
	// bypass such as ALLOW_LOW_COVERAGE): covblocks --max 0 has none, and
	// dropping it silently would change who can merge
	for _, n := range refNames(gt) {
		if !vars[n] {
			return gatePlan{}, "the gate reads $" + n + ", which it does not set: a bypass or switch that covblocks --max 0 would drop"
		}
	}

	// 7: the gate must fail the step. covblocks --max 0 always does, so a check
	// that only warns (no non-zero exit, `|| true`, `|| echo`) would become a
	// blocking one, which is a change of the repository's policy
	// read from the skeleton, where quoted text is gone: an `exit 1` inside a
	// message is not an exit (POSIX XCU 2.2 quoting, 2.3 token recognition)
	// (an awk program is code in quotes: its exit counts)
	failText := gs + "\n" + strings.Join(awkPrograms(gt), "\n")
	if !failRE.MatchString(failText) && !(bareTestRE.MatchString(gs) && !ifRE.MatchString(gs)) {
		return gatePlan{}, "nothing in it exits non-zero, so it only warns and covblocks --max 0 would make it blocking"
	}
	for _, m := range orRE.FindAllStringSubmatch(gs, -1) {
		if !exitWordRE.MatchString(m[1]) && !failRE.MatchString(strings.Join(awkPrograms(m[1]), "\n")) && !strings.HasPrefix(strings.TrimSpace(m[1]), "{") {
			return gatePlan{}, "its failure is swallowed (|| " + strings.TrimSpace(m[1]) + "), so it only warns and covblocks --max 0 would make it blocking"
		}
	}

	// 5, again: a line outside the gate that reads what the gate computed
	for l, c := range code {
		if !inGate[l] && refsVar(c, vars) {
			return gatePlan{}, "line " + strconv.Itoa(l+1) + " of the step reads a variable the gate sets, so the total is used elsewhere"
		}
	}
	return gatePlan{first: first, lines: lines, profile: profile}, ""
}

// coverEdit is one rewritten step: file lines to delete and the line that takes
// the first gate line's place.
type coverEdit struct {
	file    string
	flines  []int // 0-based file lines of the gate
	first   int   // 0-based file line that is replaced
	repl    string
	inline  bool   // the command is the value of `run: cmd` on one line
	path    [2]int // job index, step index in the job (for the check after)
	want    string // the script the step must hold afterwards
	oneLine int    // 1-based line, for messages
}

// fixCoverGates rewrites the cover-total gates of the workflows under dir and
// makes tools/covblocks. It returns the paths it wrote, the "pinned" lines of
// the side module, and the number of gates rewritten.
func fixCoverGates(out io.Writer, dir, module string, goRun goRunner) (changed, pinned []string, n int, err error) {
	wfs, _ := filepath.Glob(filepath.Join(dir, ".github", "workflows", "*.y*ml"))
	sort.Strings(wfs)
	srcs := map[string][]byte{}
	edits := map[string][]coverEdit{}
	for _, f := range wfs {
		src, err := readBounded(f)
		if err != nil {
			return nil, nil, 0, err
		}
		srcs[f] = src
		es, err := findCoverEdits(out, f, src)
		if err != nil {
			return nil, nil, 0, err
		}
		if len(es) > 0 {
			edits[f] = es
		}
	}
	if len(edits) == 0 {
		return nil, nil, 0, nil
	}
	exists, why, err := covblocksModule(dir)
	if err != nil {
		return nil, nil, 0, err
	}
	if why != "" {
		for _, f := range wfs {
			for _, e := range edits[f] {
				fmt.Fprintf(out, "%s:%d not rewritten: %s\n", filepath.Base(f), e.oneLine, why)
			}
		}
		return nil, nil, 0, nil
	}
	// the rewritten files first, in memory: one that does not parse as the
	// expected workflow is left alone and gets no module
	nexts := map[string][]byte{}
	for _, f := range wfs {
		es := edits[f]
		if len(es) == 0 {
			continue
		}
		next, why := applyCover(srcs[f], es)
		if why != "" {
			fmt.Fprintf(out, "%s:%d not rewritten: %s\n", filepath.Base(f), es[0].oneLine, why)
			continue
		}
		nexts[f] = next
	}
	if len(nexts) == 0 {
		return nil, nil, 0, nil
	}
	if !exists {
		mods := []sideModule{{name: "covblocks", ver: covblocksQuery, pkgs: []string{covblocksPkg}}}
		changed, pinned, err = buildModules(out, dir, module, goRun, mods)
		if err != nil {
			return nil, nil, 0, err
		}
	}
	for _, f := range wfs {
		if _, ok := nexts[f]; !ok {
			continue
		}
		if err := plainFile(f); err != nil {
			return nil, nil, 0, err
		}
		if err := insideRepo(dir, f); err != nil {
			return nil, nil, 0, err
		}
		cur, err := os.ReadFile(f)
		if err != nil {
			return nil, nil, 0, err
		}
		if !bytes.Equal(cur, srcs[f]) {
			return nil, nil, 0, fmt.Errorf("refusing to write %s: it changed while the side module was built; run wfaudit --fix again", f)
		}
	}
	for _, f := range wfs {
		next, ok := nexts[f]
		if !ok {
			continue
		}
		if err := writeAtomic(f, next); err != nil {
			return nil, nil, 0, err
		}
		rel, _ := filepath.Rel(dir, f)
		changed = append(changed, filepath.ToSlash(rel))
		n += len(edits[f])
		fmt.Fprintf(out, "rewrote %d cover-total gate(s) in %s\n", len(edits[f]), rel)
	}
	return changed, pinned, n, nil
}

// covblocksModule says whether tools/covblocks already holds a go.mod with the
// covblocks tool (exists), or why it cannot be used.
func covblocksModule(dir string) (exists bool, why string, err error) {
	mdir := filepath.Join(dir, "tools", "covblocks")
	gm := filepath.Join(mdir, "go.mod")
	if _, serr := os.Lstat(gm); serr != nil {
		if _, derr := os.Lstat(mdir); derr == nil {
			if err := sideModuleFiles(mdir); err != nil {
				return false, "", err
			}
		}
		return false, "", nil
	}
	if err := insideRepo(dir, mdir); err != nil {
		return false, "", err
	}
	if err := plainFile(gm); err != nil {
		return false, "", err
	}
	data, err := readBounded(gm)
	if err != nil {
		return false, "", err
	}
	f, perr := modfile.Parse("go.mod", data, nil) // ParseLax drops tool directives
	if perr != nil || f == nil {
		return false, "tools/covblocks/go.mod does not parse", nil
	}
	for _, t := range f.Tool {
		if t.Path == covblocksPkg {
			return true, "", nil
		}
	}
	return false, "tools/covblocks exists and has no tool directive for " + covblocksPkg, nil
}

// findCoverEdits plans the rewrite of every cover-total gate of one workflow
// and prints a refusal for each one it leaves.
func findCoverEdits(out io.Writer, f string, src []byte) ([]coverEdit, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(src, &doc); err != nil {
		return nil, fmt.Errorf("%s: %w", f, err)
	}
	if len(doc.Content) == 0 {
		return nil, nil
	}
	flines := strings.Split(string(src), "\n")
	base := filepath.Base(f)
	_, jobs := get(doc.Content[0], "jobs")
	if jobs == nil || jobs.Kind != yaml.MappingNode {
		return nil, nil
	}
	var edits []coverEdit
	for ji := 1; ji < len(jobs.Content); ji += 2 {
		job := jobs.Content[ji]
		_, steps := get(job, "steps")
		if steps == nil || steps.Kind != yaml.SequenceNode {
			continue
		}
		jobWhy := jobRefusal(doc.Content[0], job)
		var ts *treeScan
		for si, st := range steps.Content {
			_, run := get(st, "run")
			if run == nil || run.Kind != yaml.ScalarNode {
				continue
			}
			flagged := coverTotalLines(run.Value)
			if len(flagged) == 0 {
				continue
			}
			rb := runBase(run) - 1
			line := rb + flagged[0] + 1
			refuse := func(why string) {
				fmt.Fprintf(out, "%s:%d not rewritten: %s\n", base, line, why)
			}
			if jobWhy != "" {
				refuse(jobWhy)
				continue
			}
			if ts == nil {
				ts = newTreeScan(steps.Content)
			}
			if why := ts.refusal(si, run.Value, flagged[0]); why != "" {
				refuse(why)
				continue
			}
			if run.Style&yaml.FoldedStyle != 0 || run.Style&(yaml.DoubleQuotedStyle|yaml.SingleQuotedStyle) != 0 {
				refuse("its run: is a folded or quoted scalar, whose lines are not the file's lines")
				continue
			}
			if job.Anchor != "" || steps.Anchor != "" || st.Anchor != "" || run.Anchor != "" {
				refuse("its step is a YAML anchor, shared with another place")
				continue
			}
			var earlier []string
			for _, p := range steps.Content[:si] {
				if _, r := get(p, "run"); r != nil && r.Kind == yaml.ScalarNode {
					earlier = append(earlier, r.Value)
				}
			}
			plan, why := planGate(run.Value, flagged, strings.Join(earlier, "\n"))
			if why != "" {
				refuse(why)
				continue
			}
			e, why := placeGate(f, flines, run, plan)
			if why != "" {
				refuse(why)
				continue
			}
			e.path = [2]int{ji, si}
			e.oneLine = line
			edits = append(edits, e)
		}
	}
	return edits, nil
}

// placeGate maps the plan's script lines onto the file's and checks that they
// are the same text.
func placeGate(f string, flines []string, run *yaml.Node, plan gatePlan) (coverEdit, string) {
	rb := runBase(run) - 1
	script := strings.Split(run.Value, "\n")
	e := coverEdit{file: f}
	for _, l := range plan.lines {
		at := rb + l
		fl, sl := strings.TrimSpace(flines[min(max(at, 0), len(flines)-1)]), strings.TrimSpace(script[l])
		same := fl == sl
		if run.Style&yaml.LiteralStyle == 0 {
			same = strings.HasSuffix(fl, sl)
		}
		if at < 0 || at >= len(flines) || !same {
			return coverEdit{}, "its run: lines are not the file's lines (an indentation or scalar style it cannot map)"
		}
		e.flines = append(e.flines, at)
	}
	e.first = rb + plan.first
	cmd := covblocksCommand(plan.profile)
	fl := flines[e.first]
	if run.Style&yaml.LiteralStyle == 0 {
		// `run: cmd` on one line: the gate is the whole value
		if len(script) != 1 || len(plan.lines) != 1 {
			return coverEdit{}, "its run: is a multi-line plain scalar"
		}
		i := strings.LastIndex(fl, run.Value)
		if i < 0 {
			return coverEdit{}, "its run: value is not on one line of the file"
		}
		e.inline = true
		e.repl = fl[:i] + cmd
	} else {
		ind := fl[:len(fl)-len(strings.TrimLeft(fl, " \t"))]
		e.repl = ind + cmd
	}
	if strings.HasSuffix(fl, "\r") {
		e.repl += "\r"
	}
	// the script the step must hold once written
	var want []string
	del := map[int]bool{}
	for _, l := range plan.lines {
		del[l] = true
	}
	for l, s := range script {
		switch {
		case l == plan.first:
			want = append(want, cmd)
		case del[l]:
		default:
			want = append(want, s)
		}
	}
	e.want = strings.TrimRight(strings.Join(want, "\n"), "\n")
	return e, ""
}

// applyCover is applyCoverEdits, a seam: its refusals come from states a
// real workflow cannot reach, so a test replaces it to make every gate refused.
var applyCover = applyCoverEdits

// applyCoverEdits writes the edits into src and checks the result: it parses,
// and every rewritten step holds exactly the script that was planned.
func applyCoverEdits(src []byte, es []coverEdit) ([]byte, string) {
	lines := strings.Split(string(src), "\n")
	drop := map[int]bool{}
	repl := map[int]string{}
	for _, e := range es {
		for _, l := range e.flines {
			if drop[l] {
				return nil, "two gates share a line"
			}
			drop[l] = true
		}
		repl[e.first] = e.repl
	}
	var outl []string
	for i, l := range lines {
		if r, ok := repl[i]; ok {
			outl = append(outl, r)
			continue
		}
		if drop[i] {
			continue
		}
		outl = append(outl, l)
	}
	next := []byte(strings.Join(outl, "\n"))
	var doc yaml.Node
	if err := yaml.Unmarshal(next, &doc); err != nil {
		return nil, "the rewrite does not parse as YAML (" + err.Error() + ")"
	}
	_, jobs := get(doc.Content[0], "jobs")
	for _, e := range es {
		if jobs == nil || e.path[0] >= len(jobs.Content) {
			return nil, "the rewrite changed the shape of the workflow"
		}
		_, steps := get(jobs.Content[e.path[0]], "steps")
		if steps == nil || e.path[1] >= len(steps.Content) {
			return nil, "the rewrite changed the shape of the workflow"
		}
		_, run := get(steps.Content[e.path[1]], "run")
		if run == nil || strings.TrimRight(run.Value, "\n") != e.want {
			return nil, "the rewritten step does not read back as planned"
		}
	}
	return next, ""
}
