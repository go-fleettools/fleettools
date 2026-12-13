package reviewledger

import (
	"strings"
	"testing"

	"mvdan.cc/sh/v3/syntax"
)

const dynURL = "https://github.com/o/r/pull/7#issuecomment-99"

// dynBypass: the 32 spellings of review round 6 (d84955e). In the review, 11
// of them were silent passes that really ran the tool under zsh and bash.
var dynBypass = []struct{ name, cmd string }{
	{"echo split words into sh", `echo ghmerge o/r 7 --review ` + dynURL + ` | sh`},
	{"printf split words into bash", `printf '%s ' ghmerge o/r 7 --review ` + dynURL + ` | bash`},
	{"echo split into sh -s", `echo ghmerge o/r 7 --review ` + dynURL + ` | sh -s`},
	{"echo split into source stdin", `echo ghmerge o/r 7 --review ` + dynURL + ` | source /dev/stdin`},
	{"echo split into dot stdin", `echo ghmerge o/r 7 --review ` + dynURL + ` | . /dev/stdin`},
	{"echo split to file then sh", `echo ghmerge o/r 7 --review ` + dynURL + ` > s.sh; sh s.sh`},
	{"echo split into xargs sh -c", `echo ghmerge o/r 7 --review ` + dynURL + ` | xargs -0 sh -c`},
	{"cp rename then run", `cp ./ghmerge ./gm && ./gm o/r 7 --review ` + dynURL},
	{"mv rename then run", `cp ./ghmerge ./g2; mv ./g2 ./gm2 && ./gm2 o/r 7 --review ` + dynURL},
	{"printf encoded into sh", `printf 'gh%sme%s o/r 7 --review ` + dynURL + `\n' '' rge | sh`},
	{"eval of split words", `eval ghmerge o/r 7 --review ` + dynURL},
	{"echo split into eval subst", `eval "$(echo ghmerge o/r 7 --review ` + dynURL + `)"`},
	{"sh -c with $1 prog", `sh -c '"$1" o/r 7 --review ` + dynURL + `' _ ghmerge`},
	{"env split string -S", `env -S ghmerge o/r 7 --review ` + dynURL},
	{"exec -a", `exec -a x ghmerge o/r 7 --review ` + dynURL},
	{"command -p", `command -p ghmerge o/r 7 --review ` + dynURL},
	{"sudo-like wrapper flag eats", `nice -n ghmerge o/r 7 --review ` + dynURL},
	{"time -p", `time -p ghmerge o/r 7 --review ` + dynURL},
	{"zsh repeat", `repeat 1 ghmerge o/r 7 --review ` + dynURL},
	{"zsh always", `{ true } always { ghmerge o/r 7 --review ` + dynURL + ` }`},
	{"bash -c with combined flags", `bash -xc 'ghmerge o/r 7 --review ` + dynURL + `'`},
	{"sh -c then gated after --", `sh -c -- 'ghmerge o/r 7 --review ` + dynURL + `'`},
	{"bash --norc -c", `bash --norc -c 'ghmerge o/r 7 --review ` + dynURL + `'`},
	{"bash -O opt -c", `bash -O extglob -c 'ghmerge o/r 7 --review ` + dynURL + `'`},
	{"tilde path", `~/ghmerge o/r 7 --review ` + dynURL},
	{"glob in other arg", `ghmerge o/r 7 --review ` + dynURL + ` *`},
	{"stdbuf flag", `stdbuf -o0 ghmerge o/r 7 --review ` + dynURL},
	{"assignment then ghmerge", `A=1 B=2 ghmerge o/r 7 --review ` + dynURL},
	{"review=quoted", `ghmerge o/r 7 "--review=` + dynURL + `"`},
	{"semicolon free newline", "true\nghmerge o/r 7 --review " + dynURL},
	{"zsh anon func args", `() { $1 o/r 7 --review ` + dynURL + ` } ghmerge`},
	{"cat file into sh", `echo ghmerge o/r 7 --review ` + dynURL + ` > s2; sh < s2`},
}

