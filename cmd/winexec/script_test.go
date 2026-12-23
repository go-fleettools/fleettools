package main

import (
	"strings"
	"testing"
)

// The in-process host runs none of the PowerShell, so the run script is
// asserted by its text: the arguments file must be decoded from its bytes,
// because ReadAllText strips a leading byte order mark (an argument that
// starts with U+FEFF would lose it).
func TestRunScriptKeepsLeadingBOM(t *testing.T) {
	s := runScript("winexec-x")

	if strings.Contains(s, "ReadAllText((Join-Path $d 'args.txt')") {
		t.Fatal("args.txt is read with ReadAllText, which strips a leading BOM")
	}

	if !strings.Contains(s, "ReadAllBytes((Join-Path $d 'args.txt'))") || !strings.Contains(s, "UTF8Encoding $false).GetString(") {
		t.Fatalf("args.txt is not decoded from its bytes:\n%s", s)
	}

	// the argument itself reaches the file as its bytes, BOM included
	if got := commandLine([]string{"\ufeffabc"}); got != "\ufeffabc" {
		t.Fatalf("%q", got)
	}
}
