package main

import (
	"strings"
	"testing"
)

// psScopeOrDrive lists the prefixes PowerShell accepts before ':' in a
// variable reference: the scope modifiers of about_Scopes and the provider
// drives a script may read (about_Variables, "Variable names that include
// special characters"; about_Providers). Any other "$name:" inside an
// expandable (double-quoted) string is parsed as a drive-qualified variable
// and fails the WHOLE script with InvalidVariableReferenceWithDrive before
// its first line runs; the cure is "${name}:".
var psScopeOrDrive = map[string]bool{
	"env": true, "global": true, "script": true, "local": true,
	"private": true, "using": true, "variable": true, "function": true,
	"alias": true, "workflow": true,
}

// psDriveQualifiedRefs returns the 1-based lines of script holding a
// "$ident:" reference, inside a double-quoted string, whose ident is not a
// scope or drive PowerShell knows. Single-quoted strings, comments and
// backtick-escaped dollars are skipped: PowerShell expands none of them.
func psDriveQualifiedRefs(script string) []int {
	var bad []int
	for i, line := range strings.Split(script, "\n") {
		inDouble, inSingle := false, false
		for j := 0; j < len(line); j++ {
			c := line[j]
			switch {
			case inSingle:
				if c == '\'' {
					inSingle = false
				}
			case c == '`':
				j++ // the next character is literal
			case !inDouble && c == '#':
				j = len(line)
			case !inDouble && c == '\'':
				inSingle = true
			case c == '"':
				inDouble = !inDouble
			case inDouble && c == '$':
				k := j + 1
				for k < len(line) && (line[k] == '_' || line[k] >= 'a' && line[k] <= 'z' ||
					line[k] >= 'A' && line[k] <= 'Z' || line[k] >= '0' && line[k] <= '9') {
					k++
				}
				if k > j+1 && k < len(line) && line[k] == ':' &&
					!psScopeOrDrive[strings.ToLower(line[j+1:k])] {
					bad = append(bad, i+1)
				}
				j = k - 1
			}
		}
	}
	return bad
}

// TestWindowsScriptsHaveNoDriveQualifiedTypo is the gate for windows-image run
// 51675341497: "$name: plugins list set" in winprovision_specialized.ps1 made
// the specialized build fail at firstlogon after 1 h 35 min.
func TestWindowsScriptsHaveNoDriveQualifiedTypo(t *testing.T) {
	scripts := map[string]string{
		"winprovision.ps1":             provisionScript,
		"winfirstlogon.ps1":            firstLogonScript,
		"winprovision_specialized.ps1": specializedProvisionScript,
		"winverify_specialized.ps1":    specializedVerifyScript,
	}
	for name, s := range scripts {
		if s == "" {
			t.Fatalf("%s is empty: the embed did not load", name)
		}
		for _, n := range psDriveQualifiedRefs(s) {
			t.Errorf("%s:%d: \"$ident:\" in a double-quoted string parses as a drive-qualified variable; write \"${ident}:\"", name, n)
		}
	}
}

// TestPSDriveQualifiedRefsJudge proves the judge both refuses and allows.
func TestPSDriveQualifiedRefsJudge(t *testing.T) {
	cases := []struct {
		src  string
		want int
	}{
		{`Say "$name: plugins list set"`, 1},
		{`throw "$conf_1: x"`, 1},
		{`Say "${name}: ok"`, 0},
		{`$sc = "$env:windir\Setup"`, 0},
		{`Say "$Script:x and $global:y"`, 0},
		{`Say '$name: single quotes do not expand'`, 0},
		{"Say \"`$name: escaped\"", 0},
		{`# "$name: in a comment"`, 0},
		{`Say "$name is fine"`, 0},
		{`Say "a" ; Say "$x:"`, 1},
	}
	for _, c := range cases {
		if got := len(psDriveQualifiedRefs(c.src)); got != c.want {
			t.Errorf("%q: %d finding(s), want %d", c.src, got, c.want)
		}
	}
}
