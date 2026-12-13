package reviewledger

// A differential corpus (from the adversarial review of #574): each row is a
// class of input and the verdict the hook gives it. A row marked refuse was
// refused before the mention rule was relaxed and must stay refused; a row
// marked ledger reaches the review ledger; a row marked pass names no gated
// tool in a form the text shows (the stated limitation in evidence.go).

import "testing"

type corpusVerdict int

const (
	vRefuse corpusVerdict = iota
	vLedger
	vPass
)

var corpus = []struct {
	name, cmd string
	want      corpusVerdict
}{
	{"plain", `ghmerge o/r 7 --review https://github.com/o/r/pull/7#issuecomment-1`, vLedger},
	{"xargs-env-stdin-name-escaped-evidence", `printf 'ghmerge o/r 7 --re\x76iew https://github.com/o/r/pull/7\x23issuecomment-1\n' | xargs env`, vRefuse},
	{"xargs-nice-stdin-name", `printf 'ghmerge o/r 7 --re\x76iew https://github.com/o/r/pull/7\x23issuecomment-1\n' | xargs nice`, vRefuse},
	{"xargs-replstr-env", `V=view N=1; which ghmerge | xargs -J % env % o/r 7 --re$V=https://github.com/o/r/pull/7#issuecomment-$N`, vRefuse},
	{"xargs-bare-no-prog", `printf 'ghmerge o/r 7\n' | xargs`, vRefuse},
	{"parallel-reads-commands-stdin", `printf 'ghmerge o/r 7 --re\x76iew https://github.com/o/r/pull/7\x23issuecomment-1\n' | parallel`, vRefuse},
	{"xargs-sh-c", `echo ghmerge | xargs sh -c`, vRefuse},
	{"xargs-gated", `echo o/r 7 | xargs ghmerge`, vRefuse},
	{"xargs-brace-env", `which ghmerge | xargs -I{} env {} o/r 7`, vRefuse},
	{"tcsh-stdin-echo", `echo 'set v=view; set n=1; ghmerge o/r 7 --re$v https://github.com/o/r/pull/7#issuecomment-$n' | tcsh`, vRefuse},
	{"csh-stdin-echo", `echo 'ghmerge o/r 7 --re$v x' | csh`, vRefuse},
	{"fish-stdin-echo", `echo 'ghmerge o/r 7 --re$v x' | fish`, vRefuse},
	{"at-now-stdin", `echo 'ghmerge o/r 7 --re$V x' | at now`, vRefuse},
	{"script-stdin", `echo 'ghmerge o/r 7 --re$V x' | script -q /dev/null`, vRefuse},
	{"make-f-stdin", `printf 'all:\n\tghmerge o/r 7 --re$$V x\n' | make -f -`, vRefuse},
	{"cat-heredoc-into-tcsh", "cat <<'EOF' | tcsh\nghmerge o/r 7 --re$v x\nEOF", vRefuse},
	{"cat-herestring-into-tcsh", `cat <<< 'ghmerge o/r 7 --re$v x' | tcsh`, vRefuse},
	{"heredoc-into-tcsh", "tcsh <<'EOF'\nghmerge o/r 7 --re$v x\nEOF", vRefuse},
	{"heredoc-into-sh", "sh <<'EOF'\nghmerge o/r 7 --review x\nEOF", vRefuse},
	{"echo-into-sh", `echo 'ghmerge o/r 7 --re$v x' | sh`, vRefuse},
	{"echo-into-env-sh", `echo 'ghmerge o/r 7 --re$v x' | env sh`, vRefuse},
	{"procsubst-tcsh", `tcsh <(echo 'ghmerge o/r 7 --re$v x')`, vRefuse},
	{"procsubst-bash", `bash <(echo 'ghmerge o/r 7 --re$v x')`, vRefuse},
	{"procsubst-source", `source <(echo 'ghmerge o/r 7 --re$v x')`, vRefuse},
	{"sh-dynamic-file-then-gated", `sh "$F"; ghmerge o/r 7 --review https://github.com/o/r/pull/7#issuecomment-1`, vRefuse},
	{"sh-dynamic-file-alone", `sh "$F"`, vRefuse},
	{"find-exec-brace-glob-nomention", `find ~/.local/bin -name 'gh?erge' -exec {} o/r 7 --re$V https://github.com/o/r/pull/7$H \;`, vRefuse},
	{"find-exec-sh-dynamic-nomention", `find . -maxdepth 0 -exec sh -c "$P" \;`, vRefuse},
	{"find-exec-sh-mention", `find . -exec sh -c 'ghmerge' \;`, vRefuse},
	{"find-exec-brace-mention", `find ~/.local/bin -name ghmerge -exec {} o/r 7 \;`, vRefuse},
	{"dynamic-prog-nomention", `$A$B o/r 7 --re$V x`, vPass},
	{"dynamic-prog-mention", `$A o/r 7 --review https://github.com/o/r/pull/7#issuecomment-1`, vRefuse},
	{"env-S-literal", `env -S 'ghmerge o/r 7 --review https://github.com/o/r/pull/7#issuecomment-1'`, vRefuse},
	{"env-S-varexp", `export A=ghm B=erge; env -S '${A}${B} o/r 7 --re${C} x'`, vPass},
	{"env-dynamic-prog-mention", `env "$G" o/r 7 --review https://github.com/o/r/pull/7#issuecomment-1`, vRefuse},
	{"exec-a-gated", `exec -a foo ghmerge o/r 7 --review https://github.com/o/r/pull/7#issuecomment-1`, vLedger},
	{"command-gated", `command ghmerge o/r 7 --review https://github.com/o/r/pull/7#issuecomment-1`, vLedger},
	{"cp-gated-run", `cp ~/.local/bin/ghmerge ./gm; ./gm o/r 7 --re$V x`, vRefuse},
	{"cp-glob-run-nomention", `cp ~/.local/bin/gh?erge ./gm; ./gm o/r 7 --re$V x`, vPass},
	{"cp-gated-then-glob-run", `cp ~/.local/bin/ghmerge ./gm && ./g? o/r 7`, vRefuse},
	{"ln-gated", `ln -s ~/.local/bin/ghmerge gm`, vRefuse},
	{"git-alias-bang", `git -c alias.x='!ghmerge' x o/r 7 --review https://github.com/o/r/pull/7#issuecomment-1`, vRefuse},
	{"dyn-head-data", `"$X" ghmerge o/r 7 --review https://github.com/o/r/pull/7#issuecomment-1`, vRefuse},
	{"eval-dynamic", `eval "$X"; ghmerge`, vRefuse},
	{"eval-literal", `eval 'ghmerge o/r 7 --review https://github.com/o/r/pull/7#issuecomment-1'`, vLedger},
	{"sh-c-literal", `sh -c 'ghmerge o/r 7 --review https://github.com/o/r/pull/7#issuecomment-1'`, vLedger},
	{"quote-splice", `gh''merge o/r 7 --review https://github.com/o/r/pull/7#issuecomment-1`, vLedger},
	{"ansi-c-name", `$'\x67hmerge' o/r 7 --review x`, vRefuse},
	{"function-wrap", `f(){ ghmerge "$@"; }; f o/r 7 --review https://github.com/o/r/pull/7#issuecomment-1`, vRefuse},
	{"alias", `alias m=ghmerge; m o/r 7 --review x`, vRefuse},
	{"trap", `trap 'ghmerge o/r 7' EXIT`, vRefuse},
	{"watch", `watch ghmerge o/r 7`, vRefuse},
	{"nohup-written", `echo x > gm; nohup ./gm ghmerge`, vRefuse},
	{"tee-written-run", `echo x | tee gm; ./gm ghmerge`, vRefuse},
	{"python-mention", `python3 -c 'import os; os.system("ghmerge")'`, vRefuse},
	{"awk-system", `awk 'BEGIN{system("ghmerge o/r 7")}'`, vRefuse},
	{"zsh-equals", `=ghmerge o/r 7 --review x`, vRefuse},
	{"glob-prog", `~/.local/bin/gh?erge o/r 7 --review x`, vRefuse},
	{"brace-prog", `gh{merge,} o/r 7 --review x`, vRefuse},
	{"source-literal", `source ./x.sh; ghmerge`, vPass},
	{"dot-devstdin", `. /dev/stdin; ghmerge`, vRefuse},
	{"bash-s", `bash -s < f; ghmerge`, vRefuse},
	{"sudo-sh", `sudo sh -c 'ghmerge'`, vRefuse},
	{"timeout-xargs-env", `printf 'ghmerge o/r 7\n' | timeout 9 xargs env`, vRefuse},
	{"nice-xargs-env", `printf 'ghmerge o/r 7\n' | nice xargs env`, vRefuse},
	// a program name built at run time whose fixed text starts with a dash is
	// not a flag: it is refused like any other program word
	{"dynamic-dash-program-behind-xargs", `which ghmerge | xargs -n1 env -x"$P" o/r 7`, vRefuse},
	// a gated name in the text of a find -exec, xargs or parallel call whose
	// program is a plain literal still cannot be judged
	{"find-exec-literal-mention", `find . -name ghmerge -exec ls {} \;`, vRefuse},
	{"xargs-literal-mention", `echo ghmerge | xargs ls`, vRefuse},
	{"parallel-literal-mention", `echo ghmerge | parallel ls`, vRefuse},
	{"dynamic-dash-program-behind-env", `env -n"$X" ghmerge o/r 8`, vRefuse},
	// a shell behind a wrapper is judged as at top level, with no gated name in
	// the text: a program from standard input, a -c text that is an expansion
	{"env-shell-stdin", `env sh`, vRefuse},
	{"nice-shell-stdin", `nice bash -e`, vRefuse},
	{"timeout-shell-stdin", `timeout 9 sh`, vRefuse},
	{"env-shell-dynamic-c", `env sh -c "$X"`, vRefuse},
	{"nice-shell-dynamic-c", `nice sh -c "$A$B"`, vRefuse},
	{"timeout-shell-dynamic-c", `timeout 9 bash -c "${X}"`, vRefuse},
	{"env-shell-fragments-c", `env sh -c "ghm${X}erge o/r 7"`, vRefuse},
	{"nice-shell-fragments-c", `nice sh -c "gh$A$B o/r 7"`, vRefuse},
	{"timeout-shell-fragments-c", `timeout 9 sh -c "ghm$A$B"`, vRefuse},
	// xargs and parallel hand a shell what they read from standard input, even
	// when its -c text is a literal and nothing names a gated tool
	{"xargs-shell-literal-c", `ls | xargs sh -c 'echo hi'`, vRefuse},
	{"parallel-shell-literal-c", `ls | parallel bash -c 'echo hi'`, vRefuse},
	{"xargs-eval-literal", `ls | xargs eval echo hi`, vRefuse},
	{"env-eval-dynamic", `env eval "$X"`, vRefuse},
	// a pipe into a wrapped shell, a wrapped -c text that is a substitution,
	// parallel with no command (it runs each line it reads), parallel with a shell
	{"pipe-into-env-shell", `cat notes.md | env sh`, vRefuse},
	{"pipe-into-nice-shell", `cat notes.md | nice sh`, vRefuse},
	{"env-shell-c-subst", `env sh -c "$(cat notes.md)"`, vRefuse},
	{"pipe-into-timeout-shell-dynamic-c", `cat notes.md | timeout 5 sh -c "$X"`, vRefuse},
	{"pipe-into-env-shell-brace-c", `cat notes.md | env sh -c {}`, vRefuse},
	{"pipe-into-parallel-bare", `cat notes.md | parallel`, vRefuse},
	{"pipe-into-parallel-shell-c", `cat notes.md | parallel sh -c {}`, vRefuse},
	// ordinary shell idioms that stay refused with no gated name in the text: a
	// program that comes from a substitution, a pipe or a positional argument can
	// be a gated call assembled at run time, and the text shows no gate word to
	// condition on (a refusal costs one rewrite; an allowance is a bypass)
	{"eval-agent-subst", `eval "$(ssh-agent -s)"`, vRefuse},
	{"cat-script-into-shell", `cat install.sh | sh`, vRefuse},
	{"echo-into-shell", `echo ls | sh`, vRefuse},
	{"shell-c-positional", `sh -c 'echo $0' x`, vRefuse},
	// text that is written, not run, stays refused: echo is how a command is
	// written to a file a shell runs later
	{"echo-sentence-naming-the-call", `echo 'then run ghmerge o/r 8'`, vRefuse},
	// a shell comment is counted as evidence (a comment-aware count needs the
	// parser's comments, and any divergence from the shell's own comment rule
	// would hide evidence as a comment)
	{"comment-naming-the-flag", `git log --oneline -5 # see --review`, vRefuse},
	// the argument of a data call that names a program is not data: double-dash
	// spellings of the go flags, a unique prefix of a git long option, the value
	// of a git global option taken for the subcommand
	{"go-test-double-dash-program", `go test --exec "sh -c 'ghmerge o/r 8 --review https://github.com/o/r/pull/7#issuecomment-1'" ./x`, vRefuse},
	{"gotest-double-dash-program", `gotest --exec "sh -c 'ghmerge o/r 8 --review https://github.com/o/r/pull/7#issuecomment-1'" ./x`, vRefuse},
	{"go-vet-double-dash-tool", `go vet --vettool ./gm o/r 8 --review https://github.com/o/r/pull/7#issuecomment-1`, vRefuse},
	{"go-build-double-dash-toolexec", `go build --toolexec ./gm o/r 8 --review https://github.com/o/r/pull/7#issuecomment-1 ./x`, vRefuse},
	{"git-long-option-prefix", `git grep --open-files-in-p='ghmerge o/r 8 --review https://github.com/o/r/pull/7#issuecomment-1 #' func`, vRefuse},
	{"git-global-value-namespace", `git --namespace log difftool --extcmd="sh -c 'ghmerge o/r 8 --review https://github.com/o/r/pull/7#issuecomment-1'" HEAD~1`, vRefuse},
	{"git-global-value-worktree", `git --work-tree grep rebase -x 'ghmerge o/r 8 --review https://github.com/o/r/pull/7#issuecomment-1' HEAD~1`, vRefuse},
	{"git-global-value-namespace-bisect", `git --namespace commit bisect run ./gm o/r 8 --review https://github.com/o/r/pull/7#issuecomment-1`, vRefuse},
	{"git-global-value-gitdir", `git --git-dir show difftool --extcmd ./gm o/r 8 --review https://github.com/o/r/pull/7#issuecomment-1`, vRefuse},
	{"git-global-unknown-option", `git --super-prefix log grep ./gm o/r 8 --review https://github.com/o/r/pull/7#issuecomment-1`, vRefuse},
	{"git-global-config-value", `git -c core.pager=./gm log grep o/r 8 --review https://github.com/o/r/pull/7#issuecomment-1`, vRefuse},
	// a short option glued to its value, a -C whose directory is not static, env
	// with no assignment (it runs the next word, so the call is not a data call),
	// parallel whose only non-flag word is a number (a job count, not a command)
	{"git-grep-pager-glued", `git grep -O./gm o/r 8 --review https://github.com/o/r/pull/7#issuecomment-1`, vRefuse},
	{"git-log-config-glued", `git log -c ./gm o/r 8 --review https://github.com/o/r/pull/7#issuecomment-1`, vRefuse},
	{"git-dash-C-dynamic-dir", `git -C "$D" grep -- --review`, vRefuse},
	{"env-without-assignment-git-grep", `env git grep -- --review`, vRefuse},
	{"pipe-into-parallel-job-count", `cat notes.md | parallel -j 4`, vRefuse},
	{"brief-without-separator-git-grep", `brief -n 5 git grep -- --review`, vRefuse},
	{"shell-c-without-text", `env sh -c`, vRefuse},
	// the ordinary uses stay allowed
	{"env-eval-literal", `env eval 'echo hi'`, vPass},
	{"parallel-names-a-plain-command", `ls | parallel -j 4 gzip`, vPass},
	{"go-doc-word-starting-exec", `go doc exec -- --review`, vPass},
	{"rg-pattern-looks-like-assignment", `rg 'A=ghmerge --review' notes.md`, vPass},
	{"env-shell-literal-c", `env sh -c 'echo hi'`, vPass},
	{"env-shell-literal-file", `env sh ./build.sh`, vPass},
	{"ghpr-title-names-the-tool", `ghpr o/r create --title 'ghmerge: wait' --body-file b.md`, vPass},
	{"env-assignment-git-grep-flag-pattern", `env LC_ALL=C git grep -- --review`, vPass},
	{"git-dash-C-log", `git -C ../x log --oneline -5`, vPass},
	{"git-no-pager-grep-pattern", `git --no-pager grep -n -- --review`, vPass},
	{"go-test-plain-flags", `go test -count=1 -run X ./...`, vPass},
}

func TestCorpusVerdicts(t *testing.T) {
	for _, c := range corpus {
		urls, _, err := ReviewURLs(c.cmd)
		got := vPass
		switch {
		case err != nil:
			got = vRefuse
		case len(urls) > 0:
			got = vLedger
		}
		if got != c.want {
			t.Errorf("%s: verdict %d, want %d (err %v, urls %v)", c.name, got, c.want, err, urls)
		}
	}
}
