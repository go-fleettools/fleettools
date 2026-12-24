package main

import (
	"encoding/json"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// read is one observation, in a tool result of the turn, of a pull request's
// state: MERGED, OPEN or CLOSED.
type read struct {
	ref   ref
	state string
	via   string
}

// call is a Bash tool call of the turn and what it printed.
type call struct {
	command string
	output  string
}

// readsOf returns what a call observed. ⛔ The COMMAND decides whether the
// output is about a pull request at all (a `gh pr view`, a `gh api …/pulls/N`,
// `ghmerge`, `ghrelease`), and the OUTPUT decides what it said. A
// `"state":"MERGED"` echoed by anything else is not a read, and `prwait` is
// not a read of the merge state however many times it prints "MERGED".
func readsOf(c call) []read {
	f := strings.Fields(c.command)
	var out []read
	for i, w := range f {
		switch path.Base(trimQuotes(w)) {
		case "gh":
			if i+2 < len(f) && f[i+1] == "pr" && (f[i+2] == "view" || f[i+2] == "list") {
				args := segment(f[i+3:])
				if f[i+2] == "view" {
					out = append(out, viewRead(args, c.output)...)
				} else {
					out = append(out, listRead(args, c.output)...)
				}
			} else if i+1 < len(f) && f[i+1] == "api" {
				out = append(out, apiRead(segment(f[i+2:]), c.output)...)
			}
		case "ghget":
			out = append(out, ghgetRead(segment(f[i+1:]), c.output, len(ghgetCallRe.FindAllString(c.command, -1)) == 1)...)
		case "ghmerge", "ghrelease":
			out = append(out, mergeToolRead(path.Base(trimQuotes(w)), segment(f[i+1:]), c.output)...)
		}
	}
	return append(out, textRead(c)...)
}

// textMergedRes: a line of a tool's output that names a pull request and says
// it is merged ("MERGED #61", "MERGED zfs #20", "repo#103 is already merged").
// It is evidence read from the output, so it is refused when the command only
// echoed the same words, and when the command is prwait (not a merge read).
var textMergedRes = []*regexp.Regexp{
	regexp.MustCompile(`(?mi)^\W*merged\W+(?:[A-Za-z0-9._/-]+\s+)?(?:[A-Za-z0-9._-]+/[A-Za-z0-9._-]+)?#(\d+)\b`),
	regexp.MustCompile(`(?mi)#(\d+)\s*(?:->|=>|:)\s*merged\b`),
	regexp.MustCompile(`(?mi)#(\d+) (?:is|was) (?:already )?merged\b`),
	// the Frenchmen's own output: "bk#73 fusionnée", "PR#63 mergé".
	regexp.MustCompile(`(?mi)#(\d+) (?:fusionnée?|mergée?)\b`),
	// a checker loop's verdict: "go-xrkit/desk#45: pass=14 fail=0 fusionnée".
	regexp.MustCompile(`(?mi)#(\d+): [^\n]{0,40}\bfusionnée\s*$`),
	// a loop's own header and verdict: "=== #49 === FUSIONNÉE au tour 2".
	regexp.MustCompile(`(?mi)#(\d+) =+ (?:fusionnée?|merged)\b`),
	// a glued echo: "MERGED117 + cleaned".
	regexp.MustCompile(`\bMERGED_?(\d+)\b`),
	// GitHub's own upper-case state, a few words after the number:
	// "#119 CI: completed/success state=MERGED", "tray #9 MERGED 2026-08-30".
	regexp.MustCompile(`#(\d+)\b[^#]{0,60}\bMERGED\b`),
	// the same upper-case word in the middle of a line: "0 pending MERGED #521".
	regexp.MustCompile(`\bMERGED\s+(?:[A-Za-z0-9._/-]+\s+)?#(\d+)\b`),
	// a poller's line: "#100: CLEAN merged; main=1d6de87".
	regexp.MustCompile(`#(\d+): [A-Z/]+ merged\b`),
	// a loop over the REST pulls: "pkgx/pulls/23 merged=true".
	regexp.MustCompile(`(?m)\bpulls?/(\d+)\s+merged=true\b`),
	// the merge commit itself: "Merge pull request #2 from wasmdesk/brand".
	regexp.MustCompile(`(?m)\bMerge pull request #(\d+) from\b`),
	// a loop's own verdicts: "135 [MERGED] merged=2026-11-15", "PR#505 merged=true",
	// "#586 merged 2026-09-06 21:07".
	regexp.MustCompile(`(?m)(?:^|\s)#?(\d+) \[MERGED\]`),
	regexp.MustCompile(`(?m)\bPR#?(\d+) merged=true\b`),
	regexp.MustCompile(`(?m)#(\d+) merged \d{4}-\d{2}-\d{2}`),
	// the merge API's own answer, named by the loop that printed it:
	// "go-crdt/collab#37: Pull Request successfully merged" and
	// "Pull Request successfully merged 6f46e2c <subject> (#46)".
	regexp.MustCompile(`(?m)#(\d+): Pull Request successfully merged`),
	regexp.MustCompile(`(?m)successfully merged [0-9a-f]{7,40} [^\n]*\(#(\d+)\)`),
	// ghrelease's tag line: "tagged v0.19.0 at 6bbc40dd, the merge commit of go-opentype/opentype#64".
	regexp.MustCompile(`(?m)\bthe merge commit of [A-Za-z0-9._-]+/[A-Za-z0-9._-]+#(\d+)\b`),
}

var (
	// a number the command itself names as a pull request.
	cmdNumberRe = regexp.MustCompile(`#(\d+)\b|\bpulls?/(\d+)\b|\b(?:pr|view|merge|ghmerge|ghrelease|checks)\s+(?:[A-Za-z0-9._-]+/[A-Za-z0-9._-]+\s+)?(\d+)\b`)
	// words in an output that say a pull request got merged, and GitHub's state words.
	weakMergedRe = regexp.MustCompile(`\bMERGED\b|\bmerged=true\b|"merged":\s*true|Pull Request successfully merged`)
	stateWordRe  = regexp.MustCompile(`\b(MERGED|OPEN|CLOSED)\b`)
)

// anonymousMergeRes: output that shows a merge happened without saying which
// pull request ("merged branch x deleted", "Deleted branch x", the merge API's
// "Pull Request successfully merged", ghmerge's "merged (o/r#N: 2 check(s)",
// "merged (merge-commit)", "MERGED 2026-09-08").
var anonymousMergeRes = []*regexp.Regexp{
	regexp.MustCompile(`\bmerged branch \S+ deleted`),
	regexp.MustCompile(`\bDeleted branch \S+`),
	regexp.MustCompile(`Pull Request successfully merged`),
	regexp.MustCompile(`\bmerged \([^)]*check\(s\)`),
	regexp.MustCompile(`\bmerged \((?:merge-commit|squash|rebase)\)`),
	regexp.MustCompile(`\bMERGED \d{4}-\d{2}-\d{2}`),
}

// anonymousMerge: the call is no read of any pull request, its output shows a
// merge, and the command did not print the words itself. One such event
// excuses ONE claim no call read by number (see judge).
func anonymousMerge(c call) bool {
	if strings.Contains(c.command, "prwait") || len(readsOf(c)) > 0 || len(weakReadsOf(c)) > 0 {
		return false
	}
	if w := stateWordRe.FindAllString(c.output, -1); len(w) > 0 && w[len(w)-1] != "MERGED" {
		return false
	}
	for _, re := range anonymousMergeRes {
		if m := re.FindString(c.output); m != "" && !strings.Contains(c.command, m) {
			return true
		}
	}
	return false
}

// weakReadsOf is the fallback for a call whose output says MERGED (upper case,
// merged=true, "successfully merged") without naming the pull request: the
// number is the one the COMMAND names, and the LAST state word of the output
// must be MERGED ("OPEN … -> MERGED" is a merge, "MERGED … OPEN" is not). It
// is used only for a pull request no other call read, and never when the
// command printed the words itself or is prwait.
func weakReadsOf(c call) []read {
	if strings.Contains(c.command, "prwait") || !weakMergedRe.MatchString(c.output) {
		return nil
	}
	for _, m := range weakMergedRe.FindAllString(c.output, -1) {
		if strings.Contains(c.command, m) {
			return nil
		}
	}
	if w := stateWordRe.FindAllString(c.output, -1); len(w) > 0 && w[len(w)-1] != "MERGED" {
		return nil
	}
	var out []read
	for _, m := range cmdNumberRe.FindAllStringSubmatch(c.command, -1) {
		for _, g := range m[1:] {
			if n := atoi(g); n > 0 {
				out = append(out, read{ref{"", n}, "MERGED", "tool output naming it in the command"})
			}
		}
	}
	return out
}

// ghmergeDoneRe: what ghmerge and ghrelease print once they have merged:
// "go-tex/engine#271: 18 check(s), all green" and, on the next line,
// "merged branch x deleted".
var ghmergeDoneRe = regexp.MustCompile(`(?m)([A-Za-z0-9._-]+/[A-Za-z0-9._-]+)#(\d+): [^\n]*\s*merged\s+(?:branch|issue)\b`)

var putMergeRe = regexp.MustCompile(`pulls/(\d+)/merge`)

// mergedTrueRe: the PUT answer, raw ({"merged":true}) or shaped by --jq
// ("merged=true", "fusionné=true").
var mergedTrueRe = regexp.MustCompile(`(?i)"merged":\s*true|\b(?:merged|fusionné)=true\b`)

func textRead(c call) []read {
	if strings.Contains(c.command, "prwait") {
		return nil
	}
	var out []read
	// `gh api -X PUT repos/o/r/pulls/N/merge` answers {"merged":true,...}.
	if m := putMergeRe.FindStringSubmatch(c.command); m != nil && mergedTrueRe.MatchString(c.output) {
		out = append(out, read{ref{"", atoi(m[1])}, "MERGED", "api merge"})
	}
	for _, re := range textMergedRes {
		for _, m := range re.FindAllStringSubmatch(c.output, -1) {
			if strings.Contains(c.command, m[0]) {
				continue // the command printed it: not an observation
			}
			// ghmerge's "merged issue o/r#51 closed by GitHub" names the issue it closed.
			if l := strings.ToLower(strings.TrimLeft(m[0], " \t\n-*:>")); strings.HasPrefix(l, "merged issue") {
				continue
			}
			out = append(out, read{ref{"", atoi(m[1])}, "MERGED", "tool output"})
		}
	}
	for _, m := range ghmergeDoneRe.FindAllStringSubmatch(c.output, -1) {
		out = append(out, read{ref{m[1], atoi(m[2])}, "MERGED", "ghmerge output"})
	}
	return out
}

// segment cuts the arguments of one command at the first shell control token.
func segment(f []string) []string {
	for i, w := range f {
		switch w {
		case "&&", "||", ";", "|", "&":
			return f[:i]
		}
	}
	return f
}

func trimQuotes(s string) string { return strings.Trim(s, `'"`) }

var (
	repoTokRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*/[A-Za-z0-9._-]+$`)
	pullURLRe = regexp.MustCompile(`^https?://[^/]+/([^/]+/[^/]+)/pull/(\d+)`)
	// The flags of `gh pr view|list` that take a separate value, so that value
	// is not mistaken for the pull request.
	valueFlag = map[string]bool{"-R": true, "--repo": true, "--json": true, "-q": true, "--jq": true,
		"-t": true, "--template": true, "-B": true, "--base": true, "-H": true, "--head": true,
		"-s": true, "--state": true, "-L": true, "--limit": true, "-S": true, "--search": true,
		"-a": true, "--author": true, "-l": true, "--label": true, "-A": true, "--assignee": true}
)

// repoFlag returns the -R/--repo value of an argument list.
func repoFlag(args []string) string {
	for i, a := range args {
		a = trimQuotes(a)
		switch {
		case (a == "-R" || a == "--repo") && i+1 < len(args):
			return strings.ToLower(trimQuotes(args[i+1]))
		case strings.HasPrefix(a, "--repo="):
			return strings.ToLower(trimQuotes(strings.TrimPrefix(a, "--repo=")))
		}
	}
	return ""
}

// positional returns the arguments that are neither flags nor flag values.
func positional(args []string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		a := trimQuotes(args[i])
		switch {
		case strings.HasPrefix(a, "-"):
			if valueFlag[a] {
				i++
			}
		case a != "":
			out = append(out, a)
		}
	}
	return out
}

