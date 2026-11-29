package main

import (
	"strings"
	"testing"
)

func goRunFindings(t *testing.T, run string) []Finding {
	t.Helper()
	src := "on: push\npermissions:\n  contents: read\njobs:\n  j:\n    runs-on: ubuntu-latest\n    steps:\n" + run
	fs, err := Audit("w.yml", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	var out []Finding
	for _, f := range fs {
		if f.Rule == "go-run-version" {
			out = append(out, f)
		}
	}
	return out
}

func TestGoRunVersion(t *testing.T) {
	cases := []struct {
		name string
		step string
		want []int // expected finding lines; nil = none
	}{
		{"plain", "      - run: go run github.com/x/y/cmd/z@v1.2.3\n", []int{8}},
		{"latest", "      - run: go run github.com/x/y/cmd/z@latest -flag\n", []int{8}},
		{"block", "      - run: |\n          echo hi\n          go run github.com/x/y/cmd/z@v1.2.3 a b\n", []int{10}},
		{"and chain", "      - run: make && go run example.com/z@v1\n", []int{8}},
		{"semicolon", "      - run: echo a; go run example.com/z@v1; echo b\n", []int{8}},
		{"pipe", "      - run: echo a | go run example.com/z@v1\n", []int{8}},
		{"subshell", "      - run: x=$(go run example.com/z@v1)\n", []int{8}},
		{"env prefix", "      - run: GOFLAGS=-mod=mod CGO_ENABLED=0 go run example.com/z@v1\n", []int{8}},
		{"flags", "      - run: go run -tags integration -mod=mod example.com/z@v1\n", []int{8}},
		{"continuation", "      - run: |\n          go run \\\n            example.com/z@v1\n", []int{9}},
		{"two", "      - run: |\n          go run a.com/x@v1\n          go run b.com/y@v2\n", []int{9, 10}},
		{"go tool", "      - run: go tool covblocks\n", nil},
		{"local", "      - run: go run ./cmd/local\n", nil},
		{"local with at arg", "      - run: go run ./cmd/local user@host\n", nil},
		{"go test", "      - run: go test ./... -run example.com/z@v1\n", nil},
		{"go install", "      - run: go install example.com/z@v1\n", nil},
		{"uses only", "      - uses: actions/checkout@v4\n", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := goRunFindings(t, c.step)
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
				if !strings.Contains(f.Message, "tool") || !strings.Contains(f.Message, "go tool X") {
					t.Errorf("message does not name the fix: %s", f.Message)
				}
			}
		})
	}
}

func TestGoRunVersionIgnoresCommentsAndHeredocs(t *testing.T) {
	cases := []struct {
		name string
		step string
		want []int
	}{
		{"comment line", "      - run: |\n          # covblocks is a `tool` of the bench module: `go run pkg@version`\n          go test ./...\n", nil},
		{"indented comment", "      - run: |\n            # go run example.com/z@v1\n            make\n", nil},
		{"trailing comment", "      - run: make # then go run example.com/z@v1\n", nil},
		{"comment then real", "      - run: |\n          # not this: go run a.com/x@v1\n          go run b.com/y@v2\n", []int{10}},
		{"hash in double quotes", "      - run: |\n          go run example.com/z@v1 \"a # b\"\n", []int{9}},
		{"hash in single quotes", "      - run: |\n          echo 'x # y'; go run example.com/z@v1\n", []int{9}},
		{"hash inside word", "      - run: go run example.com/z@v1#frag\n", []int{8}},
		{"heredoc body", "      - run: |\n          cat <<EOF > f\n          go run example.com/z@v1\n          EOF\n          make\n", nil},
		{"quoted heredoc", "      - run: |\n          cat <<'EOF'\n          go run example.com/z@v1\n          EOF\n", nil},
		{"after heredoc", "      - run: |\n          cat <<-EOF\n          go run a.com/x@v1\n          EOF\n          go run b.com/y@v2\n", []int{12}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := goRunFindings(t, c.step)
			if len(got) != len(c.want) {
				t.Fatalf("got %d findings %v, want lines %v", len(got), got, c.want)
			}
			for i, f := range got {
				if f.Line != c.want[i] {
					t.Errorf("finding %d at line %d, want %d", i, f.Line, c.want[i])
				}
			}
		})
	}
}
