package main

import (
	"os/exec"
	"strings"
	"testing"
)

// Round 7 of the review of #593: an awk program that holds an exit must be one
// of three closed shapes. Anything else is refused, even when it would be right.
func TestGateWhy593r7(t *testing.T) {
	for _, c := range []struct {
		p    string
		want string // "" = accepted
	}{
		// accepted: the fleet's own gates, and the plain if form
		{"BEGIN { exit !(t+0 >= 100.0) }", ""},
		{"BEGIN { exit !(p+0 >= m+0) }", ""},
		{"BEGIN { exit (p+0 >= 90.0) ? 0 : 1 }", ""},
		{"{ if ($3+0 < 100) exit 1 }", ""},
		{"{ if ($NF+0 <= 99.9) exit 1 }", ""},
		{"/total/{ if ($3+0 < 100) exit 1 }", ""},
		{"BEGIN { if (p+0 < m+0) exit 1 }", ""},
		// M1: an assignment, a string, a bare variable
		{"{c = $3; if (c < 100) exit 1}", "not one of the gate shapes"},
		{"BEGIN { if (p < 100) exit 1 }", "not one of the gate shapes"},
		{`{c = "100"; if ($3+0 < c) exit 1}`, "not one of the gate shapes"},
		{"{if (x > 100) exit 1}", "not one of the gate shapes"},
		// M2: a second block
		{"{if ($3+0 < 100) exit 1} END {exit 0}", "not one of the gate shapes"},
		{"END {exit 0}", "not one of the gate shapes"},
		{"BEGIN { exit 0 } { if ($3+0 < 100) exit 1 }", "not one of the gate shapes"},
		// L1: the wrong direction for a minimum
		{"{if ($3+0 > 100) exit 1}", "ABOVE"},
		{"{if ($3+0 >= 100) exit 1}", "ABOVE"},
		{"BEGIN { exit !(p+0 <= 100) }", "not one of the gate shapes"},
		// two literals
		{"BEGIN { exit !(100 >= 90) }", "two literals"},
		{"{if (1 < 2) exit 1}", "two literals"},
		// a literal on the left
		{"BEGIN { exit !(100 >= p+0) }", "ABOVE"},
		{"BEGIN { exit !(100 <= p+0) }", "not one of the gate shapes"},
		{"{if (100 > $3+0) exit 1}", ""},
		{"{if (100 < $3+0) exit 1}", "ABOVE"},
	} {
		got := gateWhy(awkSpaceRE.ReplaceAllString(c.p, " "))
		if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("gateWhy(%q) = %q; want %q", c.p, got, c.want)
		}
	}
}

// Every accepted program is run by awk on a total line at 85 %: it must exit 1.
// This is the check that found the earlier gates that could not fail.
func TestGateAcceptedProgramsFail593r7(t *testing.T) {
	awk, err := exec.LookPath("awk")
	if err != nil {
		t.Skip("no awk")
	}
	for _, c := range []struct {
		p    string
		vars []string
	}{
		{"BEGIN { exit !(t+0 >= 100.0) }", []string{"-v", "t=85.0"}},
		{"BEGIN { exit !(p+0 >= m+0) }", []string{"-v", "p=85.0", "-v", "m=100"}},
		{"BEGIN { exit (p+0 >= 90.0) ? 0 : 1 }", []string{"-v", "p=85.0"}},
		{"{ if ($3+0 < 100) exit 1 }", nil},
		{"/total/{ if ($3+0 < 100) exit 1 }", nil},
		{"{ if ($NF+0 <= 99.9) exit 1 }", nil},
	} {
		if why, _ := awkProgramWhy(c.p); why != "" {
			t.Errorf("awkProgramWhy(%q) = %q; want accepted", c.p, why)
			continue
		}
		args := append(append([]string{}, c.vars...), c.p)
		cmd := exec.Command(awk, args...)
		cmd.Stdin = strings.NewReader("total:\t(statements)\t85.0%\n")
		err := cmd.Run()
		ee, ok := err.(*exec.ExitError)
		if !ok || ee.ExitCode() != 1 {
			t.Errorf("awk %q at 85%%: err=%v; want exit 1", c.p, err)
		}
	}
}

// The unterminated /re pattern prefix is refused by the closed allowlist
// (gatePre needs the closing slash), as is a quote that never closes.
func TestGateUnterminated593r7(t *testing.T) {
	for _, p := range []string{
		"/total{ if ($3+0 < 100) exit 1 }",
		`{ print "a } `,
		`{ if ($3+0 < 100) exit 1 } "`,
	} {
		if why, _ := awkProgramWhy(p); why == "" {
			t.Errorf("awkProgramWhy(%q) accepted", p)
		}
	}
}