var (
	jsonStateRe  = regexp.MustCompile(`"state"\s*:\s*"([A-Za-z]+)"`)
	jsonNumberRe = regexp.MustCompile(`"number"\s*:\s*(\d+)`)
	textStateRe  = regexp.MustCompile(`(?mi)(?:^|\s)state[:=]\s*(merged|open|closed)\b|^[\[\s"]{0,4}(MERGED|OPEN|CLOSED)\b`)
	bareStateRe  = regexp.MustCompile(`(?i)^\s*(merged|open|closed|draft)\s*$`)
	tsvRowRe     = regexp.MustCompile(`(?m)^(\d+)\t.*\t(MERGED|OPEN|CLOSED|DRAFT)\t`)
)

func atoi(s string) int { n, _ := strconv.Atoi(s); return n }

func normState(s string) string {
	s = strings.ToUpper(s)
	if s == "DRAFT" {
		return "OPEN"
	}
	return s
}

// viewRead reads `gh pr view [N|URL] [-R repo] …`: the state, bound to the
// number in the command or, failing that, the number the output itself gives.
func viewRead(args []string, out string) []read {
	r := ref{repo: repoFlag(args)}
	for _, a := range positional(args) {
		if m := pullURLRe.FindStringSubmatch(a); m != nil {
			r.repo = strings.ToLower(m[1])
			r.number, _ = strconv.Atoi(m[2])
			break
		}
		if n, err := strconv.Atoi(a); err == nil {
			r.number = n
			break
		}
	}
	var state string
	var obj map[string]json.RawMessage
	if json.Unmarshal([]byte(strings.TrimSpace(out)), &obj) == nil {
		var s string
		_ = json.Unmarshal(obj["state"], &s)
		state = s
		if r.number == 0 {
			_ = json.Unmarshal(obj["number"], &r.number)
		}
	} else if m := jsonStateRe.FindStringSubmatch(out); m != nil {
		state = m[1]
		if n := jsonNumberRe.FindStringSubmatch(out); n != nil && r.number == 0 {
			r.number, _ = strconv.Atoi(n[1])
		}
	} else if m := textStateRe.FindStringSubmatch(out); m != nil {
		state = m[1] + m[2]
	} else if m := bareStateRe.FindStringSubmatch(out); m != nil {
		state = m[1]
	}
	if state == "" {
		return nil
	}
	if r.number < 0 {
		r.number = 0
	}
	return []read{{ref: r, state: normState(state), via: "gh pr view"}}
}

