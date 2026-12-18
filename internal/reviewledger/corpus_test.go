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
	// `{}` is no brace expansion: sh -c '{}' is a syntax error, and under find or
	// xargs a shell is refused by its own clause
	{"pipe-into-env-shell-brace-c", `cat notes.md | env sh -c {}`, vPass},
	{"find-exec-shell-braces", `find . -exec sh -c {} \;`, vRefuse},
	{"xargs-replace-shell-braces", `cat notes.md | xargs -I{} sh -c {}`, vRefuse},
	{"brace-expansion-with-empty-braces", `echo {},a}`, vPass},
	{"brace-expansion-comma-program", `cat notes.md | env sh -c {},a}`, vRefuse},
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
	{"git-log-config-glued", `git log -c./gm o/r 8 --review https://github.com/o/r/pull/7#issuecomment-1`, vRefuse},
	// round 5: a bundled short option, environment in front of a data call,
	// writers, an unlisted wrapper, a written file run by make / go run
	{"git-grep-bundled-pager", `git grep -iO./gm o/r 8 --review https://github.com/o/r/pull/7#issuecomment-1`, vRefuse},
	{"git-grep-bundled-pager-after-flags", `git grep -inO./gm o/r 8 --review https://github.com/o/r/pull/7#issuecomment-1`, vRefuse},
	{"assign-before-git-grep", `GIT_PAGER=./gm git grep ghmerge o/r 8 --review https://github.com/o/r/pull/7#issuecomment-1`, vRefuse},
	{"env-assign-before-git-log", `env GIT_EXTERNAL_DIFF=./gm git log --grep ghmerge o/r 8 --review https://github.com/o/r/pull/7#issuecomment-1`, vRefuse},
	{"export-before-git-grep", `export GIT_PAGER=./gm; git grep ghmerge o/r 8 --review https://github.com/o/r/pull/7#issuecomment-1`, vRefuse},
	{"assign-alone-before-go-test", `GOFLAGS=-exec=./gm; go test ./x ghmerge o/r 8 --review https://github.com/o/r/pull/7#issuecomment-1`, vRefuse},
	{"go-test-args-evidence", `go test ./x -args ghmerge --review`, vRefuse},
	{"gotest-args-evidence", `gotest -args ghmerge --review`, vRefuse},
	{"go-env-w-flags", `go env -w GOFLAGS=-exec=./gm --review`, vRefuse},
	{"go-env-u", `go env -u GOFLAGS --review`, vRefuse},
	{"git-log-output-then-sh", `git log -1 --output=gm --grep ghmerge; sh gm`, vRefuse},
	{"sort-o-then-sh", `sort -o gm notes.md; sh gm ghmerge`, vRefuse},
	{"unlisted-wrapper-glob", `flock lock ~/.local/bin/gh?erge o/r 8 --review https://github.com/o/r/pull/7#issuecomment-1`, vRefuse},
	{"unlisted-wrapper-dynamic", `arch $P o/r 8 --review https://github.com/o/r/pull/7#issuecomment-1`, vRefuse},
	{"unlisted-wrapper-glob-with-mention", `echo ghmerge; flock lock ~/.local/bin/gh?erge`, vRefuse},
	{"unlisted-wrapper-dynamic-bare", `echo ghmerge; arch $P`, vRefuse},
	{"unlisted-wrapper-dynamic-after-flag", `echo ghmerge; chroot -u $U $P`, vRefuse},
	{"make-f-written", "printf 'x:\\n\\tghmerge\\n' > m.mk; make -f m.mk", vRefuse},
	{"go-run-written", "cat > r.go <<'EOF'\npackage main\nEOF\ngo run r.go ghmerge", vRefuse},
	{"env-sh-c-stdin-shell", `env sh -c 'sh < notes.md'`, vRefuse},
	{"nice-sh-c-pipe-shell", `nice sh -c 'cat notes.md | sh'`, vRefuse},
	{"timeout-sh-c-eval-subst", `timeout 5 sh -c 'eval "$(cat notes.md)"'`, vRefuse},
	{"env-bash-c-bash-c-subst", `env bash -c 'bash -c "$(cat notes.md)"'`, vRefuse},
	{"pipe-into-env-two-shells", `cat notes.md | env -C bash sh`, vRefuse},
	{"nice-sh-c-plain-gated-call", `nice sh -c 'ghmerge o/r 8 --review https://github.com/o/r/pull/7#issuecomment-1'`, vRefuse},
	{"parallel-S-no-command", `parallel -S host`, vRefuse},
	{"parallel-a-no-command", `parallel -a notes.md`, vRefuse},
	{"parallel-colons-no-command", `parallel :::: notes.md`, vRefuse},
	{"parallel-joblog-no-command", `parallel --joblog j.log`, vRefuse},
	{"parallel-jobs-percent-no-command", `parallel -j 50%`, vRefuse},
	{"parallel-tmpdir-no-command", `parallel --tmpdir /x`, vRefuse},
	{"parallel-results-no-command", `parallel --results out`, vRefuse},
	{"parallel-sshdelay-no-command", `parallel --sshdelay 1`, vRefuse},
	{"parallel-empty-command-word", `parallel ''`, vRefuse},
	{"git-config-before-subcommand", `git -c core.pager=cat log --grep ghmerge`, vRefuse},
	{"cp-copy-of-the-tool", `cp ~/.local/bin/ghmerge ~/.local/bin/ghmerge.bak`, vRefuse},
	{"git-dash-C-dynamic-dir", `git -C "$D" grep -- --review`, vRefuse},
	{"env-without-assignment-git-grep", `env git grep -- --review`, vRefuse},
	{"pipe-into-parallel-job-count", `cat notes.md | parallel -j 4`, vRefuse},
	{"brief-without-separator-git-grep", `brief -n 5 git grep -- --review`, vRefuse},
	{"shell-c-without-text", `env sh -c`, vRefuse},
	// round 6: git grep -G is a flag, -e takes `--` as its value
	{"git-grep-GnO-pager", `git grep -GnO'ghmerge o/r 8 --review https://github.com/o/r/pull/7#issuecomment-1 #' func`, vRefuse},
	{"git-dash-C-grep-GO-pager", `git -C d grep -GO'ghmerge o/r 8 --review https://github.com/o/r/pull/7#issuecomment-1 #' func`, vRefuse},
	{"git-grep-e-dashdash-O-pager", `git grep -e -- -O'ghmerge o/r 8 --review https://github.com/o/r/pull/7#issuecomment-1 #' func`, vRefuse},
	{"git-grep-ie-dashdash-O-pager", `git grep -ie -- -O'ghmerge o/r 8 --review https://github.com/o/r/pull/7#issuecomment-1 #'`, vRefuse},
	{"git-grep-and-e-dashdash-O-pager", `git grep -e a --and -e -- -O'ghmerge o/r 8 --review https://github.com/o/r/pull/7#issuecomment-1 #'`, vRefuse},
	{"git-grep-e-dashdash-open-files-pager", `git grep -e -- --open-files-in-pager='ghmerge o/r 8 --review https://github.com/o/r/pull/7#issuecomment-1 #' func`, vRefuse},
	{"parallel-arg-file-sep-renamed", `parallel --arg-file-sep ,,,, ,,,, notes.md`, vRefuse},
	{"parallel-arg-file-sep-equals-renamed", `parallel --arg-file-sep=@@ @@ notes.md`, vRefuse},
	{"parallel-arg-sep-equals-renamed", `parallel --arg-sep=@ @ x y`, vRefuse},
	{"parallel-arg-sep-renamed", `parallel --arg-sep ,, ,, x`, vRefuse},
	{"parallel-command-env", `cat notes.md | parallel env`, vRefuse},
	{"parallel-command-nohup", `cat notes.md | parallel nohup`, vRefuse},
	{"parallel-command-time", `cat notes.md | parallel time`, vRefuse},
	{"parallel-command-exec", `cat notes.md | parallel exec`, vRefuse},
	{"parallel-command-command", `cat notes.md | parallel command`, vRefuse},
	{"parallel-q-nice", `cat notes.md | parallel -q nice`, vRefuse},
	{"parallel-pipe-python3", `cat notes.md | parallel --pipe python3`, vRefuse},
	{"parallel-pipe-perl", `cat notes.md | parallel --pipe perl`, vRefuse},
	{"parallel-pipe-ruby", `cat notes.md | parallel --pipe ruby`, vRefuse},
	{"parallel-pipe-sh", `cat notes.md | parallel --pipe sh`, vRefuse},
	{"parallel-pipe-make-f-stdin", `cat notes.md | parallel --pipe make -f -`, vRefuse},
	{"xargs-env", `cat notes.md | xargs env`, vRefuse},
	{"xargs-command", `cat notes.md | xargs command`, vRefuse},
	{"xargs-timeout", `cat notes.md | xargs -n4 timeout 60`, vRefuse},
	{"xargs-sudo", `cat notes.md | xargs sudo`, vRefuse},
	{"xargs-nohup", `cat notes.md | xargs nohup`, vRefuse},
	{"xargs-arch", `cat notes.md | xargs arch -arm64`, vRefuse},
	{"xargs-env-i", `cat notes.md | xargs env -i`, vRefuse},
	{"xargs-parallel", `cat notes.md | xargs parallel`, vRefuse},
	{"xargs-I-self", `cat notes.md | xargs -I{} {}`, vRefuse},
	{"find-exec-env", `find notes -type f -exec env {} ;`, vRefuse},
	// the ordinary uses stay allowed
	{"export-path-then-git-grep-flag", `export PATH=$HOME/.local/bin:$PATH && git grep -e --review`, vPass},
	{"path-planted-dir-git-grep-flag", `export PATH=/Users/x/evil:$PATH && git grep -e --review`, vRefuse},
	{"path-computed-git-grep-flag", `PATH=$(pwd)/bin:$PATH git grep -e --review`, vRefuse},
	{"pager-appended-git-grep-flag", `PAGER+=cat git grep -e --review`, vRefuse},
	{"pager-empty-git-grep-flag", `PAGER= git grep -e --review`, vRefuse},
	{"path-appended-git-grep-flag", `PATH+=:/Users/x/evil git grep -e --review`, vRefuse},
	{"path-expansion-git-grep-flag", `PATH=${PATH:-x}:$PATH git grep -e --review`, vRefuse},
	{"pager-less-git-grep-flag", `PAGER=less git grep -e --review`, vRefuse},
	{"go-test-args-gated", `go test ./cmd/ghmerge -args ghmerge o/r 8 --review`, vRefuse},
	{"sed-inplace-glob-ghmerge", `sed -i 1d cmd/ghmerge/*`, vRefuse},
	{"sed-exec-glob-ghmerge", `sed -n 1e cmd/ghmerge/*`, vRefuse},
	{"pager-cat-git-grep-flag", `PAGER=cat git grep -e --review`, vPass},
	{"go-test-args-plain", `go test ./cmd/ghmerge -args -v`, vPass},
	{"sed-glob-of-ghmerge-sources", `sed -n 1,5p cmd/ghmerge/*.go`, vPass},
	{"du-glob-of-ghmerge", `du -sh cmd/ghmerge/*`, vPass},
	{"shasum-of-ghmerge", `shasum -a 256 ~/.local/bin/ghmerge`, vPass},
	{"parallel-citation", `parallel --citation`, vPass},
	{"parallel-lb-gzip", `parallel --lb gzip ::: a`, vPass},
	{"parallel-n1-echo", `parallel -n 1 echo ::: a`, vPass},
	{"parallel-compress-gzip", `parallel --compress gzip ::: a`, vPass},
	{"parallel-colons-quoted-command", `parallel ::: 'gzip'`, vPass},
	{"xargs-gofmt", `git ls-files '*.go' | xargs gofmt -l`, vPass},
	{"git-grep-G-pattern", `git grep -G 'ghmerge.*wait'`, vPass},
	{"git-grep-n-e-dashdash-pathspec", `git grep -n -e ghmerge -- cmd`, vPass},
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
	{"git-grep-count-gate-word", `git grep -c ghmerge`, vPass},
	{"git-grep-count-bundled", `git grep -ic ghmerge`, vPass},
	{"git-log-combined-grep", `git log -c --grep ghmerge`, vPass},
	{"git-log-pickaxe-glued", `git log -Sghmerge`, vPass},
	{"parallel-version", `parallel --version`, vPass},
	{"parallel-help", `parallel --help`, vPass},
	{"parallel-sshlogin-command", `ls | parallel -S host gzip`, vPass},
	{"assignment-alone-then-plain-gated-call", `X=1; ghmerge o/r 8 --review https://github.com/o/r/pull/7#issuecomment-1`, vLedger},
	{"nice-shell-c-plain-text", `nice sh -c 'echo hi'`, vPass},
	// round 7: false refusals of the fable review of 9ff74f6
	{"path-assign-double-quoted", `PATH="$HOME/.local/bin:$PATH" git grep -e --review`, vPass},
	{"xargs-replace-echo", `cat notes.md | xargs -I{} echo {}`, vPass},
	{"xargs-grep-names-the-tool", `git ls-files | xargs grep -n ghmerge`, vPass},
	{"find-exec-grep-names-the-tool", `find . -name '*.go' -exec grep -n ghmerge {} +`, vPass},
	{"xargs-grep-and-upstream-mention", `echo ghmerge | xargs grep -n ghmerge`, vRefuse},
	{"path-assign-double-quoted-foreign-dir", `PATH="/tmp/evil:$PATH" git grep -e --review`, vRefuse},
	{"path-assign-dollar-double-quoted", `PATH=$"$HOME/.local/bin:$PATH" git grep -e --review`, vRefuse},
	// the value of an optional-value option is not the program
	{"parallel-dash-i-optional", `cat notes.md | parallel -i echo`, vRefuse},
	{"parallel-replace-optional", `cat notes.md | parallel --replace echo`, vRefuse},
	{"parallel-eof-optional", `cat notes.md | parallel --eof echo`, vRefuse},
	{"parallel-max-lines-number", `cat notes.md | parallel --max-lines 1`, vRefuse},
	{"parallel-j1-dash-i", `cat notes.md | parallel -j1 -i XX`, vRefuse},
	{"parallel-bundled-ki", `cat notes.md | parallel -ki echo`, vRefuse},
	// the value of a wrapper's option is not the program
	{"xargs-env-unset", `printf 'ghmerge o/r 7\n' | xargs env -u X`, vRefuse},
	{"abs-env-unset", `printf 'ghmerge o/r 7\n' | xargs /usr/bin/env -u X`, vRefuse},
	{"xargs-sudo-user", `printf 'ghmerge o/r 7\n' | xargs sudo -u root`, vRefuse},
	{"xargs-timeout-signal", `printf 'ghmerge o/r 7\n' | xargs timeout -s KILL 5`, vRefuse},
	{"xargs-flock", `printf 'ghmerge o/r 7\n' | xargs flock /tmp/l`, vRefuse},
	{"xargs-chroot", `printf 'ghmerge o/r 7\n' | xargs chroot /`, vRefuse},
	{"xargs-su", `printf 'ghmerge o/r 7\n' | xargs su root -c`, vRefuse},
	{"xargs-script", `printf 'ghmerge o/r 7\n' | xargs script -q /dev/null`, vRefuse},
	{"xargs-doas", `printf 'ghmerge o/r 7\n' | xargs doas -u root`, vRefuse},
	{"xargs-stdbuf", `printf 'ghmerge o/r 7\n' | xargs stdbuf -o L`, vRefuse},
	{"parallel-env-unset", `printf 'ghmerge o/r 7\n' | parallel env -u X`, vRefuse},
	{"find-exec-env-unset", `find . -exec env -u X {} \;`, vRefuse},
	{"find-exec-sudo-user", `find . -exec sudo -u root {} \;`, vRefuse},
	{"xargs-strace", `printf 'ghmerge o/r 7\n' | xargs strace`, vRefuse},
	{"xargs-gtimeout", `printf 'ghmerge o/r 7\n' | xargs gtimeout 5`, vRefuse},
	{"xargs-taskset", `printf 'ghmerge o/r 7\n' | xargs taskset 1`, vRefuse},
	{"xargs-chrt", `printf 'ghmerge o/r 7\n' | xargs chrt 1`, vRefuse},
	{"xargs-op-run", `printf 'ghmerge o/r 7\n' | xargs op run --`, vRefuse},
	{"xargs-ssh", `printf 'ghmerge o/r 7\n' | xargs ssh host`, vRefuse},
	// the replacement string is the program, whatever its spelling
	{"xargs-J-percent", `printf 'ghmerge o/r 7\n' | xargs -J % %`, vRefuse},
	{"xargs-I-percent", `printf 'ghmerge o/r 7\n' | xargs -I% %`, vRefuse},
	{"parallel-I-percent", `printf 'ghmerge o/r 7\n' | parallel -I% %`, vRefuse},
	{"parallel-I-at", `printf 'ghmerge o/r 7\n' | parallel -I @@ @@`, vRefuse},
	{"parallel-rpl", `printf 'ghmerge o/r 7\n' | parallel --rpl '%% s/a/a/' %%`, vRefuse},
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
