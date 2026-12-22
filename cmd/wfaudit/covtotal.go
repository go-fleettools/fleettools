package main

import (
	"regexp"
	"strings"

	"go.yaml.in/yaml/v4"
)

var (
	// coverFuncRE finds `go tool cover -func` (also -func=file).
	coverFuncRE = regexp.MustCompile(`\bgo\s+tool\s+cover\b.*-func\b`)
	// coverPipeRE: the -func output piped into a filter that picks the total.
	coverPipeRE = regexp.MustCompile(`\|\s*(tail|grep|egrep|awk|gawk|sed|cut|tr|head)\b`)
	// coverTotalRE: a line that selects the `total:` row.
	coverTotalRE = regexp.MustCompile(`\b(grep|egrep|awk|gawk|sed)\b.*\btotal\b`)
	// coverCmpRE: a comparison of a percentage with 100.
	coverCmpRE = regexp.MustCompile(`(-lt|-le|-ge|-gt|-eq|-ne|[<>]=?|!=|==|=)\s*["']?100(\.0+)?%?["']?|\b100\.0%`)
)

// codeLines is the script line by line with comments removed and heredoc
// bodies blanked, one entry per line, so an index is a line of the script.
func codeLines(script string) []string {
	var code []string
	heredoc := ""
	for _, l := range strings.Split(script, "\n") {
		if heredoc != "" {
			if strings.TrimSpace(l) == heredoc {
				heredoc = ""
			}
			code = append(code, "")
			continue
		}
		l = stripShellComment(l)
		if m := heredocRE.FindStringSubmatch(l); m != nil {
			heredoc = m[1]
		}
		code = append(code, l)
	}
	return code
}

// coverTotalLines returns the 0-based lines of the `go tool cover -func`
// commands of a run: script whose rounded total is used as a gate. Comments
// and heredoc bodies are ignored.
func coverTotalLines(script string) []int {
	code := codeLines(script)
	gated := false
	for _, l := range code {
		if coverTotalRE.MatchString(l) || (coverCmpRE.MatchString(l) && !strings.Contains(l, "covblocks")) {
			gated = true
		}
	}
	// a script that already gates on covblocks keeps its table: a bare
	// `go tool cover -func | tail -1` beside it is what --fix leaves, and
	// flagging it again would make a second run report what the first fixed
	var tableLine map[int]bool
	if !gated && strings.Contains(strings.Join(code, "\n"), "covblocks") {
		tableLine = map[int]bool{}
		for _, u := range logicalUnits(code) {
			if displayOnly(u) {
				for l := u.start; l <= u.end; l++ {
					tableLine[l] = true
				}
			}
		}
	}
	var out []int
	for i, l := range code {
		if tableLine[i] {
			continue
		}
		if coverFuncRE.MatchString(l) && (gated || coverPipeRE.MatchString(l[strings.Index(l, "cover"):])) {
			if !gated && strings.Contains(l, "| tee") && !strings.Contains(l, "| tail") {
				continue
			}
			out = append(out, i)
		}
	}
	return out
}

// checkCoverTotal reports a run: step that gates coverage on the ROUNDED
// total printed by `go tool cover -func`.
func checkCoverTotal(run *yaml.Node, job string, add func(Severity, string, int, string)) {
	base := run.Line
	if run.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
		base++
	}
	for _, i := range coverTotalLines(run.Value) {
		add(Medium, "cover-total-rounded", base+i,
			"job "+job+" gates coverage on the rounded total of `go tool cover -func` (one decimal): 99.95% prints as 100.0%, so one uncovered statement passes; "+
				"use `covblocks --max 0` (go-fleettools/fleettools cmd/covblocks), which counts uncovered blocks")
	}
}