// listRead reads `gh pr list`: a JSON array of objects with number and state,
// or the tab-separated rows.
func listRead(args []string, out string) []read {
	repo := repoFlag(args)
	var rows []struct {
		Number int    `json:"number"`
		State  string `json:"state"`
	}
	var reads []read
	// The array may follow another command's output, and a command line may
	// print several arrays one after the other: decode each "[{" in turn.
	for s := out; ; {
		i := strings.Index(s, "[{")
		if i < 0 {
			break
		}
		dec := json.NewDecoder(strings.NewReader(s[i:]))
		rows = nil
		if dec.Decode(&rows) != nil {
			break
		}
		for _, x := range rows {
			if x.Number > 0 && x.State != "" {
				reads = append(reads, read{ref{repo, x.Number}, normState(x.State), "gh pr list"})
			}
		}
		s = s[i+int(dec.InputOffset()):]
	}
	// the tab-separated form of `gh pr list` (no --json) carries its own rows.
	for _, m := range tsvRowRe.FindAllStringSubmatch(out, -1) {
		n, _ := strconv.Atoi(m[1])
		reads = append(reads, read{ref{repo, n}, normState(m[2]), "gh pr list"})
	}
	return reads
}

var pullsPathRe = regexp.MustCompile(`repos/([^/\s]+/[^/\s]+)/pulls/(\d+)(?:["'\s]|$)`)

