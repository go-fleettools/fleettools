package main

import "testing"

func covTotalFindings(t *testing.T, run string) []Finding {
	t.Helper()
	src := "on: push\npermissions:\n  contents: read\njobs:\n  j:\n    runs-on: ubuntu-latest\n    steps:\n" + run
	fs, err := Audit("w.yml", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	var out []Finding
	for _, f := range fs {
		if f.Rule == "cover-total-rounded" {
			out = append(out, f)
		}
	}
	return out
}

func TestCoverTotalRounded(t *testing.T) {
	cases := []struct {
		name string
		step string
		want []int // expected finding lines; nil = none
	}{
		{"tail", "      - run: go tool cover -func=c.out | tail -1\n", []int{8}},
		{"grep total", "      - run: |\n          go tool cover -func=c.out | grep total: | grep -q 100.0%\n", []int{9}},
		{"awk total", "      - run: |\n          go test -coverprofile=c.out ./...\n          t=$(go tool cover -func=c.out | awk '/^total:/ {print $3}')\n          test \"$t\" = \"100.0%\"\n", []int{10}},
		{"compare 100 after file", "      - run: |\n          go tool cover -func=c.out > f.txt\n          if grep total: f.txt | grep -qv '100.0%'; then exit 1; fi\n", []int{9}},
		{"numeric compare", "      - run: |\n          cov=$(go tool cover -func=c.out | tail -n 1 | tr -d '%')\n          [ \"${cov%.*}\" -lt 100 ] && exit 1\n", []int{9}},
		{"covblocks", "      - run: go tool covblocks --max 0 c.out\n", nil},
		{"covblocks go run", "      - run: |\n          go test -coverprofile=c.out ./...\n          go run github.com/go-fleettools/fleettools/cmd/covblocks@v0.1.0 --max 0 c.out\n", nil},
		{"comment only", "      - run: |\n          # was: go tool cover -func=c.out | tail -1\n          go tool covblocks --max 0 c.out\n", nil},
		{"print for information", "      - run: go tool cover -func=c.out\n", nil},
		{"print and tee", "      - run: go tool cover -func=c.out | tee cover.txt\n", nil},
		{"heredoc body", "      - run: |\n          cat <<EOF\n          go tool cover -func=c.out | tail -1\n          EOF\n", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := covTotalFindings(t, c.step)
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
			}
		})
	}
}
