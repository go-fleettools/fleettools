package main

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// The variable path is linear in the steps: doubling the steps of a job with a
// variable pin per step must about double the allocations (quadratic = 4x).
// Allocation counts are exact under load; wall time is not.
func TestVariablePinsAllocateLinearly(t *testing.T) {
	// The literal-version control carries the older per-step costs of findPins
	// (treeRefusal rescans the steps before each pin); only what the variable
	// path ADDS is held to linear growth.
	allocs := func(n int, ver string) float64 {
		var b strings.Builder
		b.WriteString(secHead)
		for i := 0; i < n; i++ {
			fmt.Fprintf(&b, "      - run: go install %s%d@%s\n", secPkg, i, ver)
		}
		dir := fixtureRepo(t, b.String())
		f := filepath.Join(dir, ".github", "workflows", "ci.yml")
		return testing.AllocsPerRun(3, func() {
			if _, _, err := findPins([]string{f}); err != nil {
				t.Fatal(err)
			}
		})
	}
	e1 := allocs(100, "$V") - allocs(100, "v1.0.0")
	e2 := allocs(200, "$V") - allocs(200, "v1.0.0")
	t.Logf("allocations added by the variable path: 100 steps %.0f, 200 steps %.0f (ratio %.2f)", e1, e2, e2/e1)
	if e1 <= 0 || e2/e1 > 2.5 {
		t.Errorf("added allocations %.0f then %.0f: not linear in the steps", e1, e2)
	}
}

func TestVariableBlockedByJobHazards(t *testing.T) {
	use := "      - run: go install " + secPkg + "@$V\n"
	for name, wf := range map[string]string{
		"non-bash step shell":  secHead + "      - run: echo hi\n        shell: pwsh\n" + use,
		"non-bash job default": strings.Replace(secHead, "    runs-on: ubuntu-latest\n", "    runs-on: ubuntu-latest\n    defaults:\n      run:\n        shell: pwsh\n", 1) + use,
		"bare word":            secHead + "      - run: echo V\n" + use,
		"parameter assignment": secHead + "      - run: echo \"${V:=x}\"\n" + use,
		"declare":              secHead + "      - run: declare -x V=v9\n" + use,
		"BASH_ENV":             secHead + "      - run: echo \"$BASH_ENV\"\n" + use,
	} {
		t.Run(name, func(t *testing.T) {
			gets, out, _ := secFix(t, wf)
			if len(gets) != 0 {
				t.Errorf("pinned %v\n%s", gets, out)
			}
		})
	}
	// A later step cannot change what an earlier step ran with.
	gets, out, _ := secFix(t, secHead+use+"      - run: V=v9\n")
	if len(gets) != 1 {
		t.Errorf("a later assignment blocked the pin: %v\n%s", gets, out)
	}
}

func TestReservedVarTable(t *testing.T) {
	for _, n := range []string{"CI", "GITHUB_SHA", "RUNNER_OS", "BASH_VERSION", "_", "SECONDS"} {
		if !reservedVar(n) {
			t.Errorf("%s not reserved", n)
		}
	}
	for _, n := range []string{"V", "TOOL_VERSION", "GITHUBX"} {
		if reservedVar(n) {
			t.Errorf("%s reserved", n)
		}
	}
}
