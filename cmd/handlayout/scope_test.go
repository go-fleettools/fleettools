// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const vtGoMod = `module example.com/app

go 1.22

require (
	github.com/go-widgets/painter v0.17.1
	github.com/go-widgets/toolkit v0.395.3
	github.com/go-widgets/vt v0.1.0
)

replace (
	github.com/go-widgets/painter => ../stubs/painter
	github.com/go-widgets/toolkit => ../stubs/toolkit
	github.com/go-widgets/vt => ../stubs/vt
)
`

const imageArith = `package export

import "image"

func Down(w, h int, b image.Rectangle) (int, int, bool) {
	return min(w, b.Dx()), min(h, b.Dy()), w == b.Dx() && h == b.Dy()
}
`

// The scope is the PACKAGE: a module that requires go-widgets/vt (and so the
// painter) does not make its non-UI packages go-widgets UI packages.
func TestScopeIsThePackageNotTheModule(t *testing.T) {
	app := consumer(t, vtGoMod, map[string]string{"x.go": "package x\n"}, false)
	sub := filepath.Join(app, "export")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "e.go"), []byte(imageArith), 0o644); err != nil {
		t.Fatal(err)
	}
	out, _, code := drive(t, "", "--repo", app)
	if code != 0 || strings.Contains(out, "layout-arithmetic") || strings.Contains(out, "hit-test") {
		t.Fatalf("non-UI package flagged: exit %d, out %q", code, out)
	}

	// the same arithmetic in a package that imports the toolkit is still refused
	ui := filepath.Join(app, "ui")
	if err := os.MkdirAll(ui, 0o755); err != nil {
		t.Fatal(err)
	}
	src := strings.Replace(imageArith, `import "image"`, "import (\n\t\"image\"\n\n\t_ \"github.com/go-widgets/toolkit\"\n)", 1)
	if err := os.WriteFile(filepath.Join(ui, "u.go"), []byte(strings.Replace(src, "package export", "package ui", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	out, _, code = drive(t, "", "--repo", app)
	if code == 0 || !strings.Contains(out, "ui/u.go") || strings.Contains(out, "export/e.go") {
		t.Fatalf("toolkit-importing package: exit %d, out %q", code, out)
	}
}