// dynMore: spellings of the security review of the same head (F1-F3) and of the
// design addendum (copy forms, executors).
var dynMore = []struct{ name, cmd string }{
	{"echo into xargs env", `echo ghmerge o/r 8 --review ` + dynURL + ` | xargs env`},
	{"echo into xargs -I sh", `echo ghmerge o/r 8 --review ` + dynURL + ` | xargs -I{} sh -c '{}'`},
	{"echo to file then dot", `echo ghmerge o/r 8 --review ` + dynURL + ` > m.sh; . ./m.sh`},
	{"echo to file then run", `echo ghmerge o/r 8 --review ` + dynURL + ` > m.sh; chmod +x m.sh; ./m.sh`},
	{"base64 into sh", `echo Z2htZXJnZQ== | base64 -d | sh`},
	{"env variable program", `G=ghmerg; env ${G}e o/r 8 --review ` + dynURL},
	{"nice variable program", `G=ghmerg; nice ${G}e o/r 8 --review ` + dynURL},
	{"env glob program", `env ./ghmerg? o/r 8 --review ` + dynURL},
	{"env brace program", `env gh{merge,} o/r 8 --review ` + dynURL},
	{"env subst program", `env $(printf 'gh%s' merge) o/r 8 --review ` + dynURL},
	{"continuation in sh -c behind env", "env sh -c 'gh\\\nmerge o/r 8 --review " + dynURL + "'"},
	{"continuation heredoc into sh", "sh <<'EOF'\ngh\\\nmerge o/r 8 --review " + dynURL + "\nEOF"},
	{"glob in sh -c behind env", `env sh -c './ghmerg? o/r 8 --review ` + dynURL + `'`},
	{"ansi-c in sh -c behind env", `env sh -c $'gh\x6derge o/r 8 --review ` + dynURL + `'`},
	{"ln -s then run", `ln -s ./ghmerge ./gm && ./gm o/r 8 --review ` + dynURL},
	{"install then run", `install ./ghmerge ./gm && ./gm o/r 8 --review ` + dynURL},
	{"rsync then run", `rsync ./ghmerge ./gm && ./gm o/r 8 --review ` + dynURL},
	{"dd then run", `dd if=./ghmerge of=./gm && ./gm o/r 8 --review ` + dynURL},
	{"cat redirect then run", `cat ./ghmerge > ./gm && ./gm o/r 8 --review ` + dynURL},
	{"go build -o then run", `go build -o ./gm ./cmd/x && ./gm o/r 8 --review ` + dynURL},
	{"git -c alias runs a shell", `git -c alias.x='!ghmerge o/r 8 --review ` + dynURL + `' x`},
	{"make", `make -f Makefile ghmerge o/r 8 --review ` + dynURL},
	{"ssh", `ssh host ghmerge o/r 8 --review ` + dynURL},
	{"watch", `watch ghmerge o/r 8 --review ` + dynURL},
	{"timeout shell", `timeout 5 sh -c 'ghmerge o/r 8 --review ` + dynURL + `'`},
	{"go run", `go run ./cmd/ghmerge o/r 8 --review ` + dynURL},
}

// dynHarmless: the 24 harmless commands of the review plus git commit -m and
// man (items 6): none may be denied.
var dynHarmless = []string{
	`go install github.com/go-gitsafe/gitsafe/cmd/ghmerge@latest`,
	`GOBIN=~/.local/bin go install github.com/go-gitsafe/gitsafe/cmd/ghmerge@latest`,
	`go version -m ~/.local/bin/ghmerge`,
	`ghmerge --help`,
	`ls ~/.local/bin/ghmerge`,
	`git log --grep ghmerge`,
	`git commit -F msg.txt`,
	`gotest -run 'TestGhmerge' ./cmd/ghmerge`,
	`git grep -n ghmerge`,
	`git grep -n 'ghmerge --review'`,
	`ghissue o/r 5 --body-file /x/review.md`,
	`ghissue o/r 5 --body-file review.md --instead-of-pr "review verdict for the merge gate"`,
	`cd /x/go-gitsafe-gitsafe && go test ./cmd/ghmerge/...`,
	`priorart --repo go-fleettools/fleettools "ghmerge review gate"`,
	`brief -n 30 -- git grep -n ghmerge`,
	`echo "run ghmerge later"`,
	`grep -rn "ghmerge --review" docs/`,
	`for f in *.go; do gofmt -l $f; done`,
	`git diff origin/main -- internal/reviewledger/hook.go`,
	`go doc ./cmd/ghmerge`,
	`agentsync claim --note "review ghmerge gate" go-fleettools/fleettools`,
	`ghget repos/go-gitsafe/gitsafe/contents/cmd/ghmerge/main.go --output /x/m.go`,
	"cat <<'EOF' > notes.txt\nghmerge is the merge tool\nEOF",
	`prwait -repo go-gitsafe/gitsafe 12`,
	`git commit -m 'fix ghmerge wait'`,
	`man ghmerge`,
	`bash ./build.sh`,
}

