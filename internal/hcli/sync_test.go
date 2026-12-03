// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package hcli

import (
	"go/format"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ⛔ hcli is internal/cli built on hamadryad instead of spf13/cobra, for the
// hook commands that start once per tool call of every session. A
// *cobra.Command of one library cannot cross into the other, so the package
// exists twice; this test is what keeps it ONE implementation: every file of
// internal/cli must reappear here, identical after the three import swaps and
// the package name. A fix made in only one copy fails here.
func TestIsTheCliPackageOnHamadryad(t *testing.T) {
	swap := strings.NewReplacer(
		`"github.com/spf13/cobra"`, `"github.com/go-hamadryad/hamadryad/cobra"`,
		`"github.com/spf13/pflag"`, `"github.com/go-hamadryad/hamadryad/pflag"`,
		`"github.com/go-fleettools/fleettools/internal/cli"`, `cli "github.com/go-fleettools/fleettools/internal/hcli"`,
		"package cli_test\n", "package hcli_test\n",
		"package cli\n", "package hcli\n",
	)
	files, err := filepath.Glob(filepath.Join("..", "cli", "*.go"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no internal/cli files read: %v", err)
	}
	for _, f := range files {
		base := filepath.Base(f)
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		want, err := format.Source([]byte(swap.Replace(string(src))))
		if err != nil {
			t.Fatalf("%s: %v", base, err)
		}
		got, err := os.ReadFile(base)
		if err != nil {
			t.Fatalf("internal/cli/%s has no copy here: %v", base, err)
		}
		if string(got) != string(want) {
			t.Errorf("internal/hcli/%s differs from internal/cli/%s beyond the import swap", base, base)
		}
	}
}
