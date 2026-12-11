package main

import (
	"fmt"
	"strings"
)

// spanRefusal says why the text of one command (the physical lines it spans)
// cannot be rewritten by position, or "" when it can. The rewrite finds the
// span by searching the text, while the pins were validated on a parsed
// segment; the two agree only when the line holds ONE go run/go install, each
// pinned argument appears ONCE, and, for go run, the text between `go run` and
// the package is exactly the validated flag words. Anything else is left alone,
// so the bytes the rewrite deletes are the dropped flags and the @version.
func spanRefusal(block, verb string, args, dropped []string) string {
	loc := verbRE.FindAllStringIndex(block, -1)
	if len(loc) != 1 {
		return "the line holds more than one go run/go install"
	}
	for _, a := range args {
		if strings.Count(block, a) != 1 {
			return "the pinned package " + a + " does not appear exactly once on the line"
		}
	}
	if verb != "run" || len(args) != 1 {
		return ""
	}
	at := strings.Index(block, args[0])
	if at < loc[0][1] {
		return "the pinned package comes before go run"
	}
	// min: the span is never reversed, so a check removed above fails the
	// refusal tests by value instead of crashing every caller.
	between := strings.Fields(strings.ReplaceAll(block[min(loc[0][1], at):at], "\\\n", " "))
	if strings.Join(between, " ") != strings.Join(dropped, " ") {
		return "the text between go run and the package is not exactly the validated flags"
	}
	return ""
}

// `go tool` accepts only -n, -C, -modcacherw, -modfile and -overlay
// (cmd/go/internal/tool/tool.go), and GOFLAGS entries the command does not
// define are skipped (cmd/go/internal/base/goflags.go), so a build flag of
// `go run [flags] pkg@v` can be neither kept after `tool -n` (exit 2) nor moved
// to GOFLAGS (silently builds another binary). Only a flag that changes no
// build may be dropped; every other flag leaves the step alone.

// outputOnlyFlags change what the go command prints, not what it builds.
var outputOnlyFlags = map[string]bool{"-v": true}

// droppableFlags returns the flags that can be dropped from a go run command
// without changing the binary it runs, and why when some flag cannot.
func droppableFlags(words []string) (dropped []string, why string) {
	for _, w := range words {
		if !outputOnlyFlags[w] {
			return nil, fmt.Sprintf("go run flag %s changes the build and go tool cannot take it (only -n)", w)
		}
		dropped = append(dropped, w)
	}
	return dropped, ""
}
