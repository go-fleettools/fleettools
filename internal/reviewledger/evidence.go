package reviewledger

import (
	"fmt"
	"regexp"
	"strings"
)

// The rule that holds without listing programs: refuse on the EVIDENCE.
//
// A gated tool accepts a merge only with --review (ghmerge fails closed
// without it, unless --no-review is named, which the hook does not treat as
// evidence). So whatever route a command takes to run the tool, its argv
// carries `--review URL`. The hook cannot enumerate the routes (git -c
// alias.x=!tool, find -exec {}, a copy made by an earlier call or by the Write
// tool, awk system()), but it can see the text of THIS command. Any
// occurrence of review evidence, a `--review` flag or a review-comment URL,
// that is not an argument of a gated invocation the shell parse resolved is
// refused: the command carries evidence somewhere the hook cannot judge.
//
// What this does NOT cover, said plainly: evidence assembled at run time from
// pieces no parse can join (`--re$X`, a file written by an earlier call and
// run later with its URL read from a variable). Closing that needs the tool
// itself to check the ledger; here a non-static word in program position or
// behind a wrapper is refused when the command mentions the gate
// (dynexec.go), which is as far as the command text goes.

var evidenceURL = regexp.MustCompile(`#(?:issuecomment-|pullrequestreview-|discussion_r)[0-9]`)

// evidenceCount counts the review evidence in s, after quote removal.
func evidenceCount(s string) int {
	s = normalise(s)
	return strings.Count(s, "--review") + len(evidenceURL.FindAllStringIndex(s, -1))
}

// evidenceErr refuses a command whose review evidence is not all inside the
// arguments of the gated invocations invs. cs are the calls of the ONE parse
// that produced invs (parseCommand): the command is never parsed a second time
// here, so there is no second parse error to place, and a command that cannot be
// parsed was already refused by parseCommand before this is reached. When the
// command is too long to be judged parseCommand returns no calls, which counts
// no data evidence: such a command with evidence names a gate and is refused by
// parseCommand first.
func evidenceErr(command string, cs []call, invs []invocation) error {
	total := evidenceCount(command)
	// Cost only (equivalent to the `inside >= total` test below when total is
	// 0): most commands carry no evidence, and this skips the count of the calls.
	if total == 0 {
		return nil
	}
	inside, err := dataEvidence(cs)
	if err != nil {
		return err
	}
	for _, iv := range invs {
		parts := make([]string, len(iv.args))
		for i, w := range iv.args {
			parts[i] = w.text
		}
		inside += evidenceCount(strings.Join(parts, " "))
	}
	if inside >= total {
		return nil
	}
	return fmt.Errorf("the command carries review evidence (--review or a review-comment URL) outside the arguments of a plain ghmerge/ghrelease call (%d occurrence(s), %d inside): it may run the tool by a route no parse resolves (git alias, find -exec, a copy, awk/perl system, a here-document), so it is refused: run `ghmerge owner/repo N --review URL` on its own", total, inside)
}
