package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// getCalls returns the `go get -tool` arguments among the recorded calls.
func getCalls(calls []call) []string {
	var g []string
	for _, c := range calls {
		if strings.HasPrefix(c.args, "get -tool ") {
			g = append(g, strings.TrimPrefix(c.args, "get -tool "))
		}
	}
	return g
}

func TestFixResolvesVersionVariables(t *testing.T) {
	const pkg = "github.com/o/p/cmd/tool"
	cases := []struct {
		name     string
		wf       string
		wantGet  string // "" = no go get at all
		wantLeft bool
	}{
		{"braced, workflow env", "env:\n  V: v1.2.3\njobs:\n  a:\n    runs-on: x\n    steps:\n      - uses: actions/checkout@v7\n      - run: go run " + pkg + "@${V} a\n", pkg + "@v1.2.3", false},
		{"bare, workflow env", "env:\n  V: v1.2.3\njobs:\n  a:\n    runs-on: x\n    steps:\n      - uses: actions/checkout@v7\n      - run: go run " + pkg + "@$V a\n", pkg + "@v1.2.3", false},
		{"braced, job env", "jobs:\n  a:\n    runs-on: x\n    env:\n      V: v1.2.4\n    steps:\n      - uses: actions/checkout@v7\n      - run: go install " + pkg + "@${V}\n", pkg + "@v1.2.4", false},
		{"bare, step env", "jobs:\n  a:\n    runs-on: x\n    steps:\n      - uses: actions/checkout@v7\n      - run: go install " + pkg + "@$V\n        env:\n          V: v1.2.5\n", pkg + "@v1.2.5", false},
		{"step shadows job shadows workflow", "env:\n  V: v1.0.0\njobs:\n  a:\n    runs-on: x\n    env:\n      V: v2.0.0\n    steps:\n      - uses: actions/checkout@v7\n      - run: go install " + pkg + "@${V}\n        env:\n          V: v3.0.0\n", pkg + "@v3.0.0", false},
		{"job shadows workflow", "env:\n  V: v1.0.0\njobs:\n  a:\n    runs-on: x\n    env:\n      V: v2.0.0\n    steps:\n      - uses: actions/checkout@v7\n      - run: go install " + pkg + "@${V}\n", pkg + "@v2.0.0", false},
		{"undefined", "jobs:\n  a:\n    runs-on: x\n    steps:\n      - uses: actions/checkout@v7\n      - run: go run " + pkg + "@${V} a\n", "", true},
		{"expression value", "env:\n  V: ${{ vars.TOOL_VERSION }}\njobs:\n  a:\n    runs-on: x\n    steps:\n      - uses: actions/checkout@v7\n      - run: go run " + pkg + "@${V} a\n", "", true},
		{"innermost is an expression, outer literal", "env:\n  V: v1.0.0\njobs:\n  a:\n    runs-on: x\n    steps:\n      - uses: actions/checkout@v7\n      - run: go run " + pkg + "@${V} a\n        env:\n          V: ${{ matrix.v }}\n", "", true},
		{"set inside the script", "env:\n  V: v1.0.0\njobs:\n  a:\n    runs-on: x\n    steps:\n      - uses: actions/checkout@v7\n      - run: |\n          V=$(cat VERSION)\n          go run " + pkg + "@${V} a\n", "", true},
		{"exported inside the script", "env:\n  V: v1.0.0\njobs:\n  a:\n    runs-on: x\n    steps:\n      - uses: actions/checkout@v7\n      - run: |\n          export V=v9\n          go run " + pkg + "@$V a\n", "", true},
		{"written to GITHUB_ENV", "env:\n  V: v1.0.0\njobs:\n  a:\n    runs-on: x\n    steps:\n      - run: echo \"V=v9\" >> $GITHUB_ENV\n      - uses: actions/checkout@v7\n      - run: go run " + pkg + "@${V} a\n", "", true},
		{"modifier is not resolved", "env:\n  V: v1.0.0\njobs:\n  a:\n    runs-on: x\n    steps:\n      - uses: actions/checkout@v7\n      - run: go run " + pkg + "@${V:-v2} a\n", "", true},
		{"GitHub expression in the use site", "jobs:\n  a:\n    runs-on: x\n    steps:\n      - uses: actions/checkout@v7\n      - run: go run " + pkg + "@${{ env.V }} a\n", "", true},
		{"name run on: $VAR_X is another variable", "env:\n  V: v1.0.0\njobs:\n  a:\n    runs-on: x\n    steps:\n      - uses: actions/checkout@v7\n      - run: go run " + pkg + "@$V_X a\n", "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := fixtureRepo(t, "name: ci\non: push\n"+tc.wf)
			var calls []call
			var out bytes.Buffer
			_, _, err := fixRepo(&out, dir, "github.com/o/r", fakeGo(&calls))
			if err != nil {
				t.Fatal(err)
			}
			got := getCalls(calls)
			for _, g := range got {
				if strings.ContainsAny(g, "${}") {
					t.Fatalf("a variable reached go get: %q", g)
				}
			}
			if tc.wantGet == "" {
				if len(got) != 0 {
					t.Fatalf("go get called: %v", got)
				}
			} else if len(got) != 1 || got[0] != tc.wantGet {
				t.Fatalf("go get = %v, want [%s]", got, tc.wantGet)
			}
			left := strings.Contains(out.String(), "left alone: ci.yml:") && strings.Contains(out.String(), varLeftAlone)
			if left != tc.wantLeft {
				t.Fatalf("left alone = %v, want %v\n%s", left, tc.wantLeft, out.String())
			}
			if !tc.wantLeft {
				b, _ := os.ReadFile(filepath.Join(dir, ".github", "workflows", "ci.yml"))
				if strings.Contains(string(b), pkg+"@") {
					t.Errorf("the use site still pins pkg@:\n%s", b)
				}
				if !strings.Contains(string(b), "V:") {
					t.Errorf("the env entry was removed:\n%s", b)
				}
			}
		})
	}
}

