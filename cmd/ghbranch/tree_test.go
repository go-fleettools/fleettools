package main

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

const mainSHA = "abcdef0123456789abcdef0123456789abcdef01"

func commitBody(tree string) string {
	return fmt.Sprintf(`{"sha":"x","tree":{"sha":%q}}`, tree)
}

func mainBody(sha, tree string) string {
	return fmt.Sprintf(`{"sha":%q,"commit":{"tree":{"sha":%q}}}`, sha, tree)
}

// treeServer has an unlanded branch "new" (head "n") and overrides the two
// tree reads.
func treeServer(t *testing.T, mine, tip reply) *server {
	t.Helper()
	s := newServer(t)
	s.branches["new"] = &fakeBranch{sha: "n"}
	s.override = map[string]reply{
		"/repos/o/r/git/commits/n$": mine,
		"/repos/o/r/commits/main$":  tip,
	}
	return s
}

func TestTreeIdenticalIsLanded(t *testing.T) {
	s := treeServer(t, reply{200, commitBody("T1")}, reply{200, mainBody(mainSHA, "T1")})
	out, err := s.run(t, "o/r", "delete", "new", "--dry-run")
	if err != nil {
		t.Fatalf("identical tree must be deletable: %v\n%s", err, out)
	}
	if !strings.Contains(out, "landed: tree identical to main abcdef0\n") {
		t.Fatalf("report line missing or wrong prefix:\n%s", out)
	}
	if strings.Contains(out, "abcdef01") {
		t.Fatalf("prefix must be 7 characters:\n%s", out)
	}
	if s.writes() != 0 {
		t.Fatal("dry run wrote")
	}
}

func TestTreeIdenticalDeletes(t *testing.T) {
	s := treeServer(t, reply{200, commitBody("T1")}, reply{200, mainBody(mainSHA, "T1")})
	if out, err := s.run(t, "o/r", "delete", "new"); err != nil || len(s.deleted) != 1 {
		t.Fatalf("err=%v deleted=%v\n%s", err, s.deleted, out)
	}
}

func TestTreeDiffersRefused(t *testing.T) {
	s := treeServer(t, reply{200, commitBody("T1")}, reply{200, mainBody(mainSHA, "T2")})
	out, err := s.run(t, "o/r", "delete", "new", "--dry-run")
	if err == nil || !strings.Contains(out, "unlanded") {
		t.Fatalf("a different tree must be refused: %v\n%s", err, out)
	}
	if strings.Contains(out, "tree comparison failed") || strings.Contains(out, "landed: tree") {
		t.Fatalf("a clean difference is neither a failure nor identical:\n%s", out)
	}
}

func TestTreeReadFailureRefused(t *testing.T) {
	good := func(tree string) reply { return reply{200, commitBody(tree)} }
	tipOK := reply{200, mainBody(mainSHA, "T1")}
	cases := []struct {
		name      string
		mine, tip reply
		cause     string // the reason must name the read that failed, not "empty"
	}{
		{"branch commit read fails", reply{http.StatusInternalServerError, "boom"}, tipOK, "500 Internal Server Error: boom"},
		{"default read fails", good("T1"), reply{http.StatusNotFound, "nope"}, "404 Not Found: nope"},
		{"branch commit not json", reply{200, "<html>"}, tipOK, "invalid character"},
		{"default not json", good("T1"), reply{200, "<html>"}, "invalid character"},
		{"both fail", reply{500, "x"}, reply{500, "y"}, "500 Internal Server Error: x"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := treeServer(t, c.mine, c.tip)
			out, err := s.run(t, "o/r", "delete", "new", "--dry-run")
			if err == nil || !strings.Contains(out, "unlanded") || !strings.Contains(out, "tree comparison failed") {
				t.Fatalf("a read failure must refuse: %v\n%s", err, out)
			}
			if strings.Contains(out, "landed: tree") {
				t.Fatalf("a read failure is not identical:\n%s", out)
			}
			if !strings.Contains(out, c.cause) || strings.Contains(out, "came back empty") {
				t.Fatalf("the reason must be the failed read %q:\n%s", c.cause, out)
			}
		})
	}
}

func TestTreeEmptyShaRefused(t *testing.T) {
	cases := []struct {
		name      string
		mine, tip reply
	}{
		{"both empty (equal!)", reply{200, commitBody("")}, reply{200, mainBody(mainSHA, "")}},
		{"branch tree empty", reply{200, commitBody("")}, reply{200, mainBody(mainSHA, "T1")}},
		{"default tree empty", reply{200, commitBody("T1")}, reply{200, mainBody(mainSHA, "")}},
		{"no tree field", reply{200, `{}`}, reply{200, `{}`}},
		{"default sha empty", reply{200, commitBody("T1")}, reply{200, mainBody("", "T1")}},
		{"default sha shorter than 7", reply{200, commitBody("T1")}, reply{200, mainBody("abcdef", "T1")}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := treeServer(t, c.mine, c.tip)
			out, err := s.run(t, "o/r", "delete", "new", "--dry-run")
			if err == nil || !strings.Contains(out, "unlanded") || strings.Contains(out, "landed: tree") {
				t.Fatalf("an empty sha must refuse: %v\n%s", err, out)
			}
		})
	}
}

func TestTreeSevenCharShaAccepted(t *testing.T) {
	s := treeServer(t, reply{200, commitBody("T1")}, reply{200, mainBody("abcdefg", "T1")})
	out, err := s.run(t, "o/r", "delete", "new", "--dry-run")
	if err != nil || !strings.Contains(out, "tree identical to main abcdefg") {
		t.Fatalf("%v\n%s", err, out)
	}
}

// A branch already landed by compare never reads trees.
func TestTreeNotReadWhenReachable(t *testing.T) {
	s := treeServer(t, reply{500, "x"}, reply{500, "y"})
	s.cmpBase["main...n"] = "behind"
	out, err := s.run(t, "o/r", "delete", "new", "--dry-run")
	if err != nil || strings.Contains(out, "tree") {
		t.Fatalf("%v\n%s", err, out)
	}
}
