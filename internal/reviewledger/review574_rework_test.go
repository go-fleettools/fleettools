package reviewledger

import (
	"strings"
	"testing"
)

// Regression rows of the fable review of bcd2b25 (findings N0..N7 and the
// informational `+` row), ported from the reviewer's probes of
// go-fleettools/fleettools#574. Each row is a command the gate must judge as
// stated: want "" means allowed, otherwise the refusal must contain the text.
// A row named ok-* or *-allowed must pass; any other row with want "" must be
// refused, for any reason. Asserting the text keeps a redundant guard (one refusal subsuming another)
// from surviving a mutation unseen.
func TestReview574Rework(t *testing.T) {
	for _, c := range []struct{ name, cmd, want string }{
		// N0: a program that can run an argument as a program, whatever its
		// arguments are, behind xargs, parallel and find -exec
		{"n0-xargs-go", `ls | xargs go vet`, "not known to be unable"},
		{"n0-xargs-git", `ls | xargs git status`, "not known to be unable"},
		{"n0-xargs-make", `ls | xargs make`, "not known to be unable"},
		{"n0-xargs-npm", `ls | xargs npm test`, "not known to be unable"},
		{"n0-xargs-cargo", `ls | xargs cargo build`, "not known to be unable"},
		{"n0-xargs-sed-e", `ls | xargs sed -e 1p`, "not known to be unable"},
		{"n0-xargs-tar", `ls | xargs tar x`, "not known to be unable"},
		{"n0-xargs-sort", `ls | xargs sort`, "not known to be unable"},
		{"n0-xargs-find", `ls | xargs find . -name x`, "not known to be unable"},
		{"n0-xargs-rg", `ls | xargs rg x`, "not known to be unable"},
		{"n0-xargs-man", `ls | xargs man x`, "not known to be unable"},
		{"n0-xargs-env-go", `ls | xargs env go vet`, "not known to be unable"},
		{"n0-parallel-go", `parallel go vet ::: a`, "not known to be unable"},
		{"n0-parallel-git", `parallel git status ::: a`, "not known to be unable"},
		{"n0-find-exec-go", `find . -type f -exec go {} \;`, "not known to be unable"},
		// the LOW finding: a false refusal that stays by design (7z -j, the
		// option that runs a program, is not modelled: the rule is refusal on doubt)
		{"low-parallel-7z", `parallel -j 2 7z x ::: a`, "not known to be unable"},
		// N1: a computed word before the program of a wrapper
		{"n1-xargs-script", `ls | xargs script "$Z" ls`, "after the word"},
		{"n1-xargs-flock", `ls | xargs flock "$Z" ls`, "after the word"},
		{"n1-xargs-chroot", `ls | xargs chroot "$Z" ls`, "after the word"},
		{"n1-xargs-timeout", `ls | xargs timeout "$Z" ls`, "after the word"},
		{"n1-parallel-script", `parallel script "$Z" ls ::: a`, "after the word"},
		{"n1-find-script", `find notes -type f -exec script "$Z" ls {} \;`, ""},
		// N2: env options that take a value only when glued
		{"n2-default-signal", `ls | xargs env --default-signal script ls`, "script"},
		{"n2-ignore-signal", `ls | xargs env --ignore-signal flock ls`, "flock"},
		{"n2-block-signal", `ls | xargs env --block-signal script ls`, "script"},
		// N3: watch is `sh -c` unless -x
		{"n3-xargs-watch", `ls | xargs watch echo`, "runs watch without -x"},
		{"n3-xargs-watch-n", `ls | xargs watch -n 1 ls`, "runs watch without -x"},
		{"n3-parallel-watch", `parallel watch echo ::: a`, "runs watch without -x"},
		{"n3-watch-x-allowed", `ls | xargs watch -x echo`, ""},
		{"n3-watch-exec-allowed", `ls | xargs watch --exec echo`, ""},
		// N4: the replacement string checked in every word after the options
		{"n4-env-i", `ls | xargs -I i env -i ls`, "replacement"},
		{"n4-env-i-glued", `ls | xargs -Ii env -i ls`, "replacement"},
		{"n4-env-assign", `ls | xargs -I X env X=1 ls`, "replacement"},
		{"n4-parallel-env-i", `parallel -I i env -i ls ::: a`, "replacement"},
		// N5: --show-limits does not exit
		{"n5-show-limits", `parallel --show-limits`, "without a command"},
		{"n5-j1-show-limits", `parallel -j1 --show-limits`, "without a command"},
		{"n5-xargs-parallel-show-limits", `ls | xargs -0 parallel --show-limits`, ""},
		// N6: --er and --parens are replacement-string options
		{"n6-er", `parallel --er ls ls ::: a`, "replacement"},
		{"n6-parens-cp", `parallel --parens cp cp ::: a`, "replacement"},
		{"n6-parens-ls", `parallel --parens ls ls ::: a`, "replacement"},
		// N7: a shell behind a wrapper behind find -exec, as direct
		{"n7-direct-sh", `find notes -type f -exec sh {} \;`, "into a shell"},
		{"n7-env-sh", `find notes -type f -exec env sh {} \;`, "a shell behind a runner"},
		{"n7-nohup-bash", `find notes -type f -exec nohup bash {} \;`, "a shell behind a runner"},
		{"n7-busybox-sh", `find notes -type f -exec busybox sh {} \;`, "a shell behind a runner"},
		{"n7-env-sh-c", `find notes -type f -exec env sh -c {} \;`, "a shell behind a runner"},
		// the informational row: a +word of parallel is no command
		{"plus-ix-ls", `parallel +Ix/ls x/ls ::: a`, "starts with +"},
		{"plus-ix-script", `parallel +Ix/ls script y ::: a`, "starts with +"},
		{"plus-i-ls", `parallel +I ls ls ::: a`, "starts with +"},
		// make -f - reads its makefile from the input
		{"make-f-stdin", `ls | xargs make -f -`, "runs make -f -"},
		// what stays allowed
		{"ok-gofmt", `git ls-files | xargs gofmt -l`, ""},
		{"ok-rm", `ls | xargs rm -f`, ""},
		{"ok-find-rm", `find . -name x -exec rm {} \;`, ""},
		{"ok-wc", `ls | xargs wc -l`, ""},
		{"ok-grep-l", `ls | xargs -0 grep -l TODO`, ""},
		{"ok-basename", `ls | xargs -n1 basename`, ""},
		{"ok-grep-names-tool", `git ls-files | xargs grep -n ghmerge`, ""},
		{"ok-I-echo", `cat notes.md | xargs -I{} echo {}`, ""},
		{"ok-find-grep", `find . -type f -exec grep -n ghmerge {} +`, ""},
		{"ok-parallel-gofmt", `parallel -j4 gofmt -l ::: a.go b.go`, ""},
		{"ok-timeout-gofmt", `ls | xargs timeout 60 gofmt -l`, ""},
		{"ok-nice-gofmt", `ls | xargs nice -n 5 gofmt -l`, ""},
	} {
		_, _, err := ReviewURLs(c.cmd)
		switch {
		case c.want == "" && (strings.HasPrefix(c.name, "ok-") || strings.HasSuffix(c.name, "-allowed")):
			if err != nil {
				t.Errorf("%s: %s: refused: %v", c.name, c.cmd, err)
			}
		case c.want == "":
			if err == nil {
				t.Errorf("%s: %s: allowed, want a refusal", c.name, c.cmd)
			}
		case err == nil || !strings.Contains(err.Error(), c.want):
			t.Errorf("%s: %s: %v, want a refusal containing %q", c.name, c.cmd, err, c.want)
		}
	}
}