// A left-alone variable does not stop the other sites.
func TestFixVariableSiteDoesNotStopOthers(t *testing.T) {
	wf := "name: ci\non: push\njobs:\n  a:\n    runs-on: x\n    steps:\n      - uses: actions/checkout@v7\n      - run: go run github.com/o/p/cmd/a@${NOPE} x\n      - run: go run github.com/o/p/cmd/b@v1.0.0 x\n"
	dir := fixtureRepo(t, wf)
	var calls []call
	var out bytes.Buffer
	if _, _, err := fixRepo(&out, dir, "github.com/o/r", fakeGo(&calls)); err != nil {
		t.Fatal(err)
	}
	if g := getCalls(calls); len(g) != 1 || g[0] != "github.com/o/p/cmd/b@v1.0.0" {
		t.Fatalf("go get = %v", g)
	}
	if !strings.Contains(out.String(), "left alone: ci.yml:8 version is a variable") {
		t.Fatalf("no left-alone line:\n%s", out.String())
	}
}

// The go-fileshare/console and explorer shapes (env at job level, braced).
func TestFixConsoleAndExplorerShapes(t *testing.T) {
	wf := `name: ci
on: push
env:
  FILESHARE_VERSION: v0.9.1
jobs:
  build:
    runs-on: ubuntu-latest
    env:
      PORTAL_VERSION: v0.4.0
    steps:
      - uses: actions/checkout@v7
      - run: go get -tool github.com/go-fileshare/fileshare@${FILESHARE_VERSION}
      - run: |
          go install github.com/go-fileshare/portal/cmd/portal@${PORTAL_VERSION}
          go install github.com/go-fileshare/fileshare/cmd/fileshare@${FILESHARE_VERSION}
`
	dir := fixtureRepo(t, wf)
	var calls []call
	var out bytes.Buffer
	if _, _, err := fixRepo(&out, dir, "github.com/o/r", fakeGo(&calls)); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(getCalls(calls), "\n")
	for _, w := range []string{"portal@v0.4.0", "fileshare@v0.9.1"} {
		if !strings.Contains(got, w) {
			t.Errorf("missing %s in\n%s", w, got)
		}
	}
	if strings.Contains(got, "$") {
		t.Errorf("variable reached go get:\n%s", got)
	}
}

func TestGoGetArgRefusesNonLiterals(t *testing.T) {
	for _, v := range []string{"", "${V}", "$V", "v1;rm", "`x`", "${{ env.V }}", "v 1", "a|b", "'v1'", "v1\n", "a&b", "a<b", "a(b)", "a*", "a?", "a!", "a\\b", "a\tb", "a\rb", "a>b", "a\"b"} {
		if _, err := goGetArg("p", v); err == nil {
			t.Errorf("goGetArg accepted %q", v)
		}
	}
	for _, v := range []string{"v1.2.3", "latest", "master", "v0.0.0-20200101000000-abcdef123456", "v2.0.0+incompatible"} {
		if a, err := goGetArg("p", v); err != nil || a != "p@"+v {
			t.Errorf("goGetArg(%q) = %q, %v", v, a, err)
		}
	}
}

func TestVersionVarAndDynamic(t *testing.T) {
	for in, want := range map[string]string{"${A_1}": "A_1", "$A_1": "A_1", "${A:-x}": "", "$1": "", "${}": "", "$A-x": "", "v1": ""} {
		got, ok := versionVar(in)
		if got != want || ok != (want != "") {
			t.Errorf("versionVar(%q) = %q,%v", in, got, ok)
		}
	}
	for in, want := range map[string]bool{"v1": false, "${V}": true, "$V": true, "`x`": true, "${{ x }}": true, "v1.2": false} {
		if dynamicVersion(in) != want {
			t.Errorf("dynamicVersion(%q) != %v", in, want)
		}
	}
	for _, s := range []string{"V=1", "x; V=1", "export V=1", "read V", "read -r A V", "for V in a; do", "echo \"V=1\" >> $GITHUB_ENV", "V+=x",
		// Round 9: a write to any name the scan does not track may assign V
		// through arithmetic (RANDOM=${k}V=1), so it counts as a write.
		"XV=1"} {
		if !scriptSets(s, "V") {
			t.Errorf("scriptSets missed %q", s)
		}
	}
	for _, s := range []string{"echo $V", "echo ${V}", "echo \"${V}\" \"$V\""} {
		if scriptSets(s, "V") {
			t.Errorf("scriptSets false positive %q", s)
		}
	}
}