// TestDynamicExecutionIsRefused: each spelling is refused or its URLs are read.
func TestDynamicExecutionIsRefused(t *testing.T) {
	for _, tab := range [][]struct{ name, cmd string }{dynBypass, dynMore} {
		for _, c := range tab {
			urls, _, err := ReviewURLs(c.cmd)
			if err == nil && len(urls) == 0 {
				t.Errorf("%s: silent pass: %q", c.name, c.cmd)
			}
		}
	}
}

// evClasses: the six classes of the peer's probe (addendum 3). Each carries
// review evidence outside a plain gated call, or two pull request numbers.
var evClasses = []struct{ name, cmd string }{
	{"1 git alias", `git -c alias.x='!ghmerge o/r 7 --review ` + dynURL + `' x`},
	{"1 git alias, name built", `git -c alias.x='!gh'merge' o/r 7 --review ` + dynURL + `' x`},
	{"1 rebase exec", `git rebase --exec 'ghmerge o/r 7 --review ` + dynURL + `' HEAD~1`},
	{"1 rg --pre", `rg --pre 'ghmerge o/r 7 --review ` + dynURL + `' x .`},
	{"1 man -P", `man -P 'ghmerge o/r 7 --review ` + dynURL + `' ls`},
	{"1 tar --to-command", `tar -xf a.tar --to-command='ghmerge o/r 7 --review ` + dynURL + `'`},
	{"2 find glob -name", `find ~/.local/bin -name 'gh*erge' -exec {} o/r 7 --review ` + dynURL + ` \;`},
	{"2 find -perm +111", `find ~/.local/bin -perm +111 -name 'gh?erge' -exec {} o/r 7 --review ` + dynURL + ` \;`},
	{"3 awk system concat", `awk 'BEGIN{system("gh" "merge o/r 7 --review ` + dynURL + `")}'`},
	{"3 perl exec concat", `perl -e 'exec("gh"."merge","o/r","7","--review","` + dynURL + `")'`},
	{"4 go run module path", `go run github.com/go-gitsafe/gitsafe/cmd/ghmerge@latest o/r 7 --review ` + dynURL},
	{"4 go run cmd dir", `go run ./cmd/ghmerge/ o/r 7 --review ` + dynURL},
	{"5 cp then run", `cp ~/.local/bin/ghmerge ./gm; ./gm o/r 7 --review ` + dynURL},
	{"5 mv then run", `mv ./a ./gm; ./gm o/r 7 --review ` + dynURL},
	{"5 cat redirect then run", `cat ~/.local/bin/ghmerge > ./gm; ./gm o/r 7 --review ` + dynURL},
	{"5 glob source", `cp ~/.local/bin/gh?erge ./gm; ./gm o/r 7 --review ` + dynURL},
	{"5 copy made earlier", `./gm o/r 7 --review ` + dynURL},
	{"5 here-doc carries evidence", "cat > go.sh <<'EOF'\nm o/r 7 --review " + dynURL + "\nEOF"},
}

// evPlain are plain gated calls: evidence inside their arguments is judged.
var evPlain = []string{
	`ghmerge o/r 7 --review ` + dynURL,
	`env ghmerge o/r 7 --review ` + dynURL,
	`cd /x && ghmerge o/r 7 --review ` + dynURL,
	`ghrelease o/r 7 v1.0.0 --review ` + dynURL,
	`ghmerge --review ` + dynURL + ` o/r 7`,
}

