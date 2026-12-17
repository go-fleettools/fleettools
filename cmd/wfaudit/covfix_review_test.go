package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// fixOnce runs --fix on one workflow and returns the workflow and the report.
func fixOnce(t *testing.T, wf string) (string, string) {
	t.Helper()
	covblocksQuery = "latest"
	dir := fixtureRepo(t, wf)
	var calls []call
	var out bytes.Buffer
	if _, _, err := fixRepo(&out, dir, "github.com/o/r", fakeCovGo(&calls)); err != nil {
		t.Fatal(err)
	}
	return readFile(t, filepath.Join(dir, ".github", "workflows", "ci.yml")), out.String()
}

const covPct = "\"$(go tool cover -func=cover.out | tail -1 | awk '{print $3}')\""

func TestFixCoverGateKeepsAnExplicitFailureWhateverErrexitIs(t *testing.T) {
	cases := []struct{ name, in string }{
		{"set +e then more", covStep("          set +e\n          if [ " + covPct + " != \"100.0%\" ]; then\n" +
			"            echo low\n            exit 1\n          fi\n          echo done\n")},
		{"shell bash {0}", "      - name: cover\n        shell: bash {0}\n        run: |\n" + covTest +
			"          test " + covPct + " = \"100.0%\" || exit 1\n          echo after\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, out := fixOnce(t, covWorkflow(c.in))
			if !strings.Contains(got, covCmd+"\n") {
				t.Fatalf("not rewritten with an explicit exit:\n%s\n%s", got, out)
			}
			if _, err := exec.LookPath("bash"); err != nil || runtime.GOOS == "windows" {
				t.Skip("needs bash")
			}
			// run the new line with errexit off and a covblocks that fails:
			// the step must still exit non-zero, and stop there
			dir := t.TempDir()
			fail := filepath.Join(dir, "covblocks")
			if err := os.WriteFile(fail, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "go"), []byte("#!/bin/sh\necho "+fail+"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			line := strings.ReplaceAll(covCmd, "${{ github.workspace }}", dir)
			cmd := exec.Command("bash", "-c", "set +e\n"+line+"\necho reached")
			cmd.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			o, err := cmd.CombinedOutput()
			if err == nil || strings.Contains(string(o), "reached") {
				t.Errorf("the rewritten line did not fail the step under set +e: err=%v out=%q", err, o)
			}
		})
	}
}

// A line that picks the total into a variable, or opens an if on it, is the
// gate's and is replaced; only a line that prints the table is kept.
func TestFixCoverGateReplacesTheLinesThatPickTheTotal(t *testing.T) {
	cases := []struct{ name, in string }{
		{"assignment", "          total=$(go tool cover -func=cover.out | tail -1)\n          if [ \"${total##* }\" != \"100.0%\" ]; then exit 1; fi\n"},
		{"if on the table", "          if go tool cover -func=cover.out | tail -1 | grep -q 100.0%; then\n            :\n          else\n            exit 1\n          fi\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, out := fixOnce(t, covWorkflow(covStep(c.in)))
			if want := covWorkflow(covStep("          " + covCmd + "\n")); got != want {
				t.Errorf("got:\n%s\nwant:\n%s\n%s", got, want, out)
			}
		})
	}
}

func TestFixCoverGateKeepsTheTablePrintLine(t *testing.T) {
	got, out := fixOnce(t, covWorkflow(covStep("          go tool cover -func=cover.out\n"+
		"          total=$(go tool cover -func=cover.out | grep total | awk '{print $3}')\n"+
		"          if [ \"$total\" != \"100.0%\" ]; then exit 1; fi\n")))
	want := covStep("          go tool cover -func=cover.out\n          " + covCmd + "\n")
	if got != covWorkflow(want) {
		t.Errorf("got:\n%s\nwant:\n%s\n%s", got, covWorkflow(want), out)
	}
}

func TestFixCoverGateRefusesWhatItWouldMakeBlockingOrWhatDoesOtherWork(t *testing.T) {
	cases := []struct{ name, in, reason string }{
		{"html on the gate line", covStep("          go tool cover -html=cover.out -o cov.html; test " + covPct + " = \"100.0%\" || exit 1\n"), "go tool cover"},
		{"advisory, no exit", covStep("          if [ " + covPct + " != \"100.0%\" ]; then\n            echo \"::warning::coverage below 100\"\n          fi\n"), "only warns"},
		{"or true", covStep("          go tool cover -func=cover.out | grep total | awk '{ if ($3+0 < 100) exit 1 }' || true\n"), "swallowed"},
		{"exit 0 only", covStep("          if [ " + covPct + " = \"100.0%\" ]; then exit 0; fi\n          echo partial\n"), "only warns"},
		{"go tool cover without -func", covStep("          go tool cover; test " + covPct + " = \"100.0%\" || exit 1\n"), "without -func"},
		{"table line and an unrelated check", covStep("          go tool cover -func=cover.out\n          grep total x.txt | awk '{ if ($3+0 < 100) exit 1 }'\n"), "not tied"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := covWorkflow(c.in)
			got, out := fixOnce(t, in)
			if got != in {
				t.Errorf("a refused gate was rewritten:\n%s", got)
			}
			if !strings.Contains(out, "not rewritten: ") || !strings.Contains(out, c.reason) {
				t.Errorf("no refusal naming %q:\n%s", c.reason, out)
			}
		})
	}
}