// apiRead reads `gh api repos/o/r/pulls/N`: merged:true is MERGED, otherwise
// the state field says open or closed.
func apiRead(args []string, out string) []read {
	var r ref
	for _, a := range positional(args) {
		if m := pullsPathRe.FindStringSubmatch(strings.TrimPrefix(a, "/") + " "); m != nil {
			r.repo = strings.ToLower(m[1])
			r.number, _ = strconv.Atoi(m[2])
			break
		}
	}
	if r.number == 0 {
		return nil
	}
	var pr struct {
		Merged *bool  `json:"merged"`
		State  string `json:"state"`
	}
	body := strings.TrimSpace(out)
	if json.Unmarshal([]byte(body), &pr) != nil {
		// a `date;` before the call prints a timestamp ahead of the object.
		i, j := strings.Index(body, "{"), strings.LastIndex(body, "}")
		if i >= 0 && j >= i {
			_ = json.Unmarshal([]byte(body[i:j+1]), &pr) // an unreadable body leaves pr empty: no read below
		}
	}
	switch {
	case pr.Merged != nil && *pr.Merged:
		return []read{{r, "MERGED", "gh api"}}
	case pr.State != "":
		return []read{{r, normState(pr.State), "gh api"}}
	}
	return nil
}

// ghgetCallRe matches one call of ghget with an argument, anywhere in the raw
// command: glued to `;`, `&&`, `$(` or `<(` as well as after a blank or a newline.
// The words of the command cannot say this, the split on blanks loses the ends.
var ghgetCallRe = regexp.MustCompile(`\bghget['"]?[ \t]+[^ \t\n;&|)<>]`)