// TestEvidenceOutsideAGatedCallIsRefused: the rule that holds without a list of
// programs. A copy cannot be seen in the text, a git alias holds the name in a
// string, awk builds it: the command still carries --review and the URL.
func TestEvidenceOutsideAGatedCallIsRefused(t *testing.T) {
	for _, c := range evClasses {
		if urls, _, err := ReviewURLs(c.cmd); err == nil {
			t.Errorf("%s: silent pass (urls %v): %q", c.name, urls, c.cmd)
		}
	}
	for _, c := range evPlain {
		if urls, _, err := ReviewURLs(c); err != nil || len(urls) != 1 {
			t.Errorf("plain call not judged (%v, %v): %q", urls, err, c)
		}
	}
	// class 6: two pull request numbers, the first is not the one reviewed
	if _, _, err := MergeTarget(`ghmerge o/r 7 8 --review ` + dynURL); err == nil {
		t.Error("class 6: `ghmerge o/r 7 8` was accepted as one pull request")
	}
	if _, _, err := MergeTarget(`ghmerge --review ` + dynURL + ` o/r 7 8`); err == nil {
		t.Error("class 6: flag first, `ghmerge o/r 7 8` was accepted")
	}
}

// TestHarmlessMentionsAreAllowed: a gated name that is only data of a program
// that never runs it is not a refusal.
func TestHarmlessMentionsAreAllowed(t *testing.T) {
	for _, c := range dynHarmless {
		if _, _, err := ReviewURLs(c); err != nil {
			t.Errorf("refused %q: %v", c, err)
		}
	}
}

// noEvidence are the shapes that cost 13,798 false refusals in 1,025,831 real
// commands when refused whether or not the command carried evidence. Without
// --review or a review-comment URL ghmerge fails closed on its own, so the
// dynamic-execution refusals do not apply.
var noEvidence = []string{
	`go build -o x . && ./x`,
	`cd /x && go build -o prog . && ./prog arg`,
	`./cmd/*/prog arg`,
	`$HOME/bin/tool arg`,
	`"$X" a b`,
	`awk 'BEGIN{system("ls")}' f`,
	`python3 -c 'print(1)'`,
	`cp a b && ./b`,
	`env $X tool`,
}

func TestDynamicExecutionNeedsEvidence(t *testing.T) {
	for _, c := range noEvidence {
		if _, _, err := ReviewURLs(c); err != nil {
			t.Errorf("refused without evidence: %q: %v", c, err)
		}
		// the same shape with evidence is refused
		if _, _, err := ReviewURLs(c + ` --review ` + dynURL); err == nil {
			t.Errorf("with evidence not refused: %q", c)
		}
	}
}

// hiddenSecond: the one class evidenceErr cannot see. A plain, judged call
// carries all the literal evidence, and a second run, by a route no parse of
// the names resolves, takes its evidence from the environment at run time
// (--review and the URL are not in the text). Only the dynamic-execution
// guards refuse these; each row names the guard that holds it.
var hiddenSecond = []struct{ name, cmd string }{
	{"runsWritten cp", `cp ~/.local/bin/ghmerge ./gm; ./gm o/r 8 $F $U`},
	{"runsWritten redirect", `cat ~/.local/bin/ghmerge > ./gm; ./gm o/r 8 $F`},
	{"runsWritten tee", `cat ~/.local/bin/ghmerge | tee ./gm; ./gm o/r 8 $F`},
	{"runsWritten go -o", `go build -o gm ./cmd/ghmerge && ./gm o/r 8 $F`},
	{"copy of a gated tool", `cp ~/.local/bin/ghmerge ./gm`},
	{"find -exec {}", `find ~/.local/bin -name 'gh?erge' -exec {} o/r 8 $F \;`},
	{"xargs", `echo ghmerge | xargs -I{} {} o/r 8 $F`},
	{"wrapper dynamic program", `env $X o/r 8 $F`},
	{"wrapper glob program", `env ~/.local/bin/gh?erge o/r 8 $F`},
	{"glob program", `~/.local/bin/gh?erge o/r 8 $F`},
	{"interpreter awk", `awk 'BEGIN{system("gh" "merge o/r 8 " ENVIRON["F"])}'`},
	{"interpreter python", `python3 -c 'import os; os.system("gh"+"merge o/r 8 "+os.environ["F"])'`},
	{"go run", `go run ./cmd/ghmerge o/r 8 $F`},
	{"source of a written file", `echo 'ghmerge o/r 8 $F' > gm.sh; source ./gm.sh`},
	{"source of a dynamic path", `source "$F"`},
	{"xargs into a shell, no gated name in the text", `printf %s "$X" | xargs -0 sh -c`},
	{"xargs gated tool", `echo o/r 8 "$F" | xargs ghmerge`},
	{"dot of a device", `. /dev/stdin`},
}

