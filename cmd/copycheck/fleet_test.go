package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-fleettools/fleettools/internal/cli"
	"github.com/go-fleettools/fleettools/internal/copycheck"
)

func fleetRun(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var o, e bytes.Buffer
	code := cli.Drive(RootCmd(), append([]string{"fleet", "compare"}, args...), &o, &e)
	return code, o.String(), e.String()
}

func goDir(t *testing.T, body string) string {
	t.Helper()
	d := t.TempDir()
	if body != "" {
		if err := os.WriteFile(filepath.Join(d, "p.go"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

const tableSrc = `// Package p, RFC 1952.
package p

var t = []int{3, 17, 5, 99, 42, 8, 61, 23, 77, 14, 90, 31, 6, 52, 85, 12, 71, 29, 44, 9}

var oids = "1.2.840.113549.1.7.2 1.2.840.113549.1.7.3 1.2.840.113549.1.7.4 1.2.840.113549.1.7.5"
`

func TestFleetCompareStatuses(t *testing.T) {
	a, b := goDir(t, tableSrc), goDir(t, tableSrc)

	code, out, _ := fleetRun(t, "a="+a, "b="+b)
	for _, want := range []string{"COPY table: 20 numbers", "a p.go:", "CANDIDATE (score", "spec RFC 1952", "CANDIDATES, never verdicts", "read: a, 1 files", "1 copied block(s), 1 candidate"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if code != 1 {
		t.Fatalf("status %d", code)
	}

	code, out, _ = fleetRun(t, "--json", "--shadow", "ref="+b, a)
	var rep copycheck.FleetReport
	if err := json.Unmarshal([]byte(out), &rep); err != nil || code != 1 || len(rep.Copies) != 1 || rep.Read[1].Repo != "ref" {
		t.Fatalf("%d %v %s", code, err, out)
	}

	code, out, _ = fleetRun(t, a, "c="+goDir(t, "package c\n\nvar x = 1\n"))
	if code != 0 {
		t.Fatalf("clean: status %d\n%s", code, out)
	}

	// An unreadable tree is never clean, and the report is still printed.
	code, out, errOut := fleetRun(t, "a="+a, "b="+b, "e="+goDir(t, ""))
	if code != 2 || !strings.Contains(out, "UNREAD e: ") || !strings.Contains(errOut, "could not be read") {
		t.Fatalf("status %d\n%s\n%s", code, out, errOut)
	}

	if code, _, _ := fleetRun(t, a); code != 2 {
		t.Fatalf("one tree: status %d", code)
	}
}

type refusingWriter struct{}

func (refusingWriter) Write([]byte) (int, error) { return 0, errors.New("write refused") }

// Every failure exits 2 and says which it was.
func TestFleetCompareFailures(t *testing.T) {
	a := goDir(t, "package c\n\nvar x = 1\n")
	if code, _, errOut := fleetRun(t, a); code != 2 || !strings.Contains(errOut, "need two trees") {
		t.Errorf("one tree: %d %q", code, errOut)
	}
	var e bytes.Buffer
	code := cli.Drive(RootCmd(), []string{"fleet", "compare", "--json", "a=" + a, "b=" + a}, refusingWriter{}, &e)
	if code != 2 || !strings.Contains(e.String(), "write refused") {
		t.Errorf("unwritable report: %d %q", code, e.String())
	}
	// Without the go command there is no standard library to compare with: the
	// two trees given must not then be reported clean.
	t.Setenv("PATH", t.TempDir())
	if code, _, errOut := fleetRun(t, "--std", "a="+a, "b="+a); code != 2 || !strings.Contains(errOut, "go env GOROOT") {
		t.Errorf("no go command: %d %q", code, errOut)
	}
}

func TestFleetCompareStd(t *testing.T) {
	code, out, errOut := fleetRun(t, "--std", goDir(t, "package c\n\nvar x = 1\n"))
	if code != 0 || !strings.Contains(out, "read: std:crypto") {
		t.Fatalf("status %d\n%s\n%s", code, out, errOut)
	}
}

// An anchor too widely shared to cluster is not clean, and weak groups are said.
func TestFleetCompareOmittedAndWeak(t *testing.T) {
	var args []string
	for range 17 {
		args = append(args, goDir(t, "// Package p, RFC 1952.\npackage p\n"))
	}
	for i := range args {
		args[i] = fmt.Sprintf("r%d=%s", i, args[i])
	}
	code, out, _ := fleetRun(t, args...)
	if code != 1 || !strings.Contains(out, "OMITTED") || !strings.Contains(out, "0 copied block(s), 0 candidate") {
		t.Fatalf("status %d\n%s", code, out)
	}
	code, out, _ = fleetRun(t, "--min-score", "1000", args[0], args[1])
	if code != 0 || !strings.Contains(out, "1 group(s) of shared anchors under the score") {
		t.Fatalf("status %d\n%s", code, out)
	}
}
