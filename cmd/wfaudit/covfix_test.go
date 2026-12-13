package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// injectedVersion is what the fake `go get -tool` resolves a query to. It is
// not a release: a test never claims the version of covblocks, the fake writes
// whatever it is given into the side module and the fixer must freeze it.
const injectedVersion = "v1.2.3-injected"

const covCmd = `env "$(go -C "${{ github.workspace }}/tools/covblocks" tool -n github.com/go-fleettools/fleettools/cmd/covblocks)" --max 0 cover.out || exit 1`

// fakeCovGo is fakeGo that also records, on `get -tool pkg@q`, a require of
// the module of pkg at injectedVersion and the tool directive, as go would.
func fakeCovGo(calls *[]call) goRunner {
	base := fakeGo(calls)
	return func(dir string, args ...string) error {
		if err := base(dir, args...); err != nil {
			return err
		}
		if len(args) == 3 && args[0] == "get" && args[1] == "-tool" {
			pkg, _, _ := splitPin(args[2])
			gm := filepath.Join(dir, "go.mod")
			cur, err := os.ReadFile(gm)
			if err != nil {
				return err
			}
			add := "\nrequire github.com/go-fleettools/fleettools " + injectedVersion + "\n\ntool " + pkg + "\n"
			return os.WriteFile(gm, append(cur, add...), 0o644)
		}
		return nil
	}
}

// covWorkflow is a workflow whose only job checks out, then runs steps.
func covWorkflow(steps string) string {
	return "on: push\npermissions:\n  contents: read\njobs:\n  test:\n    runs-on: ubuntu-latest\n    steps:\n      - uses: actions/checkout@v4\n" + steps
}

const covTest = "          go test -coverprofile=cover.out ./...\n"

func covStep(body string) string {
	return "      - name: cover\n        run: |\n" + covTest + body
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestFixCoverGateGolden(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			"tail then awk then bc",
			covStep("          total=$(go tool cover -func=cover.out | tail -1 | awk '{print $3}' | tr -d '%')\n" +
				"          if [ \"$(echo \"$total < 100\" | bc)\" -eq 1 ]; then\n" +
				"            echo \"coverage below 100%\"\n" +
				"            exit 1\n" +
				"          fi\n"),
			covStep("          " + covCmd + "\n"),
		},
		{
			"grep total then awk",
			covStep("          pct=$(go tool cover -func=cover.out | grep '^total:' | awk '{print $3}' | sed 's/%//')\n" +
				"          awk -v p=\"$pct\" 'BEGIN { if (p < 100) { print \"coverage \" p \"%\"; exit 1 } }'\n"),
			covStep("          " + covCmd + "\n"),
		},
		{
			"string comparison with 100.0%",
			covStep("          if [ \"$(go tool cover -func=cover.out | tail -1 | awk '{print $3}')\" != \"100.0%\" ]; then\n" +
				"            echo \"coverage is below 100%\"\n" +
				"            exit 1\n" +
				"          fi\n"),
			covStep("          " + covCmd + "\n"),
		},
		{
			"neighbours kept byte for byte",
			"      - run: echo before\n" + covStep("          echo keep-1\n"+
				"          test \"$(go tool cover -func=cover.out | tail -1 | awk '{print $3}')\" = \"100.0%\" || exit 1\n"+
				"          echo keep-2\n") + "      - run: echo after\n",
			"      - run: echo before\n" + covStep("          echo keep-1\n          "+covCmd+"\n          echo keep-2\n") + "      - run: echo after\n",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			covblocksQuery = "latest"
			dir := fixtureRepo(t, covWorkflow(c.in))
			var calls []call
			var out bytes.Buffer
			changed, pinned, err := fixRepo(&out, dir, "github.com/o/r", fakeCovGo(&calls))
			if err != nil {
				t.Fatal(err)
			}
			wf := filepath.Join(dir, ".github", "workflows", "ci.yml")
			if got := readFile(t, wf); got != covWorkflow(c.want) {
				t.Errorf("workflow:\n%s\nwant:\n%s\noutput:\n%s", got, covWorkflow(c.want), out.String())
			}
			wantChanged := []string{"tools/covblocks/go.mod", "tools/covblocks/go.sum", ".github/workflows/ci.yml"}
			if strings.Join(changed, ",") != strings.Join(wantChanged, ",") {
				t.Errorf("changed = %v, want %v", changed, wantChanged)
			}
			wantPin := "pinned github.com/go-fleettools/fleettools/cmd/covblocks@latest → " + injectedVersion
			if len(pinned) != 1 || pinned[0] != wantPin {
				t.Errorf("pinned = %q, want %q", pinned, wantPin)
			}
			wantCalls := []call{
				{"covblocks", "mod init github.com/o/r/tools/covblocks"},
				{"covblocks", "mod edit -go=1.24"},
				{"covblocks", "get -tool github.com/go-fleettools/fleettools/cmd/covblocks@latest"},
				{"covblocks", "mod tidy"},
			}
			if len(calls) != len(wantCalls) {
				t.Fatalf("calls = %v, want %v", calls, wantCalls)
			}
			for i := range calls {
				if calls[i] != wantCalls[i] {
					t.Errorf("call %d = %v, want %v", i, calls[i], wantCalls[i])
				}
			}

			// the second run changes nothing, and the audit has nothing left to say
			before := readFile(t, wf)
			calls = nil
			out.Reset()
			changed, pinned, err = fixRepo(&out, dir, "github.com/o/r", fakeCovGo(&calls))
			if err != nil {
				t.Fatal(err)
			}
			if len(changed) != 0 || len(pinned) != 0 || len(calls) != 0 {
				t.Errorf("second run changed %v pinned %v ran %v", changed, pinned, calls)
			}
			if after := readFile(t, wf); after != before {
				t.Errorf("second run rewrote the workflow:\n%s", after)
			}
			fs, err := Audit("ci.yml", []byte(before))
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range fs {
				if f.Rule == "cover-total-rounded" {
					t.Errorf("audit still reports %v", f)
				}
			}
		})
	}
}

