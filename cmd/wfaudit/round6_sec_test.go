package main

import (
	"os"
	"path/filepath"
	"testing"
)

// Security round 6, finding 4: execGo must not let a go.work above the
// repository adopt the side module. `go list -m` in a module that the parent
// workspace does not list fails unless GOWORK=off.
func TestExecGoIgnoresAParentWorkspace(t *testing.T) {
	root := t.TempDir()
	// the workspace lists another module, so the side module is outside it
	other := filepath.Join(root, "other")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, "go.mod"), []byte("module example.com/other\n\ngo 1.21\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "go.work"), []byte("go 1.21\n\nuse ./other\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOWORK", "")
	mod := filepath.Join(root, "side")
	if err := os.MkdirAll(mod, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mod, "go.mod"), []byte("module example.com/side\n\ngo 1.21\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mod, "s.go"), []byte("package side\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// `go list .` refuses a directory in a module the workspace does not list
	if err := execGo(mod, "list", "."); err != nil {
		t.Errorf("a workspace above the module was used: %v", err)
	}
}
