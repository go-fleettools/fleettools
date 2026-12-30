package main

import (
	"regexp"
	"strings"
	"testing"
)

// psScopeOrDrive lists the prefixes PowerShell accepts before ':' in a
// variable reference: the scope modifiers of about_Scopes and the provider
// drives a script may read (about_Variables, "Variable names that include
// special characters"; about_Providers). Any other "$name:" is parsed as a
// drive-qualified variable; when no name character follows the ':' the
// parser refuses the WHOLE script with InvalidVariableReferenceWithDrive
// before its first line runs. The cure is "${name}:".
var psScopeOrDrive = map[string]bool{
	"env": true, "global": true, "script": true, "local": true,
	"private": true, "using": true, "variable": true, "function": true,
	"alias": true, "workflow": true,
}

func psNameChar(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// psMode is where the scanner stands in the PowerShell text.
type psMode int

const (
	psCode      psMode = iota // code, or the inside of a $( ) subexpression
	psDouble                  // "..." (expandable)
	psSingle                  // '...' (verbatim)
	psHereDbl                 // @" ... "@ (expandable)
	psHereSgl                 // @' ... '@ (verbatim)
	psBlockNote               // <# ... #>
)

type psFrame struct {
	mode  psMode
	depth int // open parentheses, for a psCode frame inside a string
}

// psDriveQualifiedRefs returns the 1-based lines of script holding a
// "$ident:" reference PowerShell refuses to parse, or reads as a drive that
// does not exist: ident is not a known scope or drive, or no name character
// follows the ':'. It follows code, expandable and verbatim strings,
// here-strings, $( ) subexpressions nested in strings, doubled quotes,
// backtick escapes and both kinds of comment, across lines. ended reports
// whether the scan finished where a well-formed script ends (in code, with
// every string, comment and parenthesis closed); when it did not, the
// scanner lost track and its silence is not a pass.
func psDriveQualifiedRefs(script string) (bad []int, ended bool) {
	stack := []psFrame{{mode: psCode}}
	line := 1
	atLineStart := true
	for i := 0; i < len(script); i++ {
		c := script[i]
		top := &stack[len(stack)-1]
		startOfLine := atLineStart
		atLineStart = c == '\n'
		if c == '\n' {
			line++
		}
		switch top.mode {
		case psBlockNote:
			if c == '#' && i+1 < len(script) && script[i+1] == '>' {
				stack = stack[:len(stack)-1]
				i++
			}
		case psSingle:
			if c == '\'' {
				if i+1 < len(script) && script[i+1] == '\'' {
					i++
				} else {
					stack = stack[:len(stack)-1]
				}
			}
		case psHereSgl:
			if startOfLine && strings.HasPrefix(script[i:], "'@") {
				stack = stack[:len(stack)-1]
				i++
			}
		case psDouble, psHereDbl:
			switch {
			case top.mode == psHereDbl && startOfLine && strings.HasPrefix(script[i:], "\"@"):
				stack = stack[:len(stack)-1]
				i++
			case c == '`':
				i++
			case top.mode == psDouble && c == '"':
				if i+1 < len(script) && script[i+1] == '"' {
					i++
				} else {
					stack = stack[:len(stack)-1]
				}
			case c == '$' && i+1 < len(script) && script[i+1] == '(':
				stack = append(stack, psFrame{mode: psCode})
				i++
			case c == '$':
				i = psCheckRef(script, i, line, &bad)
			}
		case psCode:
			switch {
			case c == '`':
				i++
			case c == '<' && i+1 < len(script) && script[i+1] == '#':
				stack = append(stack, psFrame{mode: psBlockNote})
				i++
			case c == '#':
				for i+1 < len(script) && script[i+1] != '\n' {
					i++
				}
			case c == '@' && i+1 < len(script) && (script[i+1] == '"' || script[i+1] == '\''):
				rest := script[i+2:]
				if nl := strings.IndexByte(rest, '\n'); nl >= 0 && strings.TrimSpace(rest[:nl]) == "" {
					mode := psHereDbl
					if script[i+1] == '\'' {
						mode = psHereSgl
					}
					stack = append(stack, psFrame{mode: mode})
					i += 2 + nl // stand on the newline that ends the opener
					line++
					atLineStart = true
				}
			case c == '"':
				stack = append(stack, psFrame{mode: psDouble})
			case c == '\'':
				stack = append(stack, psFrame{mode: psSingle})
			case c == '(':
				top.depth++
			case c == ')':
				if top.depth == 0 && len(stack) > 1 {
					stack = stack[:len(stack)-1]
				} else if top.depth > 0 {
					top.depth--
				}
			case c == '$':
				i = psCheckRef(script, i, line, &bad)
			}
		}
	}
	return bad, len(stack) == 1 && stack[0].depth == 0
}

// psCheckRef judges the reference starting at the '$' at i and returns the
// index of its last character.
func psCheckRef(script string, i, line int, bad *[]int) int {
	k := i + 1
	for k < len(script) && psNameChar(script[k]) {
		k++
	}
	if k == i+1 || k >= len(script) || script[k] != ':' {
		return k - 1
	}
	next := byte(0)
	if k+1 < len(script) {
		next = script[k+1]
	}
	if !psScopeOrDrive[strings.ToLower(script[i+1:k])] || !psNameChar(next) {
		*bad = append(*bad, line)
	}
	return k
}

// psMultilineEOLWithoutCR returns the 1-based lines holding a single-quoted
// '(?m)...' regex whose '$' anchor cannot match a CRLF line: in .NET, as in
// Go, a multiline '$' matches before '\n' only ("Regular expression options",
// Multiline mode, Microsoft Learn), so the '\r' of a CRLF file sits between
// the pattern and the anchor. A '$' must follow '\r?', '\s*', '\s+', '.*' or
// '.+', which all consume the '\r'.
func psMultilineEOLWithoutCR(script string) []int {
	var bad []int
	for n, text := range strings.Split(script, "\n") {
		for rest := text; ; {
			at := strings.Index(rest, "'(?m)")
			if at < 0 {
				break
			}
			rest = rest[at+1:]
			end := strings.IndexByte(rest, '\'')
			if end < 0 {
				break
			}
			pat := rest[:end]
			rest = rest[end+1:]
			for j := 0; j < len(pat); j++ {
				if pat[j] == '\\' {
					j++
					continue
				}
				if pat[j] != '$' {
					continue
				}
				before := pat[:j]
				ok := false
				for _, s := range []string{`\r?`, `\s*`, `\s+`, `.*`, `.+`} {
					if strings.HasSuffix(before, s) {
						ok = true
					}
				}
				if !ok {
					bad = append(bad, n+1)
				}
			}
		}
	}
	return bad
}

func windowsScripts(t *testing.T) map[string]string {
	t.Helper()
	scripts := map[string]string{
		"winprovision.ps1":             provisionScript,
		"winfirstlogon.ps1":            firstLogonScript,
		"winprovision_specialized.ps1": specializedProvisionScript,
		"winverify_specialized.ps1":    specializedVerifyScript,
		"winclocksync.ps1":             clockSyncScript,
	}
	for name, s := range scripts {
		if s == "" {
			t.Fatalf("%s is empty: the embed did not load", name)
		}
	}
	return scripts
}

// TestWindowsScriptsHaveNoDriveQualifiedTypo is the gate for windows-image run
// 51675341497: "$name: plugins list set" in winprovision_specialized.ps1 made
// the specialized build fail at firstlogon after 1 h 35 min.
func TestWindowsScriptsHaveNoDriveQualifiedTypo(t *testing.T) {
	for name, s := range windowsScripts(t) {
		bad, ended := psDriveQualifiedRefs(s)
		if !ended {
			t.Errorf("%s: the scan did not end in code with everything closed: the scanner lost track, so its findings are UNREAD", name)
		}
		for _, n := range bad {
			t.Errorf("%s:%d: \"$ident:\" parses as a drive-qualified variable; write \"${ident}:\"", name, n)
		}
	}
}

// TestWindowsScriptsMultilineRegexToleratesCRLF: cloudbase-init.conf is
// written with CRLF line ends, and '(?m)^\[DEFAULT\][ \t]*$' could not find
// its section header.
func TestWindowsScriptsMultilineRegexToleratesCRLF(t *testing.T) {
	for name, s := range windowsScripts(t) {
		for _, n := range psMultilineEOLWithoutCR(s) {
			t.Errorf("%s:%d: a multiline '$' cannot match a CRLF line; put '\\r?' before it", name, n)
		}
	}
}

// TestPSMultilineEOLJudge proves the CRLF judge refuses and allows, and that
// its premise holds in a regex engine: the refused pattern misses a CRLF
// header and the accepted one finds it.
func TestPSMultilineEOLJudge(t *testing.T) {
	refused := `'(?m)^\[DEFAULT\][ \t]*$'`
	accepted := `'(?m)^\[DEFAULT\][ \t]*\r?$'`
	if got := psMultilineEOLWithoutCR("if ($t -notmatch " + refused + ") {}"); len(got) != 1 {
		t.Errorf("refused pattern: %v, want one finding", got)
	}
	for _, ok := range []string{accepted, `'(?m)^debug=false\s*$'`, `'(?m)^plugins='`, `'(?m)^a\$b'`, `'(?m)^x.*$'`} {
		if got := psMultilineEOLWithoutCR(ok); len(got) != 0 {
			t.Errorf("%s: %v, want none", ok, got)
		}
	}
	crlf := "[x]\r\n[DEFAULT]\r\ndebug=true\r\n"
	if regexp.MustCompile(strings.Trim(refused, "'")).MatchString(crlf) {
		t.Error("premise: the refused pattern matched a CRLF header")
	}
	if !regexp.MustCompile(strings.Trim(accepted, "'")).MatchString(crlf) {
		t.Error("premise: the accepted pattern missed a CRLF header")
	}
}

// TestPSDriveQualifiedRefsJudge proves the reference judge refuses and allows.
func TestPSDriveQualifiedRefsJudge(t *testing.T) {
	cases := []struct {
		src  string
		want int
	}{
		{`Say "$name: plugins list set"`, 1},
		{`throw "$conf_1: x"`, 1},
		{`Say $name: unquoted`, 1},
		{`Say "$env: x"`, 1},
		{`Say "$script: failed"`, 1},
		{"Say \"first\nsecond $name: x\"", 1},
		{"$t = @\"\nline $name: x\n\"@", 1},
		{`Say "$(Get-X "q") $name: x"`, 1},
		{`Say "a" ; Say "$x:"`, 1},
		{`Say "${name}: ok"`, 0},
		{`$sc = "$env:windir\Setup"`, 0},
		{`Say "$Script:x and $global:y"`, 0},
		{`Say '$name: single quotes do not expand'`, 0},
		{"$t = @'\nline $name: verbatim\n'@", 0},
		{"Say \"`$name: escaped\"", 0},
		{`# "$name: in a comment"`, 0},
		{"<# $name: block\ncomment #> Say 1", 0},
		{`Say "it""s $name ok"`, 0},
		{`Say "$name is fine"`, 0},
		{`Say "$($vol.DriveLetter):\"`, 0},
	}
	for _, c := range cases {
		bad, ended := psDriveQualifiedRefs(c.src)
		if len(bad) != c.want || !ended {
			t.Errorf("%q: %d finding(s), ended %v; want %d, ended true", c.src, len(bad), ended, c.want)
		}
	}
	// A scan that loses track must say so instead of reporting zero.
	for _, open := range []string{`Say "unclosed $name`, "$t = @\"\nnever closed\n", `<# open`, `Say 'x`, `Say "$(Get-X"`} {
		if _, ended := psDriveQualifiedRefs(open); ended {
			t.Errorf("%q: ended true, want false (an unclosed construct)", open)
		}
	}
}
