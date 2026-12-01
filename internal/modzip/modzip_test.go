// Package modzip_test holds only the module-zip gate. It lives here, not at
// the module root, because the root .gitignore is an allow-list (no stray
// binaries) and admits no Go file.
package modzip_test

import (
	"testing"

	"golang.org/x/mod/zip"
)

// TestModuleZipIsValid builds nothing and publishes nothing: it asks the same
// checker the go command and proxy.golang.org use whether every file in this
// tree may go into the module zip.
//
// v0.207.0 shipped cmd/sumwait/testdata/fuzz/FuzzParseArg/nul. "nul" is a
// reserved name on Windows, and module.CheckFilePath refuses it on EVERY OS,
// so `go install …@v0.207.0` failed everywhere with "create zip: … malformed
// file path". That tag cannot be installed. This test is the gate that keeps a
// tag from being cut over such a tree again.
func TestModuleZipIsValid(t *testing.T) {
	files, err := zip.CheckDir("../..") // the module root
	for _, f := range files.Invalid {
		t.Errorf("invalid in module zip: %s: %v", f.Path, f.Err)
	}
	for _, f := range files.Omitted {
		t.Logf("omitted from module zip: %s: %v", f.Path, f.Err)
	}
	if err != nil && len(files.Invalid) == 0 {
		t.Fatalf("zip.CheckDir: %v", err)
	}
	if len(files.Valid) == 0 {
		t.Fatal("zip.CheckDir found no valid file: the check read nothing")
	}
}