func TestFixCoverGateInlineRunWithProfileInAnEarlierStep(t *testing.T) {
	covblocksQuery = "latest"
	wfText := covWorkflow("      - run: go test -coverprofile=cover.out ./...\n" +
		"      - run: test \"$(go tool cover -func=cover.out | tail -1 | awk '{print $3}')\" = \"100.0%\"\n")
	dir := fixtureRepo(t, wfText)
	var calls []call
	var out bytes.Buffer
	if _, _, err := fixRepo(&out, dir, "github.com/o/r", fakeCovGo(&calls)); err != nil {
		t.Fatal(err)
	}
	want := covWorkflow("      - run: go test -coverprofile=cover.out ./...\n      - run: " + covCmd + "\n")
	if got := readFile(t, filepath.Join(dir, ".github", "workflows", "ci.yml")); got != want {
		t.Errorf("got:\n%s\nwant:\n%s\n%s", got, want, out.String())
	}
}

func TestFixCoverGateRefusals(t *testing.T) {
	gate := "          test \"$(go tool cover -func=cover.out | tail -1 | awk '{print $3}')\" = \"100.0%\" || exit 1\n"
	cases := []struct {
		name     string
		workflow string
		reason   string
	}{
		{"no coverprofile", covWorkflow("      - name: cover\n        run: |\n" + gate), "no go test -coverprofile"},
		{"two profiles", covWorkflow("      - name: cover\n        run: |\n          go test -coverprofile=a.out ./a\n          go test -coverprofile=b.out ./b\n" + gate), "more than one coverprofile"},
		{"coverprofile with a space is still one", covWorkflow("      - name: cover\n        run: |\n          go test -coverprofile cover.out ./a\n          go test --coverprofile=cover.out ./b\n          test \"$(go tool cover -func=other.out | tail -1 | awk '{print $3}')\" = \"100.0%\"\n"), "reads other.out, not the profile cover.out"},
		{"profile is not a plain path", covWorkflow("      - name: cover\n        run: |\n          go test -coverprofile=$OUT ./...\n" + gate), "is not a plain path"},
		{"threshold 90", covWorkflow(covStep("          awk -v p=\"$(go tool cover -func=cover.out | tail -1 | awk '{print $3+0}')\" 'BEGIN { if (p < 90) exit 1 }'\n")), "threshold is 90"},
		{"threshold 99.5 string", covWorkflow(covStep("          test \"$(go tool cover -func=cover.out | tail -1 | awk '{print $3}')\" = \"99.5%\"\n")), "threshold is 99.5"},
		{"threshold variable", covWorkflow(covStep("          test \"$(go tool cover -func=cover.out | tail -1 | awk '{print $3+0}')\" -ge \"$MIN\" || exit 1\n")), "threshold is a variable"},
		{"no comparison with 100", covWorkflow(covStep("          go tool cover -func=cover.out | tail -1\n")), "only print the table"},
		{"shares its line with a push", covWorkflow(covStep("          docker push img && test \"$(go tool cover -func=cover.out | tail -1 | awk '{print $3}')\" = \"100.0%\"\n")), "unrelated work (docker)"},
		{"shares its line with go test", covWorkflow(covStep("          go test ./... && test \"$(go tool cover -func=cover.out | tail -1 | awk '{print $3}')\" = \"100.0%\"\n")), "unrelated work (go)"},
		{"heredoc", covWorkflow(covStep("          cat <<EOF && test \"$(go tool cover -func=cover.out | tail -1 | awk '{print $3}')\" = \"100.0%\"\n          x\n          EOF\n")), "unrelated work (cat)"},
		{"heredoc on the gate line", covWorkflow(covStep("          test \"$(go tool cover -func=cover.out | tail -1 | awk '{print $3}')\" = \"100.0%\" || exit 1 <<EOF\n          x\n          EOF\n")), "holds a heredoc"},
		{"if without fi", covWorkflow(covStep("          if [ \"$(go tool cover -func=cover.out | tail -1 | awk '{print $3}')\" != \"100.0%\" ]; then exit 1\n")), "has no fi"},
		{"tee", covWorkflow(covStep("          go tool cover -func=cover.out | tee func.txt | tail -1 | grep -q 100.0%\n")), "also displayed (tee)"},
		{"step summary", covWorkflow(covStep("          test \"$(go tool cover -func=cover.out | tail -1 | awk '{print $3}')\" = \"100.0%\" || echo bad >> \"$GITHUB_STEP_SUMMARY\"\n")), "GITHUB_STEP_SUMMARY"},
		{"badge", covWorkflow(covStep("          test \"$(go tool cover -func=cover.out | tail -1 | awk '{print $3}')\" = \"100.0%\" || echo badge\n")), "badge"},
		{"redirect to a file", covWorkflow(covStep("          test \"$(go tool cover -func=cover.out | tail -1 | awk '{print $3}')\" = \"100.0%\" 2>err.txt\n")), "written to err.txt"},
		{"total used afterwards", covWorkflow(covStep("          pct=$(go tool cover -func=cover.out | grep '^total:' | awk '{print $3}' | sed 's/%//')\n          awk -v p=\"$pct\" 'BEGIN { if (p < 100) exit 1 }'\n          echo \"coverage is $pct\"\n")), "reads a variable the gate sets"},
		{"expression in the gate", covWorkflow(covStep("          test \"$(go tool cover -func=cover.out | tail -1 | awk '{print $3}')\" = \"100.0%\" || echo \"${{ github.sha }}\"\n")), "${{ }} expression"},
		{"reusable workflow", "on: workflow_call\njobs:\n  test:\n    runs-on: ubuntu-latest\n    steps:\n      - uses: actions/checkout@v4\n" + covStep(gate), "reusable"},
		{"no checkout", "on: push\njobs:\n  test:\n    runs-on: ubuntu-latest\n    steps:\n" + covStep(gate), "no actions/checkout"},
		{"folded scalar", covWorkflow("      - name: cover\n        run: >\n" + covTest + gate), "folded or quoted"},
		{"container", "on: push\njobs:\n  test:\n    runs-on: ubuntu-latest\n    container: golang:1\n    steps:\n      - uses: actions/checkout@v4\n" + covStep(gate), "container"},
		{"anchored step", covWorkflow("      - &c\n        name: cover\n        run: |\n" + covTest + gate), "anchor"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			covblocksQuery = "latest"
			dir := fixtureRepo(t, c.workflow)
			var calls []call
			var out bytes.Buffer
			changed, pinned, err := fixRepo(&out, dir, "github.com/o/r", fakeCovGo(&calls))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out.String(), "ci.yml:") || !strings.Contains(out.String(), " not rewritten: ") || !strings.Contains(out.String(), c.reason) {
				t.Errorf("output lacks a refusal naming %q:\n%s", c.reason, out.String())
			}
			if got := readFile(t, filepath.Join(dir, ".github", "workflows", "ci.yml")); got != c.workflow {
				t.Errorf("a refused gate changed the file:\n%s", got)
			}
			if len(changed) != 0 || len(pinned) != 0 || len(calls) != 0 {
				t.Errorf("a refusal wrote %v, pinned %v, ran go %v", changed, pinned, calls)
			}
			if _, err := os.Stat(filepath.Join(dir, "tools")); err == nil {
				t.Error("a refusal made tools/")
			}
		})
	}
}