// ghgetRead reads `ghget repos/o/r/pulls/N [--field state|merged]...`: gh is
// retired, so this is how a pull request's state is read. With one --field the
// output is one bare value ("closed", "true"), with several each line is
// "<field>\t<value>", without any it is the whole object. Only `merged` true
// says MERGED: `state` closed does not (a closed pull request may be
// unmerged), and `merged` false says NOT MERGED.
func ghgetRead(args []string, out string, alone bool) []read {
	var fields, rest []string
	for i := 0; i < len(args); i++ {
		a := trimQuotes(args[i])
		switch {
		case a == "--field" && i+1 < len(args):
			fields = append(fields, trimQuotes(args[i+1]))
			i++
		case strings.HasPrefix(a, "--field="):
			fields = append(fields, strings.TrimPrefix(a, "--field="))
		default:
			rest = append(rest, a)
		}
	}
	if len(fields) == 0 || (len(fields) == 1 && fields[0] == "") {
		return apiRead(rest, out)
	}
	var r ref
	for _, a := range positional(rest) {
		if m := pullsPathRe.FindStringSubmatch(strings.TrimPrefix(a, "/") + " "); m != nil {
			r.repo = strings.ToLower(m[1])
			r.number, _ = strconv.Atoi(m[2])
			break
		}
	}
	if r.number == 0 {
		return nil
	}
	var kept []string
	for _, l := range strings.Split(out, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(l), "note:") {
			kept = append(kept, l)
		}
	}
	if len(fields) == 1 {
		if s := fieldState(fields[0], strings.Join(kept, "\n")); s != "" {
			return []read{{r, s, "ghget"}}
		}
		return nil
	}
	// The latest read wins and a merged pull request is also "closed", so the
	// lines of one answer make ONE read: MERGED before NOT MERGED before the
	// state.
	// The output must be that one answer and nothing else: another ghget in the
	// command, a line that is no label of this call, or a state said twice, may
	// belong to another pull request, and then nothing is read.
	if !alone {
		return nil
	}
	states, said := map[string]bool{}, map[string]bool{}
	for _, l := range kept {
		if l == "" || strings.HasPrefix(l, "ghget: --field ") || strings.HasPrefix(l, "ghget: warning: ") {
			continue
		}
		f, v, ok := strings.Cut(l, "\t")
		if !ok || !slices.Contains(fields, f) {
			return nil
		}
		if f == "merged" || f == "merged_at" || f == "state" {
			if said[f] {
				return nil
			}
			said[f] = true
		}
		states[fieldState(f, v)] = true
	}
	for _, s := range []string{"MERGED", "NOT MERGED", "OPEN", "CLOSED"} {
		if states[s] {
			return []read{{r, s, "ghget"}}
		}
	}
	return nil
}

