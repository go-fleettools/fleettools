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
	{"env-eval-dynamic", `env eval "$X"`, vRefuse},
	// the ordinary uses stay allowed
	{"env-shell-literal-c", `env sh -c 'echo hi'`, vPass},
	{"env-shell-literal-file", `env sh ./build.sh`, vPass},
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