func TestFixCoverGateRefusalPointsAtTheGateLine(t *testing.T) {
	dir := fixtureRepo(t, covWorkflow(covStep("          go tool cover -func=cover.out | tail -1\n")))
	var out bytes.Buffer
	if _, _, err := fixRepo(&out, dir, "github.com/o/r", fakeCovGo(new([]call))); err != nil {
		t.Fatal(err)
	}
	// 8 lines of header and checkout, name, run:, the go test line, then the gate
	if want := "ci.yml:12 not rewritten: "; !strings.Contains(out.String(), want) {
		t.Errorf("output %q does not start with %q", out.String(), want)
	}
}

func TestFixCoverGateReusesAnExistingSideModule(t *testing.T) {
	covblocksQuery = "latest"
	dir := fixtureRepo(t, covWorkflow(covStep("          if [ \"$(go tool cover -func=cover.out | tail -1 | awk '{print $3}')\" != \"100.0%\" ]; then exit 1; fi\n")))
	mdir := filepath.Join(dir, "tools", "covblocks")
	if err := os.MkdirAll(mdir, 0o755); err != nil {
		t.Fatal(err)
	}
	gm := "module github.com/o/r/tools/covblocks\n\ngo 1.24\n\nrequire github.com/go-fleettools/fleettools v0.9.0\n\ntool github.com/go-fleettools/fleettools/cmd/covblocks\n"
	if err := os.WriteFile(filepath.Join(mdir, "go.mod"), []byte(gm), 0o644); err != nil {
		t.Fatal(err)
	}
	var calls []call
	var out bytes.Buffer
	changed, pinned, err := fixRepo(&out, dir, "github.com/o/r", fakeCovGo(&calls))
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 0 || len(pinned) != 0 {
		t.Errorf("an existing module was touched: calls %v pinned %v", calls, pinned)
	}
	if strings.Join(changed, ",") != ".github/workflows/ci.yml" {
		t.Errorf("changed = %v, output %q", changed, out.String())
	}
	if got := readFile(t, filepath.Join(mdir, "go.mod")); got != gm {
		t.Errorf("go.mod changed:\n%s", got)
	}
}

