package main

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// TestMain keeps every test off this machine's fleet root. The command's default
// root is $HOME/Documents/VCS/GIT/github.com: a test that runs the CLI without a
// root of its own, or under a mutant that ignores --dir, would otherwise walk
// whatever the developer keeps there -- for ten minutes, until go test's own
// timeout turned it into a panic instead of an assertion. HOME becomes an empty
// directory; the Go caches are pinned to where they were, so nothing rebuilds.
func TestMain(m *testing.M) {
	for _, k := range []string{"GOCACHE", "GOMODCACHE", "GOPATH"} {
		if os.Getenv(k) != "" {
			continue
		}
		out, err := exec.Command("go", "env", k).Output()
		if err != nil || strings.TrimSpace(string(out)) == "" {
			fmt.Fprintf(os.Stderr, "hermetic: cannot read go env %s: %v\n", k, err)
			os.Exit(2)
		}
		os.Setenv(k, strings.TrimSpace(string(out)))
	}
	home, err := os.MkdirTemp("", "buildscan-home-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "hermetic:", err)
		os.Exit(2)
	}
	os.Setenv("HOME", home)
	os.Setenv("XDG_CONFIG_HOME", "")
	code := m.Run()
	os.RemoveAll(home)
	os.Exit(code)
}
