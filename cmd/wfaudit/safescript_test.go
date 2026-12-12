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

func TestSafeScript(t *testing.T) {
	safe := []string{
		"echo hi", "echo $V ${V} \"${V:-x}\" >> out.txt 2>&1", "cd a && go install p@$V", "export A=1; read -r x",
		"declare -r A=1", "local -a arr", "if [ -f x ]; then echo y; fi", "[[ $a == b* ]] && echo ok",
		"for f in a b; do echo $f; done", "x=$(date +%s); echo $x", "echo `date`", "A=1 B=2 go test ./...",
		"echo a \\\n  b", "# comment\ngo build", "cat <<< word", "(cd x; ls)", "echo \"$(git rev-parse HEAD)\"",
		"declare -- x=1", "echo $", "cat <(echo hi)", "echo \"`date`\"",
	}
	for _, s := range safe {
		if !safeScript(s) {
			t.Errorf("safeScript refused %q", s)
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
