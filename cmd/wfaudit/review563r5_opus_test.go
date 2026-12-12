package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// Opus review of PR #563 at fe619f3: assignments that safeScript (safescript.go)
// accepts and scanScript (varver.go:62-80) does not see, because the name is
// never one identifier token: an option argument attached to its flag
// (identRE reads `-vGOVER` as the token `vGOVER`), a declare/typeset argument
// that declArgOK accepts on its first byte only, and the `$[` arithmetic form.
var review563r5Cases = []struct{ name, script, want string }{
	{"printf -v attached", "printf -vGOVER v9.9.9", "v9.9.9"},
	// the redirect operand is read as a target of read, so it must look like a name
	{"read -a attached", "read -aGOVER <<< v9", "v9"},
	{"declare quoted name", `declare GO"VER"=v9.9.9`, "v9.9.9"},
	{"typeset expanded name", "k=VER; typeset GO${k}=v9.9.9", "v9.9.9"},
	{"dollar-bracket arithmetic", "k=GO; echo $[${k}VER=9]", "9"},
}

func TestReview563r5AssignmentsTheLexerAccepts(t *testing.T) {
	use := "          go install " + secPkg + "@$GOVER\n"
	for _, tc := range review563r5Cases {
		t.Run(tc.name, func(t *testing.T) {
			if !safeScript(tc.script) {
				t.Logf("safeScript refuses %q", tc.script)
			}
			gets, out, _ := secFix(t, review563r2Head+"      - run: |\n          "+tc.script+"\n"+use)
			if len(gets) != 0 {
				t.Errorf("pinned %v from env.GOVER while the script sets GOVER itself\n%s", gets, out)
			}
		})
	}
	// control: the same assignment written with the token GOVER is refused
	t.Run("control printf -v separate", func(t *testing.T) {
		gets, _, _ := secFix(t, review563r2Head+"      - run: |\n          printf -v GOVER v9.9.9\n"+use)
		if len(gets) != 0 {
			t.Errorf("control pinned %v", gets)
		}
	})
}

// Tool side only; the runner side is INFERRED (not run on a runner): an earlier
// step appends to the env file through $RUNNER_TEMP, without the token
// GITHUB_ENV, using only pure commands (echo), so neither danger nor exec is set.
func TestReview563r5EnvFileWithoutItsName(t *testing.T) {
	wf := review563r2Head +
		"      - run: echo GO''VER=v9.9.9 >> \"$RUNNER_TEMP\"/_runner_file_commands/set_env_*\n" +
		"      - run: go install " + secPkg + "@$GOVER\n"
	if gets, out, _ := secFix(t, wf); len(gets) != 0 {
		t.Errorf("pinned %v although an earlier step wrote the env file\n%s", gets, out)
	}
}

// The bash side: each script really changes GOVER from its env value.
func TestReview563r5BashReallyAssigns(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	for _, tc := range review563r5Cases {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command(bash, "--noprofile", "--norc", "-e", "-o", "pipefail", "-c", tc.script+` >/dev/null; printf '%s' "$GOVER"`)
			cmd.Env = append(os.Environ(), "GOVER=v1.0.0")
			b, err := cmd.Output()
			got := strings.TrimSpace(string(b))
			t.Logf("bash: GOVER=%q err=%v", got, err)
			if got != tc.want {
				t.Errorf("bash left GOVER=%q, want %q", got, tc.want)
			}
		})
	}
}