// A scope with no env is skipped, not read: the value comes from the next
// scope out. The recover turns a nil dereference into a plain assertion.
func TestResolveVarSkipsScopesWithoutEnv(t *testing.T) {
	node := func(src string) *yaml.Node {
		var d yaml.Node
		if err := yaml.Unmarshal([]byte(src), &d); err != nil {
			t.Fatal(err)
		}
		return d.Content[0]
	}
	step, job, root := node("run: x"), node("env:\n  V: v1.2.3"), node("name: ci")
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("resolveVar panicked on a scope without env: %v", r)
		}
	}()
	if got, why := resolveVar("V", root, job, step, nil, 0); got != "v1.2.3" || why != "" {
		t.Errorf("resolveVar = %q, %q; want v1.2.3", got, why)
	}
	if got, why := resolveVar("V", root, node("run: x"), step, nil, 0); got != "" || why != varLeftAlone {
		t.Errorf("no env anywhere = %q, %q; want left alone", got, why)
	}
}

// An env: that is not a mapping (an expression) cannot be read, and an outer
// scope's value must not stand in for it: the step may set the name to anything.
func TestResolveVarUnreadableEnvDoesNotFallThrough(t *testing.T) {
	node := func(src string) *yaml.Node {
		var d yaml.Node
		if err := yaml.Unmarshal([]byte(src), &d); err != nil {
			t.Fatal(err)
		}
		return d.Content[0]
	}
	step, job, root := node("env: ${{ fromJSON(inputs.e) }}"), node("env:\n  V: v1.2.3"), node("name: ci")
	if got, why := resolveVar("V", root, job, step, nil, 0); got != "" || why != varLeftAlone {
		t.Errorf("unreadable step env = %q, %q; want left alone", got, why)
	}
}

// A literal version the shell would still expand never reaches go get: fixRepo
// stops with goGetArg's refusal and runs no `go get`.
func TestFixRepoRefusesShellActiveLiteral(t *testing.T) {
	for _, v := range []string{"v1*", "v1?", "v1!", "v1<", "v1>"} {
		dir := fixtureRepo(t, "name: ci\non: push\njobs:\n  a:\n    runs-on: x\n    steps:\n      - uses: actions/checkout@v7\n      - run: go run github.com/o/p/cmd/a@"+v+" x\n")
		var calls []call
		var out bytes.Buffer
		_, _, err := fixRepo(&out, dir, "github.com/o/r", fakeGo(&calls))
		if err == nil || !strings.Contains(err.Error(), "not a literal") {
			t.Errorf("%q: err = %v", v, err)
		}
		if len(getCalls(calls)) != 0 {
			t.Errorf("%q: go get ran: %v", v, getCalls(calls))
		}
	}
}

// A step env that is an expression hides what the variable is: an outer
// literal must not be used in its place.
func TestResolveVarStepEnvExpressionBeatsOuterLiteral(t *testing.T) {
	dir := fixtureRepo(t, "name: ci\non: push\nenv:\n  V: v1.2.3\njobs:\n  a:\n    runs-on: x\n    steps:\n      - uses: actions/checkout@v7\n      - env: ${{ fromJSON(vars.E) }}\n        run: go run github.com/o/p/cmd/a@${V} x\n")
	var calls []call
	var out bytes.Buffer
	if _, _, err := fixRepo(&out, dir, "github.com/o/r", fakeGo(&calls)); err != nil {
		t.Fatal(err)
	}
	if len(getCalls(calls)) != 0 || !strings.Contains(out.String(), varLeftAlone) {
		t.Fatalf("calls %v\n%s", calls, out.String())
	}
}

func TestResolveVarNonMappingEnv(t *testing.T) {
	dir := fixtureRepo(t, "name: ci\non: push\nenv: ${{ fromJSON(vars.E) }}\njobs:\n  a:\n    runs-on: x\n    steps:\n      - uses: actions/checkout@v7\n      - run: go run github.com/o/p/cmd/a@${V} x\n")
	var calls []call
	var out bytes.Buffer
	if _, _, err := fixRepo(&out, dir, "github.com/o/r", fakeGo(&calls)); err != nil {
		t.Fatal(err)
	}
	if len(getCalls(calls)) != 0 || !strings.Contains(out.String(), varLeftAlone) {
		t.Fatalf("calls %v\n%s", calls, out.String())
	}
}
