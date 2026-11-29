package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// step is one thing that happens in a fixture turn.
type step struct {
	text    string // an assistant text block
	command string // a Bash call ...
	output  string // ... and what it printed
}

func jsonl(t *testing.T, entries ...map[string]any) string {
	t.Helper()
	var b strings.Builder
	for _, e := range entries {
		line, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	return b.String()
}

// transcriptOf builds a transcript: an earlier turn, the user's last message,
// then the steps.
func transcriptOf(t *testing.T, steps ...step) string {
	t.Helper()
	es := []map[string]any{
		{"type": "user", "uuid": "u0", "message": map[string]any{"role": "user", "content": "earlier"}},
		{"type": "assistant", "uuid": "a0", "message": map[string]any{"role": "assistant",
			"content": []any{map[string]any{"type": "text", "text": "PR #1 is merged."}}}},
		{"type": "user", "uuid": "u1", "message": map[string]any{"role": "user", "content": "go on"}},
	}
	for i, s := range steps {
		id := fmt.Sprintf("toolu_%d", i)
		switch {
		case s.text != "":
			es = append(es, map[string]any{"type": "assistant", "uuid": fmt.Sprintf("a%d", i+1),
				"message": map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": s.text}}}})
		case s.command != "":
			es = append(es,
				map[string]any{"type": "assistant", "uuid": fmt.Sprintf("a%d", i+1),
					"message": map[string]any{"role": "assistant", "content": []any{
						map[string]any{"type": "tool_use", "id": id, "name": "Bash", "input": map[string]any{"command": s.command}}}}},
				map[string]any{"type": "user", "uuid": fmt.Sprintf("r%d", i+1),
					"message": map[string]any{"role": "user", "content": []any{
						map[string]any{"type": "tool_result", "tool_use_id": id, "content": s.output}}}})
		}
	}
	return jsonl(t, es...)
}

func judgeText(t *testing.T, content string) string {
	t.Helper()
	tt, sawUser, err := turnOf(strings.NewReader(content))
	if err != nil || !sawUser {
		t.Fatalf("turnOf: %v %v", sawUser, err)
	}
	return tt.judge()
}

func TestJudge(t *testing.T) {
	viewMerged := step{command: "gh pr view 12 -R go-x/y --json state", output: `{"state":"MERGED"}`}
	cases := []struct {
		name   string
		steps  []step
		refuse bool
		want   string // a substring of the reason
	}{
		{"claim + read MERGED", []step{viewMerged, {text: "PR #12 is merged."}}, false, ""},
		{"claim + read MERGED, number from output", []step{
			{command: "gh pr view --json number,state", output: `{"number":12,"state":"MERGED"}`},
			{text: "go-x/y#12 is merged."}}, false, ""},
		{"claim + read MERGED, jq", []step{
			{command: "gh pr view 12 --json state -q .state", output: "MERGED\n"},
			{text: "PR 12 is merged."}}, false, ""},
		{"claim + gh api merged true", []step{
			{command: "gh api repos/go-x/y/pulls/12", output: `{"number":12,"state":"closed","merged":true}`},
			{text: "go-x/y#12 is merged."}}, false, ""},
		{"claim + ghmerge", []step{
			{command: "ghmerge go-x/y 12", output: "merged\n"},
			{text: "PR #12 est fusionnée."}}, false, ""},
		{"claim + ghrelease already merged", []step{
			{command: "ghrelease go-x/y 12 v0.3.0", output: "go-x/y#12 is already merged\n"},
			{text: "#12 is merged and tagged."}}, false, ""},
		{"claim + read OPEN", []step{
			{command: "gh pr view 12 --json state", output: `{"state":"OPEN"}`},
			{text: "PR #12 is merged."}}, true, "OPEN"},
		{"OPEN then ghmerge: the later read wins", []step{
			{command: "gh pr view 12 --json state", output: `{"state":"OPEN"}`},
			{command: "ghmerge go-x/y 12", output: "merged\n"},
			{text: "PR #12 is merged."}}, false, ""},
		{"MERGED then reopened read", []step{
			viewMerged,
			{command: "gh pr view 12 --json state", output: `{"state":"OPEN"}`},
			{text: "PR #12 is merged."}}, true, "OPEN"},
		{"claim + read MERGED, jq array", []step{
			{command: `gh pr view 12 --repo go-x/y --json state,mergedAt -q '[.state,.mergedAt]'`, output: `["MERGED","2026-11-07T21:45:10Z"]`},
			{text: "wasmbox#12 is merged."}}, false, ""},
		{"a merge told as background is not judged", []step{
			{text: "PR #104 (merged) added the flag.\nThe tag is on the commit since #103 merged.\nzbk#464, which I merged, pins it."}}, false, ""},
		{"a ref far from the merge word is not judged", []step{
			{text: "PR #12 needs a rebase, and the other work is merged."}}, false, ""},
		{"merge word then ref", []step{{text: "Done: merged #12."}}, true, "no call of this turn read"},
		{"attributive merged #N still states a merge", []step{{text: "The merged #12 fixed it."}}, true, "no call of this turn read"},
		{"markdown link", []step{{text: "[desk#12](https://github.com/go-x/desk/pull/12), fusionnée."}}, true, "no call of this turn read"},
		{"claim with no read", []step{{text: "PR #12 is merged."}}, true, "no call of this turn read"},
		{"claim with no read, French", []step{{text: "La PR #12 a été fusionnée."}}, true, "no call of this turn read"},
		{"claim naming #12 while the turn read #13", []step{
			{command: "gh pr view 13 --json state", output: `{"state":"MERGED"}`},
			{text: "PR #12 is merged."}}, true, "#12"},
		{"weak read: the command names #12, the output ends on MERGED", []step{
			{command: "bash watch.sh pr 12", output: "state: OPEN -> MERGED 2026-07-03T05:24:07Z"},
			{text: "xfs #12 MERGED."}}, false, ""},
		{"weak read: the last state word is OPEN", []step{
			{command: "bash watch.sh pr 12", output: "MERGED 2026-07-03 then reopened: OPEN"},
			{text: "xfs #12 is merged."}}, true, "no call"},
		{"weak read: another number in the command", []step{
			{command: "bash watch.sh pr 13", output: "state: OPEN -> MERGED 2026-07-03T05:24:07Z"},
			{text: "xfs #12 is merged."}}, true, "no call"},
		{"weak read: the command printed the word itself", []step{
			{command: "echo 'MERGED' 12", output: "MERGED"},
			{text: "xfs #12 is merged."}}, true, "no call"},
		{"weak read never overrides a read of OPEN", []step{
			{command: "gh pr view 12 --json state", output: `{"state":"OPEN"}`},
			{command: "bash watch.sh pr 12", output: "-> MERGED"},
			{text: "PR #12 is merged."}}, true, "OPEN"},
		{"a loop's verdicts name the number", []step{
			{command: "bash loop.sh", output: "135 [MERGED] merged=2026-11-15T17:28:19Z\n"},
			{text: "gitsafe #135 est fusionnée"}}, false, ""},
		{"the merge API's answer under its number", []step{
			{command: "bash loop.sh", output: "go-crdt/collab#37: Pull Request successfully merged\n"},
			{text: "collab #37 est fusionnée"}}, false, ""},
		{"ghrelease's tag line", []step{
			{command: "go test . ; ghrelease x", output: "tagged v0.19.0 at 6bbc40dd, the merge commit of go-opentype/opentype#64\n"},
			{text: "opentype #64 fusionné"}}, false, ""},
		{"a merge the output did not name excuses one claim", []step{
			{command: "tail -n 6 saved.txt", output: "merged branch ci/x deleted waiting up to 30m0s\n"},
			{text: "PR #43 is merged."}}, false, ""},
		{"a merge the output did not name excuses only one claim", []step{
			{command: "tail -n 6 saved.txt", output: "merged branch ci/x deleted waiting up to 30m0s\n"},
			{text: "PR #43 is merged. PR #44 is merged."}}, true, "#44"},
		{"an unnamed merge never excuses a PR read as OPEN", []step{
			{command: "gh pr view 43 --json state", output: `{"state":"OPEN"}`},
			{command: "tail saved.txt", output: "merged branch ci/x deleted\n"},
			{text: "PR #43 is merged."}}, true, "OPEN"},
		{"wrong repo", []step{
			{command: "gh pr view 12 -R go-x/other --json state", output: `{"state":"MERGED"}`},
			{text: "go-x/y#12 is merged."}}, false, ""},
		{"prwait is not a read", []step{
			{command: "prwait -repo go-x/y 12", output: "PASS SUCCESS:3\nstate MERGED\n"},
			{text: "PR #12 is merged."}}, false, ""},
		{"an echo of MERGED is not a read", []step{
			{command: `echo '{"state":"MERGED"}'`, output: `{"state":"MERGED"}`},
			{text: "PR #12 is merged."}}, true, "no call"},
		{"a read before the user's last message does not count", nil, true, ""},
		{"zero evidence: calls name another PR only", []step{
			{command: "gh pr view 13 -R go-x/y --json state", output: `{"state":"MERGED"}`},
			{text: "PR #12 is merged."}}, true, "#12"},
		{"anonymous merge beside a call naming another number", []step{
			{command: "gh pr checks 7", output: "merged branch x deleted"},
			{text: "PR #5 is merged."}}, false, ""},
		{"anonymous dated MERGED, command echoed the word", []step{
			{command: "echo MERGED; gh pr checks 7", output: "MERGED 2026-01-01"},
			{text: "PR #5 is merged."}}, false, ""},
		{"prwait output cannot turn an OPEN read into MERGED", []step{
			{command: "gh pr view 20 --json state", output: `{"state":"OPEN"}`},
			{command: "prwait -repo a/b 20", output: "MERGED #20\n"},
			{text: "PR #20 merged"}}, true, "OPEN"},
		{"gh api with unparseable output reads nothing", []step{
			{command: "gh api repos/a/b/pulls/9", output: "garbage"},
			{text: "PR #9 is merged."}}, false, ""},
		{"zero evidence: no call at all", []step{{text: "PR #12 is merged."}}, true, "#12"},
		{"zero evidence: number as argument of a PR tool", []step{
			{command: "ghpr go-x/y 12 ready", output: "ok"},
			{text: "PR #12 is merged."}}, false, ""},
		{"zero evidence: pulls/N in an output", []step{
			{command: "cat /x/log", output: "repos/go-x/y/pulls/12 done"},
			{text: "PR #12 is merged."}}, false, ""},
		{"OPEN read then a merge command naming the number", []step{
			{command: "gh pr view 12 --json state", output: `{"state":"OPEN"}`},
			{command: "gh pr merge 12 --squash", output: ""},
			{text: "PR #12 is merged."}}, false, ""},
		{"no number, exactly one merged read", []step{viewMerged, {text: "C'est fusionné."}}, false, ""},
		{"scope: a claim naming no PR is not judged", []step{{text: "It is merged."}}, false, ""},
		{"scope: a claim naming no PR is not judged, two reads", []step{
			viewMerged,
			{command: "gh pr view 13 --json state", output: `{"state":"MERGED"}`},
			{text: "It is merged."}}, false, ""},
		{"not merged yet", []step{{text: "PR #12 is not merged yet."}}, false, ""},
		{"pas encore fusionnée", []step{{text: "La PR #12 n'est pas encore fusionnée."}}, false, ""},
		{"future", []step{{text: "PR #12 sera fusionnée après la CI."}}, false, ""},
		{"condition", []step{{text: "Once PR #12 is merged, I tag."}}, false, ""},
		{"question", []step{{text: "Is PR #12 merged?"}}, false, ""},
		{"quoted", []step{{text: `The gate refuses "PR #12 is merged" with no read.`}}, false, ""},
		{"code span", []step{{text: "It greps for `PR #12 merged` in the log."}}, false, ""},
		{"fenced code", []step{{text: "Output:\n```\nPR #12 merged\n```\nDone."}}, false, ""},
		{"block quote", []step{{text: "> PR #12 merged\nThat is what it said."}}, false, ""},
		{"adjective", []step{{text: "The merged result is in out.txt."}}, false, ""},
		{"git flag", []step{{text: "I ran git branch --merged on it."}}, false, ""},
		{"closes an issue is not the claimed PR", []step{
			viewMerged,
			{text: "PR #12 is merged, closes #5."}}, false, ""},
		{"no claim at all", []step{{text: "PR #12 is green."}}, false, ""},
		{"merged in an earlier text of the turn", []step{
			{text: "PR #12 is merged."},
			{command: "ls", output: "x"},
			{text: "Now the tag."}}, true, "no call"},
		{"MERGED in capitals", []step{{text: "PR #12: MERGED"}}, true, "no call"},
		{"squash-merged", []step{{text: "Squash-merged PR #12."}}, true, "no call"},
		{"repo#N without owner is named", []step{{text: "docs#21 is merged, and the page is up."}}, true, "no call"},
		{"repo#N read as merged", []step{viewMerged, {text: "dashboard#12 is merged."}}, false, ""},
		{"plural claim carried by two merged reads", []step{
			viewMerged,
			{command: "gh pr view 13 --json state", output: `{"state":"MERGED"}`},
			{text: "All three are merged"}}, false, ""},
		{"plural claim but one read is open", []step{
			viewMerged,
			{command: "gh pr view 14 --json state", output: `{"state":"MERGED"}`},
			{command: "gh pr view 13 --json state", output: `{"state":"OPEN"}`},
			{text: "All three merged"}}, false, ""},
		{"a named plural claim with one read open is refused", []step{
			viewMerged,
			{command: "gh pr view 13 --json state", output: `{"state":"OPEN"}`},
			{text: "PR #12 and PR #13 are merged"}}, true, "OPEN"},
		{"merged something that is not a pull request", []step{
			{text: "The coverage agent's tests are merged into the base branch"}}, false, ""},
		{"a bare Merged names no PR: not judged", []step{{text: "Merged"}}, false, ""},
		{"another worker merged a change, not a PR claim", []step{{text: "La PR est en conflit : l'autre chantier a fusionné une modif du README"}}, false, ""},
		{"code already merged is attributive", []step{{text: "Une affirmation fausse dans mon propre code déjà fusionné, PR"}}, false, ""},
		{"before a PR is merged is a future", []step{{text: "it will send screenshots before bridge#104 is merged"}}, false, ""},
		{"one merged PR is attributive", []step{{text: "I'll check one merged PR from each report"}}, false, ""},
		{"view with a jq expression holding spaces and quotes", []step{
			{command: "gh pr view 28 --repo go-tex/engine --json state,mergedAt -q '.state+\" \"+(.mergedAt//\"pending\")' 2>/dev/null", output: "MERGED 2026-08-18T08:21:56Z\n"},
			{text: "PR #28 MERGED"}}, false, ""},
		{"history with a date and a commit", []step{{text: "PR #61 merged on 11-23 as 644d0aa"}}, false, ""},
		{"history with an ISO date", []step{{text: "PR #61 was merged 2026-10-19, three weeks later"}}, false, ""},
		{"history with a commit after as", []step{{text: "PR #61 is merged as 644d0aa"}}, false, ""},
		{"a stamp before the claim is not history", []step{{text: "**[2026-11-23 00:21 CET]** PR #61 is merged"}}, true, "#61"},
		{"a bare short sha is still a claim", []step{{text: "#379 mergé (5bbac9b)"}}, true, "#379"},
		{"no PRs merged", []step{{text: "No PRs have been opened or merged yet"}}, false, ""},
		{"history with a commit in parentheses", []step{{text: "#373 mergé (63d3d8e)"}}, false, ""},
		{"a pr list after another command's output", []step{
			{command: "git ls-remote x v1; gh pr list -R a/b --state all --json number,state", output: "7ef9c5f refs/tags/v1\n[{\"number\":158,\"state\":\"MERGED\"}] [{\"number\":53,\"state\":\"MERGED\"}]"},
			{text: "#158 est fusionnée et #53 aussi"}}, false, ""},
		{"a loop header and verdict", []step{
			{command: "tail -3 log", output: "=== #49 === FUSIONNÉE au tour 2\n"},
			{text: "#49 fusionnée"}}, false, ""},
		{"a rule about when a PR is merged", []step{{text: "Une PR n'est fusionnée qu'après des tests verts"}}, false, ""},
		{"git auto-merge is not a PR merge", []step{{text: "Only primitives.go conflicts (the driver files auto-merged the cases)"}}, false, ""},
		{"a general statement about everything merged", []step{{text: "Everything merged through a squash PR is fine"}}, false, ""},
		{"ghmerge with the number alone", []step{
			{command: "ghmerge 309 > out.txt; cat out.txt", output: "go-x/y#309: 6 check(s), 0 status(es), all green\nmerged\nbranch b deleted\n"},
			{text: "PR #309 is merged."}}, false, ""},
		{"ghmerge number alone, other number claimed", []step{
			{command: "ghmerge 309", output: "go-x/y#309: 6 check(s), 0 status(es), all green\nmerged\n"},
			{text: "PR #310 is merged."}}, true, "#310"},
		{"state=MERGED key-value read", []step{
			{command: "gh pr view 7790 -R a/b --json state --jq '\"state=\\(.state)\"'", output: "state=MERGED\n"},
			{text: "#7790 est FUSIONNÉE"}}, false, ""},
		{"unnamed sentence, the reply names a PR the turn read as merged", []step{
			{command: "ghmerge go-x/y 61", output: "merged\n"},
			{text: "Override merged. The log is in PR #61."}}, false, ""},
		{"unnamed sentence, the reply names a PR the turn read as open", []step{
			viewMerged,
			{command: "gh pr view 13 --json state", output: `{"state":"OPEN"}`},
			{text: "Override merged. The log is in PR #13."}}, false, ""},
		{"only the merged PR is claimed, not the open one", []step{
			viewMerged,
			{text: "Total: eleven merged, #910 open, #12 merged"}}, false, ""},
		{"open PR beside a merge word is not claimed", []step{{text: "Four merged, and #910 open"}}, false, ""},
		{"closed without being merged", []step{{text: "#25 est fermée sans être fusionnée"}}, false, ""},
		{"merge by PUT api is a read", []step{
			{command: "gh api -X PUT repos/a/b/pulls/420/merge -f merge_method=squash", output: `{"merged":true,"message":"Pull Request successfully merged"}`},
			{text: "#420 mergé"}}, false, ""},
		{"merge by PUT api shaped by jq (French)", []step{
			{command: "gh api -X PUT repos/a/b/pulls/133/merge --jq '\"fusionné=\\(.merged)\"'", output: "fusionné=true Pull Request successfully merged"},
			{text: "PR #133 fusionnée"}}, false, ""},
		{"PUT api jq answer false is no read", []step{
			{command: "gh api -X PUT repos/a/b/pulls/133/merge --jq '\"fusionné=\\(.merged)\"'", output: "fusionné=false"},
			{text: "PR #133 fusionnée"}}, false, ""}, // zero-evidence: the call names #133
		{"output text MERGED owner/repo#N", []step{
			{command: "cat /x/log.txt", output: "MERGED go-simd/base64#2 (4 encodings)\n"},
			{text: "go-simd #2 merged"}}, false, ""},
		{"output text MERGED owner/repo#N names another PR", []step{
			{command: "cat /x/log.txt", output: "MERGED go-simd/base64#3 (x)\n"},
			{text: "go-simd #2 merged"}}, true, "#2"},
		{"ghmerge output is a read", []step{
			{command: "ghmerge go-tex/engine 271 2>&1 | tail -6", output: "go-tex/engine#271: 18 check(s), all green\nmerged branch x deleted\n"},
			{text: "#271 fusionné"}}, false, ""},
		{"ghmerge output on one line is a read", []step{
			{command: "cat /x/m271", output: "go-tex/engine#271: 18 check(s), all green merged branch x deleted\n"},
			{text: "#271 fusionné"}}, false, ""},
		{"gh api object after a timestamp is a read", []step{
			{command: "date; gh api repos/o/r/pulls/213 --jq '{merged:.merged}'", output: "09:07:52 {\"mergeable\":null,\"merged\":true,\"state\":\"closed\"}\n"},
			{text: "#213 merged"}}, false, ""},
		{"merged issue line of ghmerge is a read", []step{
			{command: "ghmerge o/r 55", output: "o/r#55: 10 check(s), 0 status(es), all green\nmerged issue o/r#51 closed by GitHub\nbranch x deleted\n"},
			{text: "#55 est fusionné"}}, false, ""},
		{"merged issue line names no other PR", []step{
			{command: "ghmerge o/r 55", output: "o/r#55: 10 check(s), 0 status(es), all green\nmerged issue o/r#51 closed by GitHub\n"},
			{text: "#51 est fusionné"}}, false, ""},
		{"checker verdict fusionnée is a read", []step{
			{command: "check o/r 45", output: "o/r#45: pass=14 fail=0 fusionnée\n"},
			{text: "desk#45 fusionnée"}}, false, ""},
		{"was already merged is a read", []step{
			{command: "gh pr merge 101 --squash", output: "! Pull request go-tex/engine#101 was already merged\n"},
			{text: "PR #101 fusionnée"}}, false, ""},
		{"was already merged names another PR", []step{
			{command: "gh pr merge 101 --squash", output: "! Pull request go-tex/engine#101 was already merged\n"},
			{text: "PR #102 fusionnée"}}, true, "#102"},
		{"fusionnée echo in output is a read", []step{
			{command: "cat /x/log", output: "bk#73 fusionnée\n"},
			{text: "bk#73 fusionnée"}}, false, ""},
		{"glued MERGED117 is a read", []step{
			{command: "cat /x/log", output: "Deleted branch x\nMERGED117 + cleaned\n"},
			{text: "#117 is merged"}}, false, ""},
		{"state on the next line is a read", []step{
			{command: "cat /tmp/pr119_merge", output: "#119 CI: completed/success\nstate=MERGED\n"},
			{text: "#119 merged"}}, false, ""},
		{"ghmerge output with merged and branch on two lines is a read", []step{
			{command: "cat /x/ft237.txt", output: "go-fleettools/fleettools#237: 6 check(s), 0 status(es), all green\nmerged\nbranch cli/x deleted\n"},
			{text: "#237 fusionné"}}, false, ""},
		{"ghmerge header then another PR header is no read of the first", []step{
			{command: "ghmerge a/b 1; ghmerge a/b 2", output: "a/b#1: 2 check(s), all green\na/b#2: 2 check(s), all green\nmerged branch x deleted\n"},
			{text: "a/b#1 fusionné"}}, false, ""},
		{"ghmerge output of another repo is no read", []step{
			{command: "ghmerge go-tex/docs 271", output: "go-tex/docs#271: 18 check(s), all green merged branch x deleted\n"},
			{text: "go-tex/engine#271 fusionné"}}, false, ""},
		{"ghmerge refusal is no read", []step{
			{command: "ghmerge go-tex/engine 271", output: "go-tex/engine#271: 6 pass 6 pending ghmerge: refusing to merge\n"},
			{text: "#271 fusionné"}}, false, ""},
		{"upper-case MERGED state after the number", []step{
			{command: "cat /x/pr119", output: "09:50:53 #119 CI: completed/success state=MERGED\n"},
			{text: "#119 merged"}}, false, ""},
		{"upper-case MERGED of another number", []step{
			{command: "cat /x/pr119", output: "#118 CI: state=MERGED\n"},
			{text: "#119 merged"}}, true, "#119"},
		{"MERGEABLE is not MERGED", []step{
			{command: "cat /x/pr119", output: "#119 CI: state=MERGEABLE\n"},
			{text: "#119 merged"}}, false, ""},
		{"upper-case MERGED #N inside a line", []step{
			{command: "cat /x/w", output: "13:48 #521: 0 fail, 0 pending MERGED #521 done\n"},
			{text: "#521 mergé"}}, false, ""},
		{"upper-case MERGED #N of another number", []step{
			{command: "cat /x/w", output: "0 pending MERGED #520 done\n"},
			{text: "#521 mergé"}}, true, "#521"},
		{"poller line CLEAN merged", []step{
			{command: "cat /x/poll", output: "== live PR states == #100: CLEAN merged; main=1d6de87\n"},
			{text: "#100 merged"}}, false, ""},
		{"poller line without merged", []step{
			{command: "cat /x/poll", output: "#100: CLEAN open; main=1d6de87\n"},
			{text: "#100 merged"}}, false, ""},
		{"pulls loop merged=true", []step{
			{command: "for p in a/pulls/23; do echo $p; done", output: "pkgx/pulls/23 merged=true\n"},
			{text: "pkgx#23 fusionnée"}}, false, ""},
		{"pulls loop merged=false", []step{
			{command: "for p in a/pulls/23; do echo $p; done", output: "pkgx/pulls/23 merged=false\n"},
			{text: "pkgx#23 fusionnée"}}, false, ""},
		{"temporal after is not a report", []step{{text: "a crash that came up after #36 merged"}}, false, ""},
		{"already merged is context", []step{{text: "#423 déjà mergé, et #12 is already merged"}}, false, ""},
		{"closed rather than merged", []step{{text: "packages#142 fermée plutôt que fusionnée"}}, false, ""},
		{"checking whether", []step{{text: "I'm checking whether a peer merged #401 meanwhile"}}, false, ""},
		{"a date after PR is not a PR", []step{{text: "Upstream merged a PR 2026-07-18 and more"}}, false, ""},
		{"a future with finira par", []step{{text: "packages#296 finira par être fusionné"}}, false, ""},
		{"a hedge with may", []step{{text: "peer sessions may have merged, which would re-sync #329"}}, false, ""},
		{"a branch merging main is not a PR merge", []step{{text: "#326 merged current main in (clean)"}}, false, ""},
		{"output text MERGED #N read from a file", []step{
			{command: "tail -2 /x/log.txt", output: "MERGED zfs #20\n"},
			{text: "zfs #20 merged"}}, false, ""},
		{"output text names another PR", []step{
			{command: "tail -2 /x/log.txt", output: "MERGED zfs #21\n"},
			{text: "zfs #20 merged"}}, true, "#20"},
		{"output the command itself echoed is no read", []step{
			{command: "echo 'MERGED #20'", output: "MERGED #20\n"},
			{text: "PR #20 merged"}}, false, ""},
		{"prwait output is no read", []step{
			{command: "prwait -repo a/b 20", output: "MERGED #20\n"},
			{text: "PR #20 merged"}}, false, ""},
		{"ghget merged_at timestamp after a note line", []step{
			{command: "ghget repos/a/b/pulls/65 --field merged_at", output: "note: STALE -- v1 is 1 commit behind\n2026-11-28T19:44:00Z\n"},
			{text: "#65 is merged"}}, false, ""},
		{"a count before the participle is attributive", []step{{text: "all 3 merged PRs are green on main"}}, false, ""},
		{"open or merged is not a report", []step{{text: "Cinq PR ouvertes ou fusionnées aujourd'hui"}}, false, ""},
		{"view output led by the state", []step{
			{command: "gh pr view 28 --json state,mergedAt --jq '.state+\" \"+.mergedAt'", output: "MERGED 2026-08-18T08:21:56Z\n"},
			{text: "PR #28 merged"}}, false, ""},
		{"nothing merged", []step{{text: "Rien n'a donc été fusionné ni tagué"}}, false, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			steps := c.steps
			var content string
			if c.name == "a read before the user's last message does not count" {
				content = jsonl(t,
					map[string]any{"type": "user", "uuid": "u0", "message": map[string]any{"role": "user", "content": "first"}},
					map[string]any{"type": "assistant", "uuid": "a0", "message": map[string]any{"role": "assistant", "content": []any{
						map[string]any{"type": "tool_use", "id": "t0", "name": "Bash", "input": map[string]any{"command": "gh pr view 12 --json state"}}}}},
					map[string]any{"type": "user", "uuid": "r0", "message": map[string]any{"role": "user", "content": []any{
						map[string]any{"type": "tool_result", "tool_use_id": "t0", "content": `{"state":"MERGED"}`}}}},
					map[string]any{"type": "user", "uuid": "u1", "message": map[string]any{"role": "user", "content": "and now?"}},
					map[string]any{"type": "assistant", "uuid": "a1", "message": map[string]any{"role": "assistant", "content": []any{
						map[string]any{"type": "text", "text": "PR #12 is merged."}}}})
			} else {
				content = transcriptOf(t, steps...)
			}
			got := judgeText(t, content)
			if (got != "") != c.refuse {
				t.Fatalf("refused=%v, want %v\nreason: %s", got != "", c.refuse, got)
			}
			if c.want != "" && !strings.Contains(got, c.want) {
				t.Fatalf("reason lacks %q:\n%s", c.want, got)
			}
		})
	}
}

func TestSubagentAndAPIErrorAreNotTheSessionsReply(t *testing.T) {
	content := jsonl(t,
		map[string]any{"type": "user", "uuid": "u1", "message": map[string]any{"role": "user", "content": "go"}},
		map[string]any{"type": "assistant", "uuid": "a1", "isSidechain": true, "message": map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "text", "text": "PR #12 is merged."}}}},
		map[string]any{"type": "assistant", "uuid": "a2", "isApiErrorMessage": true, "message": map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "text", "text": "PR #12 is merged. You've hit your limit"}}}},
		map[string]any{"type": "assistant", "uuid": "a3", "message": map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "text", "text": "Working on it."}}}})
	if got := judgeText(t, content); got != "" {
		t.Fatalf("refused a reply the session did not write: %s", got)
	}
}