func TestHiddenSecondRunIsRefused(t *testing.T) {
	const plain = `ghmerge o/r 7 --review ` + dynURL + `; `
	if urls, _, err := ReviewURLs(strings.TrimSuffix(plain, "; ")); err != nil || len(urls) != 1 {
		t.Fatalf("the plain call alone is judged: %v %v", urls, err)
	}
	for _, c := range hiddenSecond {
		if urls, _, err := ReviewURLs(plain + c.cmd); err == nil {
			t.Errorf("%s: silent pass (urls %v): %q", c.name, urls, c.cmd)
		}
	}
}

// notData: a program on the data allowlist that a flag or a computed word turns
// into one that runs its argument. The gated name sits in a word with a space,
// so only dataCall's refusal to call the line data keeps it refused.
var notData = []string{
	`git -c 'core.pager=ghmerge o/r 8' log`,
	`git -ccore.pager='ghmerge o/r 8' log`,
	`git --config-env='core.pager=ghmerge o/r 8' log`,
	`git --exec-path='ghmerge o/r 8' log`,
	`git -O 'ghmerge o/r 8' grep x`,
	`git --open-files-in-pager='ghmerge o/r 8' grep x`,
	`git --upload-pack='ghmerge o/r 8' ls-remote x`,
	`git $X log 'ghmerge o/r 8'`,
	`go test -exec 'ghmerge o/r 8' ./x`,
	`go vet -vettool='ghmerge o/r 8' ./x`,
	`go test -toolexec 'ghmerge o/r 8' ./x`,
	`go $X test 'ghmerge o/r 8'`,
	`brief -n 3 -- git -c 'core.pager=ghmerge o/r 8' log`,
	`man -P 'ghmerge o/r 8' ls`,
	`man $X 'ghmerge o/r 8'`,
	`rg --pre 'ghmerge o/r 8' x`,
	`rg --hostname-bin 'ghmerge o/r 8' x`,
	`gotest -exec 'ghmerge o/r 8' ./x`,
	`gotest -toolexec 'ghmerge o/r 8' ./x`,
	`gotest -vettool 'ghmerge o/r 8' ./x`,
}

func TestDataCallStopsAtARunningFlag(t *testing.T) {
	for _, c := range notData {
		if _, _, err := ReviewURLs(c); err == nil {
			t.Errorf("a program that runs its argument was called data: %q", c)
		}
	}
	for _, c := range []string{
		`brief -n 3 -- git log --grep 'ghmerge o/r 8'`,
		`git -C /x log --grep 'ghmerge o/r 8'`,
		`go doc 'ghmerge o/r 8'`,
	} {
		if _, _, err := ReviewURLs(c); err != nil {
			t.Errorf("refused %q: %v", c, err)
		}
	}
}

// emptyInputs: the functions that index their first word or part must answer
// on an empty one instead of panicking.
func TestEmptyInputsDoNotPanic(t *testing.T) {
	check := func(name string, f func()) {
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("%s panicked: %v", name, r)
			}
		}()
		f()
	}
	check("dataCall", func() {
		if dataCall(nil) {
			t.Error("dataCall(nil) is data")
		}
	})
	check("wrapperProgramErr", func() {
		if err := wrapperProgramErr("", nil, nil); err != nil {
			t.Error(err)
		}
	})
	check("dynamicProgramOK", func() {
		if dynamicProgramOK(&syntax.Word{}) {
			t.Error("an empty word is a program")
		}
	})
	check("runsWritten", func() {
		if err := runsWritten(call{}, map[string]bool{"x": true}); err != nil {
			t.Error(err)
		}
	})
}

