package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func rvStubs(t *testing.T) string {
	d := t.TempDir()
	os.WriteFile(filepath.Join(d, "go"), []byte("#!/bin/sh\nif [ \"$1\" = test ]; then : > cover.out; exit 0; fi\nprintf 'x.go:1:\\tf\\t%s\\ntotal:\\t(statements)\\t%s\\n' \"$PCT\" \"$PCT\"\n"), 0o755)
	os.WriteFile(filepath.Join(d, "covblocks"), []byte("#!/bin/sh\n[ \"$PCT\" = 100.0% ]\n"), 0o755)
	os.MkdirAll(filepath.Join(d, "w", "scripts"), 0o755)
	os.WriteFile(filepath.Join(d, "w", "scripts", "check.sh"), []byte("#!/bin/sh\n[ -z \"$CHECKFAIL\" ]\n"), 0o755)
	return d
}

func rvRun(t *testing.T, d, script, pct, checkfail string) int {
	cmd := exec.Command("bash", "--noprofile", "--norc", "-e", "-c", script)
	cmd.Dir = filepath.Join(d, "w")
	cmd.Env = append(os.Environ(), "PATH="+d+":"+os.Getenv("PATH"), "PCT="+pct, "CHECKFAIL="+checkfail)
	out, err := cmd.CombinedOutput()
	_ = out
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode()
		}
		return -1
	}
	return 0
}

func TestRewriteKeepsExitStatus609b(t *testing.T) {
	d := rvStubs(t)
	cases := map[string]string{
		"exit in pipeline":   rvSet + "[ \"$t\" = \"100.0%\" ] || exit 1 | tr -d x",
		"test piped to true": rvSet + "[ \"$t\" = \"100.0%\" ] | true",
		"exit in echo subst": rvSet + "echo \"$([ \"$t\" = \"100.0%\" ] || exit 1)\"",
		"override":           rvSet + "[ -n \"$SKIP\" ] || t=100.0%\n[ \"$t\" = \"100.0%\" ] || exit 1",
		"check in ${0:+}":    "t=\"$(go tool cover -func=cover.out | tail -1 | awk '{print $3}')${0:+$(./scripts/check.sh >/dev/null)}\"\n[ \"$t\" = \"100.0%\" ] || exit 1",
		"awk shadow":         "awk() { ./scripts/check.sh || exit 1; command awk \"$@\"; }\n" + rvSet + "[ \"$t\" = \"100.0%\" ] || exit 1",
		"builtin cd":         "builtin cd scripts\n" + strings.TrimSuffix(rvGate, "\n"),
		"for do":             rvSet + "for x in 1; do\n[ \"$t\" = \"100.0%\" ] || exit 1\ndone",
		"fi fi":              rvSet + "if [ -n x ]; then\nif [ \"$t\" != \"100.0%\" ]; then\nexit 1\nfi; fi",
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			wf := covWorkflow(covStep(indent593(body)))
			_, out, got := fixCov593(t, wf)
			if got == wf {
				t.Logf("not rewritten: %s", out)
				return
			}
			// the rewritten step's run text
			i := strings.Index(got, "run: |\n")
			after := got[i+len("run: |\n"):]
			var lines []string
			for _, l := range strings.Split(after, "\n") {
				l = strings.TrimPrefix(l, "          ")
				if k := strings.Index(l, "env \"$(go -C"); k >= 0 {
					l = l[:k] + "covblocks" + l[strings.Index(l, " --max"):]
				}
				lines = append(lines, l)
			}
			newS := strings.Join(lines, "\n")
			origS := "go test -coverprofile=cover.out ./...\n" + body
			for _, pct := range []string{"99.9%", "100.0%"} {
				for _, cf := range []string{"", "1"} {
					o, n := rvRun(t, d, origS, pct, cf), rvRun(t, d, newS, pct, cf)
					if (o == 0) != (n == 0) {
						t.Errorf("DIFFERS pct=%s checkfail=%q orig=%d new=%d", pct, cf, o, n)
					}
				}
			}
			t.Logf("rewritten:\n%s", newS)
		})
	}
}
