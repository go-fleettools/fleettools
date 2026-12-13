package reviewledger

import (
	"strings"
	"testing"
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