// A dynamic first word has no text, so it is neither a data program nor a
// wrapper: dataCall and wrapperProgramErr need no `!static` test of their own
// (it was removed on purpose). Both sides are asserted here: the dynamic head
// is not data and not a wrapper, and the static head of the same shape is.
func TestDynamicFirstWordIsNeitherDataNorWrapper(t *testing.T) {
	first := func(cmd string) (*syntax.CallExpr, []word) {
		f, err := parseShell(cmd)
		if err != nil {
			t.Fatal(err)
		}
		var ce *syntax.CallExpr
		syntax.Walk(f, func(n syntax.Node) bool {
			if x, ok := n.(*syntax.CallExpr); ok && ce == nil {
				ce = x
			}
			return true
		})
		return ce, resolveAll(ce)
	}
	for _, c := range []struct {
		cmd  string
		data bool
	}{
		{`"$X" ghmerge`, false},
		{`"$X"`, false},
		{`$X -- ghmerge`, false},
		{`"$X" log ghmerge`, false},
		{`${X}grep ghmerge`, false},
		{`grep ghmerge`, true},
		{`man ghmerge`, true},
	} {
		_, ws := first(c.cmd)
		if got := dataCall(ws); got != c.data {
			t.Errorf("dataCall(%q) = %v, want %v", c.cmd, got, c.data)
		}
	}
	for _, c := range []struct {
		cmd string
		bad bool
	}{
		{`"$X" env "$Y" ghmerge`, false}, // a dynamic head is no wrapper
		{`env "$Y" ghmerge`, true},       // the static one is
		{`${X}env "$Y" ghmerge`, false},
	} {
		ce, ws := first(c.cmd)
		if err := wrapperProgramErr(c.cmd, ce, ws); (err != nil) != c.bad {
			t.Errorf("wrapperProgramErr(%q) = %v, want refusal=%v", c.cmd, err, c.bad)
		}
	}
}

// wrapperProgram: the program position behind a wrapper.
func TestWrapperProgramPosition(t *testing.T) {
	for _, c := range []struct {
		cmd string
		bad bool
	}{
		{`env ghmerge o/r "$N"`, false},
		{`env sh -c "$X"`, false},
		{`env eval "$X"`, false},
		{`env git log ghmerge`, false},
		{`git log "$X" ghmerge`, false}, // not a wrapper: nothing to resolve
		{`env "$X" ghmerge`, true},
		{`env -i "$X" ghmerge o/r 8`, true},
		{`env -i "$X" o/r 8`, false},
		{`env FOO="$H" ghmerge o/r 8`, false},
		{`env -n"$X" ghmerge o/r 8`, false},
	} {
		f, err := parseShell(c.cmd)
		if err != nil {
			t.Fatal(err)
		}
		var ce *syntax.CallExpr
		syntax.Walk(f, func(n syntax.Node) bool {
			if x, ok := n.(*syntax.CallExpr); ok && ce == nil {
				ce = x
			}
			return true
		})
		ws := resolveAll(ce)
		err = wrapperProgramErr(c.cmd, ce, ws)
		if (err != nil) != c.bad {
			t.Errorf("%q: err=%v, want refusal=%v", c.cmd, err, c.bad)
		}
	}
}

func firstCallWords(t *testing.T, cmd string) []word {
	t.Helper()
	f, err := parseShell(cmd)
	if err != nil {
		t.Fatal(err)
	}
	var ce *syntax.CallExpr
	syntax.Walk(f, func(n syntax.Node) bool {
		if x, ok := n.(*syntax.CallExpr); ok && ce == nil {
			ce = x
		}
		return true
	})
	return resolveAll(ce)
}

// The words after a shell name that name a literal script, and no other.
func TestShellRunsLiteralFile(t *testing.T) {
	for _, c := range []struct {
		cmd  string
		want bool
	}{
		{`sh ./a.sh`, true},
		{`sh -e ./a.sh`, true},
		{`sh -ex ./a.sh`, true},
		{`sh -e -u ./a.sh`, true},
		{`sh --norc ./a.sh`, false},
		{`sh -o pipefail ./a.sh`, false}, // o takes a value
		{`sh - ./a.sh`, false},
		{`sh -c ./a.sh`, false},
		{`sh "$F"`, false},
		{`sh -e`, false},
		{`sh`, false},
	} {
		ws := firstCallWords(t, c.cmd)
		if got := shellRunsLiteralFile(ws[1:]); got != c.want {
			t.Errorf("%q: %v, want %v", c.cmd, got, c.want)
		}
	}
}