// fieldState is the state one field of a pull request says, or "".
func fieldState(field, value string) string {
	v := strings.ToLower(strings.TrimSpace(value))
	switch {
	case field == "merged_at" && v != "" && v != "null" && !strings.ContainsAny(v, " \n"):
		return "MERGED"
	case field == "merged" && v == "true":
		return "MERGED"
	case field == "merged" && v == "false":
		return "NOT MERGED"
	case field == "state" && (v == "open" || v == "closed"):
		return strings.ToUpper(v)
	}
	return ""
}

var (
	mergedLineRes = []*regexp.Regexp{
		regexp.MustCompile(`(?m)^(?:ghrelease: )?merged(?:,|\s*$)`),
		regexp.MustCompile(`#\d+ is (?:already )?merged`),
		regexp.MustCompile(`(?:was|IS) merged, but`),
		regexp.MustCompile(`pull request IS merged`),
	}
	toolHeadRe = regexp.MustCompile(`(?m)^([A-Za-z0-9][A-Za-z0-9._-]*/[A-Za-z0-9._-]+)#(\d+): `)
	hashRe     = regexp.MustCompile(`([A-Za-z0-9][A-Za-z0-9._-]*/[A-Za-z0-9._-]+)#(\d+) is (?:already )?merged`)
)

// mergeToolRead reads what ghmerge and ghrelease print when they report that
// the pull request is merged: "merged" on a line of its own, "owner/repo#N is
// already merged", "was merged, but …". The pull request is the one in the
// arguments (`ghmerge owner/repo N`) or the one the output names.
func mergeToolRead(tool string, args []string, out string) []read {
	hit := false
	for _, re := range mergedLineRes {
		if re.MatchString(out) {
			hit = true
			break
		}
	}
	if !hit {
		return nil
	}
	var r ref
	pos := positional(args)
	for i, a := range pos {
		if repoTokRe.MatchString(a) {
			r.repo = strings.ToLower(a)
			if i+1 < len(pos) {
				r.number, _ = strconv.Atoi(pos[i+1])
			}
			break
		}
		if x, y, ok := strings.Cut(a, "#"); ok && repoTokRe.MatchString(x) {
			r.repo = strings.ToLower(x)
			r.number, _ = strconv.Atoi(y)
			break
		}
	}
	if r.number == 0 {
		// `ghmerge 309`: the repository is the working directory's, the number
		// is the first all-digit argument.
		for _, a := range pos {
			if n, err := strconv.Atoi(a); err == nil && n > 0 {
				r.number = n
				break
			}
		}
	}
	if m := hashRe.FindStringSubmatch(out); m != nil && r.number == 0 {
		r.repo = strings.ToLower(m[1])
		r.number, _ = strconv.Atoi(m[2])
	} else if m := toolHeadRe.FindStringSubmatch(out); m != nil && (r.number == 0 || r.number == atoi(m[2])) {
		// "owner/repo#309: 6 check(s) ..." names the pull request and its repository.
		r.repo = strings.ToLower(m[1])
		r.number = atoi(m[2])
	}
	return []read{{r, "MERGED", tool}}
}

// match reports whether a read is about the pull request a claim names.
func (r ref) matches(o ref) bool {
	if r.number == 0 || o.number == 0 || r.number != o.number {
		return false
	}
	return r.repo == "" || o.repo == "" || r.repo == o.repo
}
