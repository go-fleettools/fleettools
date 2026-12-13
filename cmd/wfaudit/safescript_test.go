package main

import (
	"strings"
	"testing"
)

func TestIsDigits(t *testing.T) {
	for w, want := range map[string]bool{"": false, "0": true, "9": true, "2": true, "09": true, "/": false, ":": false, "a": false, "1a": false, "a1": false, "-1": false} {
		if got := isDigits(w); got != want {
			t.Errorf("isDigits(%q) = %v, want %v", w, got, want)
		}
	}
}

func TestOkPathRefusals(t *testing.T) {
	for _, s := range []string{"$x", "", "a b", "../x", "a/../b", "/etc/x", ".git/config", "a/.git/config", ".gitconfig", "a/.hidden", ".config/go/env", ".."} {
		if okPath(s) {
			t.Errorf("okPath accepted %q", s)
		}
	}
	for _, s := range []string{"out/x.txt", ".", "./x", "a/./b"} {
		if !okPath(s) {
			t.Errorf("okPath refused %q", s)
		}
	}
	// cd reaches $HOME, and a tool config there, unless it names a workspace path
	for _, s := range []string{"cd", "cd -", "cd /", "cd ..", "cd ~", "cd $HOME", "cd a b", "cd .git", "cd a", "cd out/x", "cd a && go install p@$V", "cp -r .git g && cd g && git diff", "tar -xf a.tar", "unzip a.zip", "tar xf a.tar -C out"} {
		if !safeScript(s) || !runsProgram(s) {
			t.Errorf("%q must be safe but not pure", s)
		}
	}
	for _, s := range []string{"cd .", "cd . && go install p@$V"} {
		if !safeScript(s) || runsProgram(s) {
			t.Errorf("%q must be safe and pure", s)
		}
	}
	for _, s := range []string{"printf x > .git/config", "echo x >> .gitconfig", "echo x > a/.b", "cp a .git/config", "mv a .gitconfig", "touch .gitconfig"} {
		if safeScript(s) && !runsProgram(s) {
			t.Errorf("%q must not be safe and pure", s)
		}
	}
}

