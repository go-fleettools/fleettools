package main

import (
	"os"
	"regexp"
	"strconv"
	"testing"
)

// Setup alone took 62 minutes on the runner (run 46270302698), so the build
// bound must leave provisioning hours, and the job's own timeout must stay
// above it with room for the steps around the build.
func TestWindowsImageWorkflowTimeouts(t *testing.T) {
	b, err := os.ReadFile("../../.github/workflows/windows-image.yml")
	if err != nil {
		t.Fatal(err)
	}
	num := func(re string) int {
		m := regexp.MustCompile(re).FindSubmatch(b)
		if m == nil {
			t.Fatalf("workflow has no %s", re)
		}
		n, _ := strconv.Atoi(string(m[1]))
		return n
	}
	build := num(`--timeout (\d+)m`)
	job := num(`timeout-minutes: (\d+)`)
	if build < 240 {
		t.Errorf("--timeout %dm leaves too little after a 60-minute Setup", build)
	}
	if job < build+60 {
		t.Errorf("job timeout %dm is not %d minutes above --timeout %dm", job, 60, build)
	}
}