func TestFixCoverGateRefusesAModuleWithoutTheTool(t *testing.T) {
	covblocksQuery = "latest"
	wf := covWorkflow(covStep("          if [ \"$(go tool cover -func=cover.out | tail -1 | awk '{print $3}')\" != \"100.0%\" ]; then exit 1; fi\n"))
	dir := fixtureRepo(t, wf)
	mdir := filepath.Join(dir, "tools", "covblocks")
	if err := os.MkdirAll(mdir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mdir, "go.mod"), []byte("module x/y\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var calls []call
	var out bytes.Buffer
	changed, _, err := fixRepo(&out, dir, "github.com/o/r", fakeCovGo(&calls))
	if err != nil {
		t.Fatal(err)
	}
	if len(changed) != 0 || len(calls) != 0 || !strings.Contains(out.String(), "has no tool directive") {
		t.Errorf("changed %v calls %v output %q", changed, calls, out.String())
	}
	if got := readFile(t, filepath.Join(dir, ".github", "workflows", "ci.yml")); got != wf {
		t.Error("the workflow changed")
	}
}

func TestFixCoverGateOneRefusedAndOneRewritten(t *testing.T) {
	covblocksQuery = "latest"
	good := "          test \"$(go tool cover -func=cover.out | tail -1 | awk '{print $3}')\" = \"100.0%\" || exit 1\n"
	bad := "          go tool cover -func=cover.out | tail -1\n"
	dir := fixtureRepo(t, covWorkflow(covStep(bad)+covStep(good)))
	var out bytes.Buffer
	changed, _, err := fixRepo(&out, dir, "github.com/o/r", fakeCovGo(new([]call)))
	if err != nil {
		t.Fatal(err)
	}
	if len(changed) != 3 {
		t.Errorf("changed = %v", changed)
	}
	want := covWorkflow(covStep(bad) + covStep("          "+covCmd+"\n"))
	if got := readFile(t, filepath.Join(dir, ".github", "workflows", "ci.yml")); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	if !strings.Contains(out.String(), "not rewritten: its go tool cover -func lines only print the table") {
		t.Errorf("the refusal is not reported: %q", out.String())
	}
}

func TestCommitMessageNamesWhatWasRewritten(t *testing.T) {
	const tail = "Written by wfaudit --fix (go-fleettools/fleettools).\n"
	pins := commitMessage(fixResult{changed: []string{"x"}, pinsDone: true})
	if !strings.HasPrefix(pins, "ci: read pinned tools from a tools/ side module, not go run/install pkg@version\n\n") || strings.Contains(pins, "covblocks") || !strings.HasSuffix(pins, tail) {
		t.Errorf("pins only:\n%s", pins)
	}
	gates := commitMessage(fixResult{changed: []string{"x"}, gates: 1})
	if !strings.HasPrefix(gates, "ci: gate coverage with covblocks --max 0") || strings.Contains(gates, "sum.golang.org") || !strings.HasSuffix(gates, tail) {
		t.Errorf("gates only:\n%s", gates)
	}
	both := commitMessage(fixResult{changed: []string{"x"}, pinsDone: true, gates: 2})
	if !strings.Contains(both, "sum.golang.org") || !strings.Contains(both, "`covblocks --max 0` counts uncovered blocks") || !strings.HasSuffix(both, tail) {
		t.Errorf("both:\n%s", both)
	}
}

func TestSkeletonKeepsCommandsAndDropsQuotedText(t *testing.T) {
	got := skeleton(`x=$(go tool cover -func=c.out | awk '{print $3}') && echo "a $(date) b"`)
	for _, want := range []string{"x= ; go tool cover", "awk Q", "echo Q", " ; date"} {
		if !strings.Contains(got, want) {
			t.Errorf("skeleton %q lacks %q", got, want)
		}
	}
	if strings.Contains(got, "print") || strings.Contains(got, " a ") {
		t.Errorf("skeleton %q kept quoted text", got)
	}
	if !strings.Contains(skeleton("echo `date`"), "BACKTICK") {
		t.Error("a backtick is not flagged")
	}
}

func TestLogicalUnitsJoinContinuations(t *testing.T) {
	code := []string{"a \\", "  b", "c |", "d", "e 'x", "y'", "{ f;", "g; }", "h"}
	var starts []int
	for _, u := range logicalUnits(code) {
		starts = append(starts, u.start)
	}
	if got, want := strings.Join(strings.Fields(strings.Trim(strings.Replace(strings.Trim(fmtInts(starts), "[]"), ",", " ", -1), " ")), ","), "0,2,4,6,8"; got != want {
		t.Errorf("unit starts = %s, want %s", got, want)
	}
}

func fmtInts(v []int) string {
	var b strings.Builder
	b.WriteString("[")
	for i, n := range v {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(strings.TrimSpace(strings.Repeat(" ", 0) + itoa(n)))
	}
	b.WriteString("]")
	return b.String()
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var d []byte
	for ; n > 0; n /= 10 {
		d = append([]byte{byte('0' + n%10)}, d...)
	}
	return string(d)
}
