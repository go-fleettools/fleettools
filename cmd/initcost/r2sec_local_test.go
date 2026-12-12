//go:build !windows

package main

// Local reviewer tests (security round 2 of #564). Not pushed.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func r2write(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "b.json")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestR2SecCaseFoldedDuplicateTotal(t *testing.T) {
	b, err := readBaseline(r2write(t, `{"total_allocs":1,"packages":{},"Total_Allocs":999999}`))
	if err == nil {
		t.Fatalf("accepted; total_allocs read as %d", b.TotalAllocs)
	}
}

func TestR2SecCaseFoldedDuplicatePackages(t *testing.T) {
	b, err := readBaseline(r2write(t, `{"total_allocs":1,"packages":{"main":1},"PACKAGES":{"main":999999}}`))
	if err == nil {
		t.Fatalf("accepted; packages read as %v", b.Packages)
	}
}

func TestR2SecDenyNeverMatching(t *testing.T) {
	for _, p := range []string{"regexp/", "/regexp", "a//b", "./x", "regexp/.../"} {
		if _, err := parseDeny(p); err == nil {
			t.Errorf("--deny %q accepted", p)
		}
	}
}

func TestR2SecGoListStderrControlBytes(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module x\n\n\x1b]0;r2\x07\x1b[2J foo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := goList(context.Background(), dir, ".")
	if err == nil {
		t.Skip("go list accepted the go.mod")
	}
	t.Logf("error: %q", err.Error())
	if strings.ContainsAny(err.Error(), "\x1b\x07") {
		t.Fatalf("control bytes relayed")
	}
}

func TestR2SecDeepNesting(t *testing.T) {
	start := time.Now()
	for _, body := range []string{
		strings.Repeat("[", maxBaseline-1),
		strings.Repeat(`{"a":`, 9990) + "1" + strings.Repeat("}", 9990),
		`{"total_allocs":1,"packages":` + strings.Repeat(`{"a":`, 9000) + "1" + strings.Repeat("}", 9000) + "}",
		strings.Repeat("[", 9990) + strings.Repeat("]", 9990),
	} {
		if _, err := readBaseline(r2write(t, body)); err == nil {
			t.Errorf("accepted %d bytes of nesting", len(body))
		}
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %v", d)
	}
}

func TestR2SecOddBaselines(t *testing.T) {
	for _, body := range []string{
		`null`, `[]`, `{"total_allocs":-1,"packages":{}}`, `{"total_allocs":1.5,"packages":{}}`,
		`{"total_allocs":18446744073709551616,"packages":{}}`, `{"total_allocs":1,"packages":null}`,
		`{"total_allocs":1,"packages":{"a":-1}}`, `{"total_allocs":1,"packages":{},"x":1}`,
		`{"total_allocs":1,"packages":{}} {}`, "{\"total_allocs\":1,\"packages\":{}}\x00",
		`{"total_allocs":"1","packages":{}}`,
	} {
		if b, err := readBaseline(r2write(t, body)); err == nil {
			t.Errorf("accepted %q as %+v", body, b)
		}
	}
}