func hook(t *testing.T, dir, session, transcript string, active bool, agent string) (stdout, stderr string) {
	t.Helper()
	stateDir = func() (string, error) { return filepath.Join(dir, "state"), nil }
	p, _ := json.Marshal(map[string]any{"session_id": session, "transcript_path": transcript, "stop_hook_active": active, "agent_id": agent})
	var out, errb bytes.Buffer
	c := RootCmd()
	c.SetIn(bytes.NewReader(p))
	c.SetOut(&out)
	c.SetErr(&errb)
	c.SetArgs([]string{"--hook"})
	if err := c.Execute(); err != nil {
		t.Fatalf("hook: %v", err)
	}
	return out.String(), errb.String()
}

func TestHookProtocol(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.jsonl")
	good := filepath.Join(dir, "good.jsonl")
	if err := os.WriteFile(bad, []byte(transcriptOf(t, step{text: "PR #12 is merged."})), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(good, []byte(transcriptOf(t,
		step{command: "gh pr view 12 --json state", output: `{"state":"MERGED"}`},
		step{text: "PR #12 is merged."})), 0o600); err != nil {
		t.Fatal(err)
	}

	if out, _ := hook(t, dir, "s1", good, false, ""); strings.TrimSpace(out) != "{}" {
		t.Fatalf("a read claim must be allowed, got %s", out)
	}
	out, _ := hook(t, dir, "s1", bad, false, "")
	if !strings.Contains(out, `"decision":"block"`) {
		t.Fatalf("an unread claim must be blocked, got %s", out)
	}
	// Once per reply.
	if out, errs := hook(t, dir, "s1", bad, false, ""); strings.TrimSpace(out) != "{}" || !strings.Contains(errs, "already refused") {
		t.Fatalf("a reply is refused once: %s / %s", out, errs)
	}
	// A Stop that follows a block stands down.
	if out, _ := hook(t, dir, "s2", bad, true, ""); strings.TrimSpace(out) != "{}" {
		t.Fatalf("stop_hook_active must allow, got %s", out)
	}
	// A subagent's payload, no session to count in, an unreadable transcript.
	if out, _ := hook(t, dir, "s3", bad, false, "agent-1"); strings.TrimSpace(out) != "{}" {
		t.Fatalf("a subagent payload must allow, got %s", out)
	}
	if out, _ := hook(t, dir, "", bad, false, ""); strings.TrimSpace(out) != "{}" {
		t.Fatalf("no session id must allow, got %s", out)
	}
	if out, _ := hook(t, dir, "s4", filepath.Join(dir, "absent.jsonl"), false, ""); strings.TrimSpace(out) != "{}" {
		t.Fatalf("an unreadable transcript must allow, got %s", out)
	}
}

func TestHookModeFromRawArgv(t *testing.T) {
	for _, c := range []struct {
		args []string
		want bool
	}{
		{[]string{"--hook"}, true},
		{[]string{"--hook=yes"}, true}, // unparseable still means hook
		{[]string{"--hook=true", "--bogus"}, true},
		{[]string{"--hook=false"}, false},
		{[]string{"--transcript", "x"}, false},
	} {
		if got := hookMode(c.args); got != c.want {
			t.Errorf("hookMode(%v) = %v, want %v", c.args, got, c.want)
		}
	}
	// A malformed flag under --hook answers {} and exits normally.
	var out, errb bytes.Buffer
	serve([]string{"--hook", "--bogus"}, &out, &errb, func() { t.Fatal("plain mode") })
	if strings.TrimSpace(out.String()) != "{}" {
		t.Fatalf("got %q", out.String())
	}
}

func TestTranscriptMode(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.jsonl")
	if err := os.WriteFile(bad, []byte(transcriptOf(t, step{text: "PR #12 is merged."})), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	c := RootCmd()
	c.SetOut(&out)
	c.SetErr(&out)
	c.SetArgs([]string{"--transcript", bad})
	if err := c.Execute(); err == nil || !strings.Contains(out.String(), "#12") {
		t.Fatalf("want a refusal naming #12, got err=%v out=%s", err, out.String())
	}
}

func TestSweepBadPatternIsNamedNotMistakenForEmpty(t *testing.T) {
	var out bytes.Buffer
	c := RootCmd()
	c.SetOut(&out)
	c.SetErr(&out)
	c.SetArgs([]string{"--sweep", "[", "--last", "1"})
	err := c.Execute()
	if err == nil || !strings.Contains(err.Error(), "syntax error in pattern") {
		t.Fatalf("want the glob error, got %v", err)
	}
}

func TestLargeTranscriptTailIsCutOnALine(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "big.jsonl")
	filler := strings.Repeat(`{"type":"system","x":"`+strings.Repeat("a", 1000)+`"}`+"\n", 40000) // ~40 MB
	body := filler + transcriptOf(t, step{text: "PR #12 is merged."})
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	// The user's turn is in the window, so the verdict is the same as for a small file.
	tt, err := lastTurnOfFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if tt.judge() == "" {
		t.Fatal("an unread claim at the end of a large transcript was allowed")
	}
}
