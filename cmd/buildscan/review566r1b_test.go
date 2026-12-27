package main

import (
	"bytes"
	"slices"
	"strings"
	"testing"
)

// Opus D3: the sweep over the changed lines holds the branch of recordVet that
// leaves an inherited configuration out of the passed ones AND keeps the others in.
func TestRecordVetFilesTheCleanConfigurationsAndOnlyThem(t *testing.T) {
	dir := baseWithFinding(t)
	commit(t, dir, "NOTES.md", "x\n")
	inh := config{goos: "linux", goarch: "amd64", dir: "."}
	clean := config{goos: "linux", goarch: "arm64", dir: "."}
	var errOut bytes.Buffer
	recordVet(&errOut, dir, finding{
		configs:      []config{inh, clean},
		inherited:    []string{"a finding"},
		inheritedCfg: []string{inh.key()},
		base:         "b",
	})
	r, ok, err := lookupRecord(git(t, dir, "rev-parse", "HEAD^{tree}"))
	if err != nil || !ok {
		t.Fatalf("no record: %v %v %q", ok, err, errOut.String())
	}
	if !slices.Equal(r.Configs, []string{clean.key()}) {
		t.Fatalf("passed configurations %v, want only %s", r.Configs, clean.key())
	}
}

// The report says INHERITED, with the count of those judged, and not "passed".
func TestReportSaysInheritedForAConfigurationTheBaseAlreadyFails(t *testing.T) {
	f := finding{
		repo:         "o/r",
		configs:      []config{{goos: "linux", goarch: "amd64", dir: "."}, {goos: "linux", goarch: "arm64", dir: "."}},
		orphans:      map[string][]string{},
		unbuilt:      map[string]int{},
		inherited:    []string{"x"},
		inheritedCfg: []string{config{goos: "linux", goarch: "amd64", dir: "."}.key()},
	}
	var out bytes.Buffer
	report([]finding{f}, false, true, true, true, &out)
	got := out.String()
	if !strings.Contains(got, "go vet judged 1 of 2; INHERITED, not judged") {
		t.Fatalf("%s", got)
	}
	if strings.Contains(got, "go vet passed under all") {
		t.Fatalf("an inherited configuration was called passed:\n%s", got)
	}
}
