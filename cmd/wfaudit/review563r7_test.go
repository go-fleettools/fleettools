package main

import (
	"strings"
	"testing"
)

// Opus review of PR #563 at 2e8802859c4a6d7488484a4b79958591e18e97b7.
// A YAML env: entry can make a command the scanner calls "pure" (git diff,
// go install ./cmd/x, go env) run a program, and that program can append
// V=... to $GITHUB_ENV before the pinned step. safescript.go:518-529 treats
// the same names as impure when a script assigns them; envStartup
// (varver.go:127-153) does not list them for env: maps.
func TestR7EnvMapMakesAPureCommandRunAProgram(t *testing.T) {
	use := "      - run: go install " + secPkg + "@$V\n"
	jobEnv := func(extra string) string {
		return strings.Replace(secHead, "  V: v1.0.0\n", "  V: v1.0.0\n  "+extra+"\n", 1)
	}
	cases := []struct{ name, wf string }{
		{"GIT_EXTERNAL_DIFF + git diff", jobEnv("GIT_EXTERNAL_DIFF: ./x.sh") +
			"      - run: git diff\n" + use},
		{"GOFLAGS toolexec + go install ./cmd/x", jobEnv("GOFLAGS: -toolexec=./x.sh") +
			"      - run: go install ./cmd/x\n" + use},
		{"GOENV + go install ./cmd/x", jobEnv("GOENV: ci/go.env") +
			"      - run: go install ./cmd/x\n" + use},
		{"XDG_CONFIG_HOME + git diff", jobEnv("XDG_CONFIG_HOME: ci/cfg") +
			"      - run: git diff\n" + use},
		{"GIT_CONFIG_GLOBAL + git diff", jobEnv("GIT_CONFIG_GLOBAL: ci/gitconfig") +
			"      - run: git diff\n" + use},
		{"step env GIT_EXTERNAL_DIFF", secHead +
			"      - run: git diff\n        env:\n          GIT_EXTERNAL_DIFF: ./x.sh\n" + use},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gets, out, _ := secFix(t, tc.wf)
			if len(gets) != 0 {
				t.Errorf("pinned %v although an earlier step may run a program that writes $GITHUB_ENV\n%s", gets, out)
			}
		})
	}
}

// okPath (safescript.go:423-429) judges the spelling of a path, not where it
// leads: a checked-out symlink gocfg -> /home/runner/.config/go makes a
// "pure" redirect write the user go env file, and go install then runs it.
func TestR7SymlinkedPathReachesGoEnv(t *testing.T) {
	wf := secHead +
		"      - run: printf 'GOFLAGS=-toolexec=./x.sh\\n' > gocfg/env\n" +
		"      - run: go install ./cmd/x\n" +
		"      - run: go install " + secPkg + "@$V\n"
	gets, out, _ := secFix(t, wf)
	if len(gets) != 0 {
		t.Errorf("pinned %v although a write through a committed symlink can configure go\n%s", gets, out)
	}
}

// Control: the same steps WITHOUT the env entry are still pinned, so the
// subtests above fail for the env entry and not for an unrelated refusal.
func TestR7ControlPureStepsStillPin(t *testing.T) {
	use := "      - run: go install " + secPkg + "@$V\n"
	for _, s := range []string{"      - run: git diff\n", "      - run: go install ./cmd/x\n"} {
		gets, out, _ := secFix(t, secHead+s+use)
		if len(gets) == 0 {
			t.Errorf("control %q not pinned\n%s", s, out)
		}
	}
}
