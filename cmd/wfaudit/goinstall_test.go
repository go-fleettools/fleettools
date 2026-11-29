package main

import (
	"strings"
	"testing"
)

func ruleFindings(t *testing.T, rule, run string) []Finding {
	t.Helper()
	src := "on: push\npermissions:\n  contents: read\njobs:\n  j:\n    runs-on: ubuntu-latest\n    steps:\n" + run
	fs, err := Audit("w.yml", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	var out []Finding
	for _, f := range fs {
		if f.Rule == rule {
			out = append(out, f)
		}
	}
	return out
}

func TestGoInstallVersion(t *testing.T) {
	cases := []struct {
		name string
		step string
		want []int // expected finding lines; nil = none
	}{
		{"plain", "      - run: go install github.com/x/y/cmd/z@v1.2.3\n", []int{8}},
		{"latest", "      - run: go install github.com/x/y/cmd/z@latest\n", []int{8}},
		{"block", "      - run: |\n          echo hi\n          go install github.com/x/y/cmd/z@v1.2.3\n", []int{10}},
		{"env prefix", "      - run: GOTOOLCHAIN=auto GOBIN=/tmp/b go install example.com/z@v1\n", []int{8}},
		{"flags", "      - run: go install -trimpath -ldflags \"-s -w\" example.com/z@v1\n", []int{8}},
		{"two packages", "      - run: go install a.com/x@v1 b.com/y@v2\n", []int{8, 8}},
		{"chain", "      - run: make && go install example.com/z@v1 && echo ok\n", []int{8}},
		{"subshell", "      - run: (cd x && go install example.com/z@v1)\n", []int{8}},
		{"continuation", "      - run: |\n          go install \\\n            example.com/z@v1\n", []int{9}},
		{"two lines", "      - run: |\n          go install a.com/x@v1\n          go install b.com/y@v2\n", []int{9, 10}},
		{"comment", "      - run: |\n          # go install example.com/z@v1\n          make\n", nil},
		{"heredoc", "      - run: |\n          cat <<EOF\n          go install example.com/z@v1\n          EOF\n", nil},
		// negative controls: the fixed forms and the local ones
		{"go install tool", "      - run: go install tool\n", nil},
		{"go install modfile", "      - run: go install -modfile=tools/x/go.mod example.com/z\n", nil},
		{"go install local", "      - run: go install ./...\n", nil},
		{"go install local cmd", "      - run: go install ./cmd/z\n", nil},
		{"go tool", "      - run: go tool -modfile=tools/x/go.mod example.com/z\n", nil},
		{"go run is the other rule", "      - run: go run example.com/z@v1\n", nil},
		{"go get", "      - run: go get example.com/z@v1\n", nil},
		{"uses only", "      - uses: actions/checkout@v4\n", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := ruleFindings(t, "go-install-version", c.step)
			if len(got) != len(c.want) {
				t.Fatalf("got %d findings %v, want lines %v", len(got), got, c.want)
			}
			for i, f := range got {
				if f.Line != c.want[i] {
					t.Errorf("finding %d at line %d, want %d", i, f.Line, c.want[i])
				}
				if f.Severity != Medium {
					t.Errorf("severity %v, want MEDIUM", f.Severity)
				}
				if !strings.Contains(f.Message, "go install tool") || !strings.Contains(f.Message, "wfaudit --fix") {
					t.Errorf("message does not name the fix: %s", f.Message)
				}
			}
		})
	}
}

// A go run is not reported as an install and the other way round.
func TestGoRunAndInstallAreSeparateRules(t *testing.T) {
	step := "      - run: |\n          go run a.com/x@v1\n          go install b.com/y@v2\n"
	if got := ruleFindings(t, "go-run-version", step); len(got) != 1 || got[0].Line != 9 {
		t.Errorf("go-run-version: %v", got)
	}
	if got := ruleFindings(t, "go-install-version", step); len(got) != 1 || got[0].Line != 10 {
		t.Errorf("go-install-version: %v", got)
	}
}
