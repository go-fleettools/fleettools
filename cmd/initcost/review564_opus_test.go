package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A binary whose init panics (or is killed) stops printing inittrace lines at
// the package that failed: every later package, and the failing one, are
// absent. A non-zero exit is ignored (main.go:226), so `check` sees FEWER
// allocs than the baseline and answers "ok", exit 0, about a binary that never
// reached main.
func TestR564OpusACrashDuringInitIsNotAPass(t *testing.T) {
	base := filepath.Join(t.TempDir(), "b.json")
	if err := os.WriteFile(base, []byte(`{"total_allocs": 13, "packages": {"foo": 3, "bar": 10}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	bodies := map[string]string{
		"panic in init": lines(fooLine, "panic: boom", "", "goroutine 1 [running]:") + "exit 2",
		"killed":        lines(fooLine) + "kill -9 $$",
	}
	for name, body := range bodies {
		bin := script(t, body)
		if code, out, e := run(t, "check", "--rounds", "1", "--baseline", base, bin); code != 2 {
			t.Errorf("%s: exit %d (want 2, unreadable: init never completed) out %q err %q", name, code, out, e)
		}
	}
}

// printTable looks the TOTAL row up in base.Packages (main.go:260), so the one
// row the gate compares first always reads "[not in baseline]" while
// base.TotalAllocs is never shown.
func TestR564OpusTheTotalRowShowsTheBaselineTotal(t *testing.T) {
	var b strings.Builder
	printTable(&b, nil, Row{Pkg: "total", Allocs: 13}, &baseline{TotalAllocs: 13, Packages: map[string]uint64{}})
	if strings.Contains(b.String(), "not in baseline") || !strings.Contains(b.String(), "[baseline 13]") {
		t.Errorf("total row: %q", b.String())
	}
}

// --deny accepts any string as an exact path (main.go:394). A go-list-style
// pattern with "..." anywhere but a "/..." suffix can never equal an import
// path, so the deny gate is silently disarmed instead of refused as usage.
func TestR564OpusADenyPatternItCannotMatchIsRefused(t *testing.T) {
	for _, p := range []string{"github.com/spf13/cobra...", "golang.org/x/.../unix", "..."} {
		if _, err := parseDeny(p); err == nil {
			t.Errorf("parseDeny(%q) accepted a pattern that matches nothing", p)
		}
	}
}