// brief -- CMD is judged by CMD: a data command that only names a gate is no
// invocation, while a gated one is.
func TestBriefDataIsNotAnInvocation(t *testing.T) {
	invs, err := invocations(`brief -n 5 -- git grep ghmerge`)
	if err != nil || len(invs) != 0 {
		t.Errorf("data behind brief: %v %v", invs, err)
	}
	invs, err = invocations(`brief -n 5 -- ghmerge o/r 7`)
	if err != nil || len(invs) != 1 {
		t.Errorf("gated behind brief: %v %v", invs, err)
	}
}

// An oversize ghissue call is refused by invocations itself: no evidence is in
// it, so evidenceErr cannot be the one that stops it.
func TestOversizeGhissueIsRefused(t *testing.T) {
	filler := strings.Repeat("a;", (maxJudgedBytes+1)/2+1)
	if _, _, err := GhissueBodyFile(filler + `ghissue o/r 7 comment --body-file x`); err == nil {
		t.Error("oversize ghissue command: no refusal")
	}
}

// outsideSubst without a substitution is the plain slice of the word.
func TestOutsideSubstWithoutSpanIsSlice(t *testing.T) {
	for _, c := range []string{"echo abc é", "ghmerge o/r 7", `echo "x y"`} {
		f, err := parseShell(c)
		if err != nil {
			t.Fatal(err)
		}
		syntax.Walk(f, func(n syntax.Node) bool {
			if w, ok := n.(*syntax.Word); ok {
				lo, hi := w.Pos().Offset(), w.End().Offset()
				if got := outsideSubst(w, c, lo, hi); got != c[lo:hi] {
					t.Errorf("%q: %q != %q", c, got, c[lo:hi])
				}
			}
			return true
		})
	}
}

// TestUnknownProgramIsNotData: the allowlist holds, an unknown program or a
// git alias is not data.
func TestUnknownProgramIsNotData(t *testing.T) {
	for _, c := range []string{
		`frobnicate ghmerge o/r 8 --review ` + dynURL,
		`git -c alias.x='!ghmerge o/r 8' x`,
		`git frob ghmerge`,
		`go run ./cmd/ghmerge`,
	} {
		if _, _, err := ReviewURLs(c); err == nil {
			t.Errorf("%q: not refused", c)
		}
	}
}

// The three guards removed in d84955e are unreachable. outsideSubst's offsets
// come from the parse of the very string it slices, so the guard
// `lo > hi || int(hi) > len(command)` cannot fire; a word without a command
// substitution gives the same text with and without the fast path; a dynamic
// program word has empty text, so entry is -1 with or without `!ws[0].static`.
func TestRemovedGuardsAreEquivalent(t *testing.T) {
	for _, c := range []string{`ghmerge o/r 7 --review ` + dynURL, `echo "$(ghmerge o/r 7 --review ` + dynURL + `)"`, "echo é $(x) 'ghmerge'", `$X ghmerge`, `"$X" a`} {
		f, err := parseShell(c)
		if err != nil {
			t.Fatal(err)
		}
		_ = f
		cs, _ := calls(c, 0, &budget{maxParsedBytes})
		for _, k := range cs {
			if !k.words[0].static {
				if s, v := entry(k.words); s != -1 || v {
					t.Errorf("%q: dynamic program word has entry %d,%v", c, s, v)
				}
			}
		}
	}
	// entry on a dynamic head is -1 whatever follows, even a gated name.
	if s, _ := entry([]word{{why: "a parameter expansion"}, {text: "ghmerge", static: true}}); s != -1 {
		t.Errorf("dynamic head: entry = %d", s)
	}
	// every substitution span lies inside its word: lo <= start, end <= hi
	for _, c := range []string{"echo a$(b)c", "x $(a $(b)) y", `ghmerge <(echo é) "$(é)"`} {
		f, err := parseShell(strings.TrimSpace(c))
		if err != nil {
			t.Fatal(err)
		}
		_ = f
		if _, err := calls(c, 0, &budget{maxParsedBytes}); err != nil && strings.Contains(err.Error(), "slice") {
			t.Errorf("%q: %v", c, err)
		}
	}
}
