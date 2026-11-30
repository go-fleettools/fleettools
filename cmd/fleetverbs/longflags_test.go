package main

import (
	"strings"
	"testing"
)

// flagTree is a command whose only mention of "logs" is in a flag usage, the
// shape of ghget --output, plus a command whose Long help (a constant) holds
// the word and one whose Long and flag usage cannot be read.
func flagTree(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	write(t, dir, "cmd/ghget/main.go", `package main

import "github.com/spf13/cobra"

func RootCmd() *cobra.Command {
	c := &cobra.Command{Use: "ghget <path>", Short: "read a GitHub REST path"}
	var out string
	c.Flags().StringVar(&out, "output", "", "download mode, for endpoints that answer 302 (job logs, artifact zips)")
	c.Flags().BoolP("paginate", "p", false, "follow Link headers")
	return c
}
`)
	write(t, dir, "cmd/longer/main.go", `package main

import "github.com/go-fleettools/fleettools/internal/cli"

const longHelp = "Prints the transcript of a build, line by line:\n  longer --out run.txt"

func New() { cli.New("longer", "prints things", longHelp) }
`)
	write(t, dir, "cmd/dynamic/main.go", `package main

import "github.com/spf13/cobra"

func New() *cobra.Command {
	c := &cobra.Command{Use: "dynamic", Short: "built at run time", Long: build()}
	c.Flags().String("mode", "", usage())
	return c
}
func build() string { return "x" }
func usage() string { return "y" }
`)
	return dir
}

func TestMatchReadsFlagUsageAndNamesTheFlag(t *testing.T) {
	_, out, _ := drive(t, "--match", "logs", flagTree(t))
	want := "flag ghget --output: download mode, for endpoints that answer 302 (job logs, artifact zips)"
	if !strings.Contains(out, want) {
		t.Fatalf("a flag whose usage mentions logs was not found:\n%s", out)
	}
	if strings.Contains(out, "--paginate") {
		t.Fatalf("a flag that does not match was printed:\n%s", out)
	}
}

func TestMatchReadsFlagName(t *testing.T) {
	_, out, _ := drive(t, "--match", "paginate", flagTree(t))
	if !strings.Contains(out, "flag ghget --paginate: follow Link headers") {
		t.Fatalf("flag name not matched:\n%s", out)
	}
}

func TestMatchReadsLongHelpThroughAConstant(t *testing.T) {
	_, out, _ := drive(t, "--match", "transcript", flagTree(t))
	if !strings.Contains(out, "verb longer — prints things (Long help: Prints the transcript of a build, line by line: longer --out run.txt)") {
		t.Fatalf("Long help given as a constant was not searched:\n%s", out)
	}
}

func TestZeroNamesTheLongHelpAndUsagesItCouldNotRead(t *testing.T) {
	_, out, _ := drive(t, "--match", "zzzabsent", flagTree(t))
	for _, want := range []string{
		`not searched: `,
		`Long help of "dynamic" is not a string literal`,
		`usage of flag --mode is not a string literal`,
		"could NOT be read",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("zero output lacks %q:\n%s", want, out)
		}
	}
}

func TestAPackageWithNoHitPrintsNoHeaderAndANonLiteralFlagNameIsNotAFlag(t *testing.T) {
	dir := flagTree(t)
	write(t, dir, "cmd/named/main.go", `package main

import "github.com/spf13/cobra"

func New() *cobra.Command {
	c := &cobra.Command{Use: "named", Short: "x"}
	n := "dyn"
	c.Flags().Int(n, 1, "mentions zzzquux")
	return c
}
`)
	_, out, _ := drive(t, "--match", "zzzquux", dir)
	if strings.Contains(out, "== ") {
		t.Fatalf("a package with no hit printed a header:\n%s", out)
	}
	if strings.Contains(out, "flag named") || strings.Contains(out, "--dyn") {
		t.Fatalf("a flag with a non-literal name was reported:\n%s", out)
	}
	if strings.Contains(out, "not searched: "+dir+"/cmd/named") {
		t.Fatalf("a non-literal flag name was counted as an unreadable usage:\n%s", out)
	}
}
