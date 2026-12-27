package main

import (
	"strings"
	"testing"
)

// A job whose matrix includes Windows runs a step in Git Bash when that step
// sets shell: bash itself, so the cover gate there is rewritten; without it,
// or with a bash step elsewhere in the job only, it is still left alone.
func TestFixCoverGateWindowsStepShell(t *testing.T) {
	const gate = "          [[ $(go tool cover -func=cover.out | tail -1 | awk '{print $3}') == \"100.0%\" ]] || exit 1\n"
	head := "on: push\npermissions:\n  contents: read\njobs:\n  test:\n    runs-on: ${{ matrix.os }}\n    strategy:\n      matrix:\n        os: [ubuntu-latest, windows-latest]\n    steps:\n      - uses: actions/checkout@v4\n"
	step := func(shell string) string {
		return "      - name: cover\n" + shell + "        run: |\n" + covTest + gate
	}
	const why = "matrix includes Windows"
	for _, c := range []struct {
		name, wf string
		refused  bool
	}{
		{"step shell bash", head + step("        shell: bash\n"), false},
		{"step shell bash -e", head + step("        shell: bash -e {0}\n"), false},
		{"no step shell", head + step(""), true},
		{"step shell sh", head + step("        shell: sh\n"), true},
		{"bash on another step only", head + "      - shell: bash\n        run: echo hi\n" + step(""), true},
		{"runs-on windows, step shell bash", strings.Replace(head, "${{ matrix.os }}", "windows-latest", 1) + step("        shell: bash\n"), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, out, got := fixCov593(t, c.wf)
			refused := strings.Contains(out, "not rewritten: ") && strings.Contains(out, "Windows")
			if refused != c.refused {
				t.Fatalf("refused = %v, want %v:\n%s", refused, c.refused, out)
			}
			if c.refused && got != c.wf {
				t.Errorf("a refused gate changed the file:\n%s", got)
			}
			if !c.refused && (got == c.wf || !strings.Contains(got, "covblocks")) {
				t.Errorf("the gate was not rewritten:\n%s\n%s", out, got)
			}
			if c.refused && c.name == "no step shell" && !strings.Contains(out, why) {
				t.Errorf("refusal does not name the matrix:\n%s", out)
			}
		})
	}
}
