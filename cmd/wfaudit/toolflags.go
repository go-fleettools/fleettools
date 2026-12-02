package main

import "fmt"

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
