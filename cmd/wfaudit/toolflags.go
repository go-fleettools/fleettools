package main

import (
	"fmt"
	"regexp"
	"strings"
)

// `go tool` accepts only -n (go help tool: `go tool [-n] command [args...]`),
// so the build flags of a `go run [flags] pkg@v` cannot follow `tool -n`: the
// go command exits 2 on "flag provided but not defined". A flag that is
// equivalent in GOFLAGS (go help environment: space-separated flag settings
// applied to every build) moves to a GOFLAGS prefix; any other flag stops the
// rewrite and the step is left alone.

// flagValueRE is the values that survive being written, unquoted, inside a
// double-quoted GOFLAGS assignment: no space, quote, $, backtick or backslash.
var flagValueRE = regexp.MustCompile(`^[A-Za-z0-9_.,:/+-]+$`)

// goflagsFor maps the words between `go run` and the package to the GOFLAGS
// value that means the same to the build. why is non-empty when a word has no
// such equivalent.
func goflagsFor(words []string) (val, why string) {
	var out []string
	for i := 0; i < len(words); i++ {
		w := words[i]
		switch w {
		case "-v", "-trimpath", "-race":
			out = append(out, w)
			continue
		case "-tags", "-mod", "-buildvcs":
			if i+1 >= len(words) {
				return "", "go run flag " + w + " has no value"
			}
			i++
			w += "=" + words[i]
		}
		name, v, _ := strings.Cut(w, "=")
		ok := flagValueRE.MatchString(v)
		switch name {
		case "-tags", "-buildvcs":
		case "-mod":
			ok = ok && (v == "mod" || v == "readonly") // vendor/ is the side module's, not the caller's
		default:
			ok = false
		}
		if !ok {
			return "", fmt.Sprintf("go run flag %s cannot move to go tool, which takes only -n", w)
		}
		out = append(out, w)
	}
	return strings.Join(out, " "), ""
}