func TestSafeScript(t *testing.T) {
	safe := []string{
		"echo hi", "echo $V ${V} \"${V:-x}\" >> out.txt 2>&1", "cd a && go install p@$V", "go install p@${V}",
		"if [ -f x ]; then echo y; fi", "[[ $a == b* ]] && echo ok", "test -f x || exit 1", "set -euo pipefail",
		"for f in a b; do echo $f; done", "x=$(date +%s); echo $x", "echo `date`", "make; go test ./...",
		"PATH=$PWD:$PATH; ls", "sort --compress-program=x f", "tar --to-command=x -xf a", "go install -toolexec x ./...",
		"git diff --output=f", "cp a \"$x\"", "echo hi >/dev/null 2>&1", "echo v >> $GITHUB_OUTPUT",
		"echo a \\\n  b", "# comment\ngo build", "cat <<< word", "(cd x; ls)", "echo \"$(git rev-parse HEAD)\"",
		"echo $", "cat <(echo hi)", "echo \"`date`\"",
		"if true; then (cd a; ls); fi", "! (ls)", "echo a && (ls)",
		"if(true); then ls; fi",
	}
	// safe to read, but they can run a program or write a file the scan cannot see
	runs := []string{"PATH=$PWD:$PATH; ls", "make", "go test ./...", "sort --compress-program=x f", "tar --to-command=x -xf a",
		"go install -toolexec x ./...", "git diff --output=f", "cp a \"$x\"",
		"curl -oL x u", "tar -fx a", "curl -o", "unzip -d", "curl -o ../x u", "curl -o /etc/x u", "touch ../x", "mkdir a/../../b",
		"cp $a b", "cp a* b", "sort $x", "sort {a,b}", "touch $f", `unzip "-q"`, "curl -o $x u", "cp ~/a b",
		// any write may land on a path that leads somewhere else (a committed symlink)
		"echo hi > out.txt", "echo hi >> out.txt", "echo hi &> out.txt", "echo hi &>> out.txt", "echo hi >| out.txt",
		"echo $V >> out.txt 2>&1", "cp a b", "mv a b", "touch a", "mkdir a", "wget u", "curl u", "tar -xf a", "unzip a"}
	for _, s := range runs {
		if !safeScript(s) {
			t.Errorf("safeScript refused %q", s)
		}
		if !runsProgram(s) {
			t.Errorf("runsProgram missed %q", s)
		}
	}
	// the two targets a redirect may name without making the step impure
	for _, s := range []string{"echo hi >/dev/null 2>&1", "echo v >> $GITHUB_OUTPUT", "echo hi 2>/dev/null"} {
		if !safeScript(s) || runsProgram(s) {
			t.Errorf("%q must stay safe and pure", s)
		}
	}
	for _, s := range safe {
		if !safeScript(s) {
			t.Errorf("safeScript refused %q", s)
		}
	}
	// a continuation next to ( ) or $ is joined by bash before it reads `((`
	for _, s := range []string{"(\\\n(echo))", ": $(\\\n(echo))", "echo $\\\n(( V=9 ))", "(echo\\\n)", "( \\\n(echo))"} {
		if safeScript(s) {
			t.Errorf("safeScript accepted %q", s)
		}
	}
	unsafe := []string{
		`k=GO; declare -n r="${k}VER"; r=v9`, `k=GO; mapfile -t "${k}VER" <<< v`, `readarray x`, `unset "${k}VER"`,
		`let "${k}VER=9"`, `\. ./f.env`, `e\val x`, `eval x`, `. f`, `source f`, `"eval" x`, `ev''al x`,
		`echo ${!k}`, `echo "${!k}"`, `echo $((V=3))`, `((V=3))`, `[[ 1 -eq "${k}VER=3" ]]`, `[ -v "a[x]" ]`,
		`cat <<EOF` + "\nGOVER=1\nEOF\n", `trap 'x' EXIT`, `exec foo`, `command . f`, `builtin eval x`,
		`getopts a "${k}VER"`, `case x in a) echo;; esac`, `f() { echo; }`, `echo $(eval x)`, "echo `eval x`",
		`echo "$(unset V)"`, `echo $'a'`, `echo ${x[0]}`, `echo ${x`, `echo "${x`, `echo $"a"`, `echo "$"a""`, `echo "a$'b'"`, "echo \"a\\", `echo "unterminated`, `echo $(echo`, `declare "-n" r=x`,
		`local -rn r=x`, `x=1; env A=1 true`, `echo $k; "$cmd"`, `$cmd`, `echo | xargs sh`, `echo ${{ x }}`,
		// a body that would be harmless as commands is still refused: a here-document is not read
		"cat <<EOF\necho hi\nEOF\n", "cat <<-EOF\necho hi\nEOF\n",
		// the delimiter is itself an allowed command, so only the refusal of `<<` stops it
		"cat <<echo\necho hi\necho\n", "cat <<ls\nls\nls\n",
		// process substitution is checked like a command substitution
		`cat <(eval x)`, `cat >(eval x)`, `cat <(echo "x`,
		// unterminated quotes, backquotes and a trailing escape
		"echo `date", "echo \"`date", "echo 'abc", "echo abc\\", "echo \"$",
		// a backquote inside double quotes is checked too
		"echo \"`eval x`\"", "echo \"`unset V`\"",
		// the allowlist fails closed: a command outside it, or a state the lexer does not model
		"for x do anyprogram a b; done", "A=1 [[ a || anyprogram a b ]]", "anyprogram a b", "fi anyprogram",
		`x='\u'; echo "${x@P}"`, `echo ${x@Q}`, `echo $[1]`, `printf -vGOVER x`, `printf -${e}v GOVER x`, `printf -v GOVER x`,
		`declare GO''VER=1`, `typeset GOVER=1`, `e=; declare GO${e}VER=1`, `declare a[e]=1`, `declare -i n`, `local x`,
		`export A=1`, `readonly A=1`, `read -aGOVER <<< x`, `read x`, `export A=1; read -r x`, `declare -r A=1`, `local -a arr`,
		`declare -- x=1`, `A=1 B=2 go test ./...`, `A=1 go test`, `test $o "a[${k}VER=9]"`, `[ 1 -eq 2 ]`, `echo >$f`, `echo >> "$f"`,
		`echo {fd}> x`, `f() { echo; }`, `echo x >/etc/passwd`, `echo x > ../y`, `cat <<< x > "${y}"`,
		`for x in $(a); do ls; done`, `[[ a; anyprogram ]]`, `[[ a | anyprogram ]]`, `[[ a`,
		`echo | sh`,
		// survivors of the mutation sweep: each shape is refused for its own reason
		"[[ a\nb ]]", `printf ''`, `printf ""`, `[ -f x`, `[`, `echo >`, `echo > ;`, `>/etc/passwd echo x`, `>/etc/passwd`,
		`if echo; then echo; fi >/etc/passwd`, `{ echo; } >/etc/passwd`, `for x in a; do echo; done >/etc/passwd`, `if echo; then echo; fi > ../x`, `for x in a b`, `for a-b in c; do echo; done`, `set -o`, `set -o badopt`,
		`echo() { ls; }; echo hi`, `x=(a b)`, "cp `a` b",
		// inputs the removed declare/export/read/printf argument checks used to refuse
		`declare -n r=x`, `declare -rn r=x`, `typeset -n r=x`, `local -n r=x`, `declare ${k}=1`, `declare -- ${k}VER=1`, `declare --`,
		`export ${k}VER=1`, `export "${k}VER"`, `readonly ${k}=1`, `read ${k}`, `read -r ${k}VER`, `printf -v ${k}VER x`, `printf -v "a b" x`,
		"echo <<EOF\nx\nEOF", "echo <<-EOF\nx\nEOF", "echo <<",
		// bash deletes a backslash-newline before splitting words (security round 6, finding 1)
		"ev\\\nal x", "e\\\nval x", "echo \"a\\\nb\"", "$\\\n(eval x)", "echo ${V\\\n=9}", "echo a\\\nb", "echo \"$(ev\\\nal x)\"",
		// a function defined with a blank before the parentheses (finding 3)
		"f () { eval x; }; f", "echo () { ls; }; echo hi", "f ()\n{ ls; }", "f() { ls; }", "a=(x y)", "echo(ls)",
		"if(eval x); then ls; fi",
	}
	// the nesting bound: a backquote under eight substitutions is one level too deep
	deep := strings.Repeat("echo $(", 8) + "echo `date`" + strings.Repeat(")", 8)
	unsafe = append(unsafe, deep, strings.Repeat("echo $(", 9)+strings.Repeat(")", 9))
	if !safeScript(strings.Repeat("echo $(", 7) + "echo `date`" + strings.Repeat(")", 7)) {
		t.Error("seven levels must be readable")
	}
	for _, s := range unsafe {
		if safeScript(s) {
			t.Errorf("safeScript accepted %q", s)
		}
	}
}
