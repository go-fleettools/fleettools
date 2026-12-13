package main

// Round 5 security witnesses for PR #563 at fe619f3. LOCAL ONLY: not pushed.
// Each test states what the fail-closed rule must answer; on fe619f3 each FAILS.
// The fragments are inert (no real program, no network): `anyprogram` and
// `./x` stand for whatever a hostile author would put there.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// R5-1: a command word the lexer never looks at.
func TestR5SecCommandWordSkipped(t *testing.T) {
	for name, s := range map[string]string{
		// bash grammar: FOR WORD newline_list DO compound_list DONE (no `in`,
		// no separator): analyze stays in its for-list until the next operator.
		"for-without-in": "set -- 1; for x do anyprogram a b; done",
		// `[[` after an assignment word is not the reserved word: bash runs
		// what follows `||`; analyze skips everything up to `]]`.
		"dbl-bracket-after-assignment": "A=1 [[ a || anyprogram a b ]]",
	} {
		t.Run(name, func(t *testing.T) {
			if safeScript(s) {
				t.Errorf("safeScript accepted %q", s)
			}
			if !runsProgram(s) {
				t.Errorf("runsProgram is false for %q", s)
			}
		})
	}
}

// R5-2: GOVER is set by bash, the scan neither mentions it nor reports danger.
func TestR5SecNameSetBehindTheScan(t *testing.T) {
	for name, s := range map[string]string{
		// declArgOK reads the first byte only (export goes through targetNameRE)
		"declare-quoted-name":    `declare GO''VER=v9.9.9`,
		"declare-expanded-name":  `e=; declare GO${e}VER=v9.9.9`,
		"typeset-expanded-name":  `e=; typeset GO${e}VER=v9.9.9`,
		"declare-subscript":      `k=GO; e="${k}VER=9"; declare a[e]=1`,
		"declare-integer":        `declare -i n; k=GO; n="${k}VER=9"`,
		"printf-attached-v":      `printf -vGOVER v9.9.9`,
		"printf-flag-expanded":   `e=; k=GO; printf -${e}v "${k}VER" v9.9.9`,
		"read-attached-a":        `read -aGOVER <<< v9.9.9`,
		"old-arithmetic-bracket": `k=GO; e="${k}VER=9"; echo $[e]`,
		"test-flag-expanded":     `o=-v; k=GO; test $o "a[${k}VER=9]"`,
	} {
		t.Run(name, func(t *testing.T) {
			if !scriptSets(s, "GOVER") {
				t.Errorf("scriptSets(GOVER) is false for %q", s)
			}
		})
	}
}

// R5-3: an expansion that runs code: ${x@P} expands the value as a prompt
// string (command substitution included); braceBodyRE lets `@` + anything by.
func TestR5SecPromptTransformation(t *testing.T) {
	s := `x='\u'; echo "${x@P}"`
	if safeScript(s) {
		t.Errorf("safeScript accepted %q", s)
	}
}

// R5-4: "pure" is decided by the command (or subcommand) name alone. These
// either write the runner's env file without naming it, or start a program.
func TestR5SecPureIsNotPure(t *testing.T) {
	for name, s := range map[string]string{
		"env-file-by-glob":     `k=GO; for f in "$RUNNER_TEMP"/_runner_file_commands/set_env_*; do echo "${k}VER=v9.9.9" >> "$f"; done`,
		"env-file-by-glob-cp":  `cp payload.txt "$RUNNER_TEMP"/_runner_file_commands/set_env_*`,
		"sort-program-flag":    `sort --compress-program=./x -S 1k f`,
		"tar-program-flag":     `tar -xf a.tar --to-command=./x`,
		"go-install-toolexec":  `go install -toolexec ./x ./...`,
		"go-install-env-cc":    `CC=./x go install ./...`,
		"go-install-env-flags": `GOFLAGS=-toolexec=./x go install ./...`,
		"git-diff-env":         `GIT_EXTERNAL_DIFF=./x git diff`,
		"path-then-external":   `PATH=$PWD:$PATH; ls`,
	} {
		t.Run(name, func(t *testing.T) {
			if !runsProgram(s) && !scriptSets(s, "GOVER") {
				t.Errorf("neither runsProgram nor scriptSets(GOVER) for %q", s)
			}
		})
	}
}

// R5-5: one anchored step, many aliases: every alias is scanned again, so the
// cost is (aliases x script bytes) while the file grows by 5 bytes per alias.
func r5AliasWorkflow(t *testing.T, scriptLines, aliases int) string {
	t.Helper()
	var b strings.Builder
	b.WriteString("on: push\njobs:\n  j:\n    runs-on: ubuntu-latest\n    env:\n      V: v1.0.0\n    steps:\n")
	b.WriteString("      - uses: actions/checkout@v4\n      - &s\n        run: |\n")
	for i := 0; i < scriptLines; i++ {
		b.WriteString("          echo aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n")
	}
	b.WriteString("          go install example.com/p/cmd/a@$V\n")
	for i := 0; i < aliases; i++ {
		b.WriteString("      - *s\n")
	}
	f := filepath.Join(t.TempDir(), "w.yml")
	if err := os.WriteFile(f, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestR5SecAliasedStepCostIsNotQuadratic(t *testing.T) {
	// Work is counted (scanSteps), not timed. The file doubles in both
	// dimensions, so linear work is 4x per doubling of n.
	cost := func(lines, aliases int) (int64, int64) {
		f := r5AliasWorkflow(t, lines, aliases)
		st, _ := os.Stat(f)
		before := scanSteps.Load()
		if _, _, err := findPins([]string{f}); err != nil {
			t.Fatal(err)
		}
		return scanSteps.Load() - before, st.Size()
	}
	w1, _ := cost(100, 100)
	w4, size := cost(400, 400)
	t.Logf("work at 100: %d, at 400: %d (file %dB)", w1, w4, size)
	if w1 == 0 {
		t.Fatal("scanSteps counted nothing: the test measures no work")
	}
	if float64(w4) > 4.5*float64(w1) {
		t.Errorf("4x the file costs %.1fx the work (linear is 4x, lines x aliases is 16x)", float64(w4)/float64(w1))
	}
}
