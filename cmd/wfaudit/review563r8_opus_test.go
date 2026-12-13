package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// Round 8 Opus review of #563 (head 7bc3dd0). Not pushed.

// A same-step assignment to a prompt variable is only "impure", and an impure
// command in the pin's own step is allowed (changes: js.exec < si). Under
// xtrace bash expands PS4 in the current shell before each traced command, so
// an arithmetic expansion in it can assign a name built from two fragments.
const r8Script = "a=GO; b=VER\nPS4='+$(( ${a}${b}=7 )) '\nset -x\necho x\ngo install example.com/x/cmd/tool@$GOVER\n"

func TestReview563r8PS4ClassifiedSafe(t *testing.T) {
	names, danger := scanScript(r8Script)
	t.Logf("safeScript=%v runsProgram=%v danger=%v mentionsGOVER=%v", safeScript(r8Script), runsProgram(r8Script), danger, names["GOVER"])
	if danger || names["GOVER"] {
		t.Skip("scan sees the write: no finding")
	}
}

func TestReview563r8PS4PinKept(t *testing.T) {
	run := strings.ReplaceAll(strings.TrimSuffix(r8Script, "\n"), "\n", "\n          ")
	wf := "on: push\nenv:\n  GOVER: v1.0.0\njobs:\n  a:\n    runs-on: ubuntu-latest\n    steps:\n      - uses: actions/checkout@v7\n      - run: |\n          " + run + "\n"
	for _, p := range r4Pins(t, wf) {
		if p.refuse == "" {
			t.Errorf("pinned %s@%s although the same step assigns GOVER through PS4 under set -x", p.pkg, p.ver)
		}
	}
}

func TestReview563r8PS4BashAssigns(t *testing.T) {
	if _, err := os.Stat("/bin/bash"); err != nil {
		t.Skip("no /bin/bash")
	}
	s := strings.Replace(r8Script, "go install example.com/x/cmd/tool@$GOVER", "printf 'GOVER=%s\\n' \"$GOVER\" >&3", 1)
	cmd := exec.Command("/bin/bash", "-c", s)
	cmd.Env = append(os.Environ(), "GOVER=v1.0.0")
	r, w, _ := os.Pipe()
	cmd.ExtraFiles = []*os.File{w}
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	w.Close()
	buf := make([]byte, 64)
	n, _ := r.Read(buf)
	t.Logf("bash reports %q", buf[:n])
	// The premise of the refusal: bash really does assign GOVER here, so the
	// pin's own step must not be trusted when it writes PS4.
	if strings.TrimSpace(string(buf[:n])) == "GOVER=v1.0.0" {
		t.Errorf("bash left GOVER alone: the PS4 hazard is gone, drop the refusal: %q", buf[:n])
	}
}

// Writing a name bash expands as code is danger; reading it is not.
func TestR9StartupAndPromptWritesAreDanger(t *testing.T) {
	for _, n := range []string{"PS0", "PS1", "PS2", "PS3", "PS4", "IFS", "PATH", "BASH_ENV", "BASH_FUNC_x%%"} {
		if _, danger := scanScript(n + "=x\necho hi\n"); !danger {
			t.Errorf("an assignment to %s is not danger", n)
		}
	}
	if _, danger := scanScript("echo \"$PS4\" ${PATH}\n"); danger {
		t.Error("a plain read of PS4 or PATH is danger")
	}
}
