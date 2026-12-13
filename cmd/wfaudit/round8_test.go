package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// Round 8, finding 4: the containment check comes BEFORE MkdirAll, so a refused
// side-module directory leaves nothing behind, in or out of the repository.
func TestFixRefusedSideModuleCreatesNothing(t *testing.T) {
	probe := fixtureRepo(t, onePinWorkflow)
	if _, _, err := fixRepo(&bytes.Buffer{}, probe, "m", fakeGo(new([]call))); err != nil {
		t.Fatal(err)
	}
	ents, err := os.ReadDir(filepath.Join(probe, "tools"))
	if err != nil || len(ents) == 0 {
		t.Fatalf("no side module made: %v", err)
	}
	dir := fixtureRepo(t, onePinWorkflow)
	outside := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "tools"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if err := os.Symlink(outside, filepath.Join(dir, "tools", e.Name())); err != nil {
			t.Skip(err)
		}
	}
	var calls []call
	_, _, err = fixRepo(&bytes.Buffer{}, dir, "m", fakeGo(&calls))
	if err == nil || !strings.Contains(err.Error(), "outside the repository") {
		t.Fatalf("err = %v, want the containment refusal", err)
	}
	if got, _ := os.ReadDir(outside); len(got) != 0 {
		t.Errorf("a refused directory was written to: %v", got)
	}
	if len(calls) != 0 {
		t.Errorf("go ran %d time(s)", len(calls))
	}
}

// Round 8, finding 3: an alias used as a mapping key is read as the scalar it
// names, by get() and by the env: scan, so it cannot hide a variable.
func TestGetReadsAnAliasedKey(t *testing.T) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte("a: &n BASH_ENV\nm:\n  *n: x\n"), &doc); err != nil {
		t.Fatal(err)
	}
	_, m := get(doc.Content[0], "m")
	if _, v := get(m, "BASH_ENV"); v == nil || v.Value != "x" {
		t.Fatalf("get did not find the aliased key: %v", v)
	}
}

// Only a *_VERSION name holding a semver literal is exempt from the upper-case
// env hazard; the same literal under a setting a program reads is not.
func TestVersionPairExemptionIsNarrow(t *testing.T) {
	scalar := func(v string) *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: v} }
	for _, tc := range []struct {
		name, val string
		want      bool
	}{
		{"PORTAL_VERSION", "v0.4.0", true},
		{"TOOL_VERSION", "v1.2.3-rc.1+b2", true},
		{"GIT_CONFIG_GLOBAL", "v1.0.0", false},
		{"GOFLAGS", "v1.0.0", false},
		{"TOOL_VERSION", "evil.sh", false},
		{"TOOL_VERSION", "v1.0.0/../x", false},
		{"tool_version", "v1.0.0", false},
	} {
		if got := versionPair(tc.name, scalar(tc.val)); got != tc.want {
			t.Errorf("versionPair(%s, %s) = %v, want %v", tc.name, tc.val, got, tc.want)
		}
	}
	if versionPair("TOOL_VERSION", nil) {
		t.Error("a missing value was exempt")
	}
}

func TestR8AliasedEnvKeyIsNotInvisible(t *testing.T) {
	for _, tc := range []struct{ name, extra string }{
		{"aliased BASH_ENV at step level", "    steps:\n      - uses: actions/checkout@v7\n      - run: echo hi\n        env:\n          *n: x\n"},
		{"aliased GIT_EXTERNAL_DIFF at job level", "    env:\n      *g: x\n    steps:\n      - uses: actions/checkout@v7\n      - run: git diff\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wf := "name: ci\non: push\nx: [&n BASH_ENV, &g GIT_EXTERNAL_DIFF]\nenv:\n  V: v1.0.0\njobs:\n  a:\n    runs-on: ubuntu-latest\n" + tc.extra
			wf += "      - run: go install github.com/o/p/cmd/tool@${V}\n"
			dir := fixtureRepo(t, wf)
			var calls []call
			var out bytes.Buffer
			if _, _, err := fixRepo(&out, dir, "github.com/o/r", fakeGo(&calls)); err != nil {
				t.Fatal(err)
			}
			if g := getCalls(calls); len(g) != 0 {
				t.Fatalf("pinned past an aliased env key: %v\n%s", g, out.String())
			}
		})
	}
}

// A key that is not a scalar cannot be named, so it cannot be judged: refuse.
func TestR8NonScalarEnvKeyIsRefused(t *testing.T) {
	wf := "name: ci\non: push\nenv:\n  V: v1.0.0\njobs:\n  a:\n    runs-on: ubuntu-latest\n    steps:\n      - uses: actions/checkout@v7\n      - run: echo hi\n        env:\n          ? [BASH_ENV]\n          : x\n      - run: go install github.com/o/p/cmd/tool@${V}\n"
	dir := fixtureRepo(t, wf)
	var calls []call
	var out bytes.Buffer
	if _, _, err := fixRepo(&out, dir, "github.com/o/r", fakeGo(&calls)); err != nil {
		t.Fatal(err)
	}
	if g := getCalls(calls); len(g) != 0 {
		t.Fatalf("pinned past a non-scalar env key: %v\n%s", g, out.String())
	}
}

// envNames itself reports a non-scalar key as unreadable (the later hazard
// check would only see an empty name, so the guard is asserted at its source).
func TestR8EnvNamesReportsNonScalarKey(t *testing.T) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte("env:\n  ? [A]\n  : x\n"), &doc); err != nil {
		t.Fatal(err)
	}
	if names, bad := envNames(doc.Content[0]); !bad || names != nil {
		t.Fatalf("names=%v bad=%v, want nil,true", names, bad)
	}
	if err := yaml.Unmarshal([]byte("env:\n  A: x\n"), &doc); err != nil {
		t.Fatal(err)
	}
	if names, bad := envNames(doc.Content[0]); bad || len(names) != 1 || names[0] != "A" {
		t.Fatalf("names=%v bad=%v", names, bad)
	}
}
