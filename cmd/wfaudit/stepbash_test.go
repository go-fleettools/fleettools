package main

import (
	"testing"

	"go.yaml.in/yaml/v3"
)

// TestStepBash holds both sides of stepBash, including a step with no shell:
// key or a non-scalar one, which must answer false and not crash.
func TestStepBash(t *testing.T) {
	cases := []struct {
		name, step string
		want       bool
	}{
		{"no shell key", "run: go test\n", false},
		{"shell bash", "shell: bash\nrun: go test\n", true},
		{"shell bash -e {0}", "shell: bash -e {0}\nrun: go test\n", true},
		{"shell sh", "shell: sh\nrun: go test\n", false},
		{"shell pwsh", "shell: pwsh\nrun: go test\n", false},
		{"shell empty", "shell: ''\nrun: go test\n", false},
		{"shell bashx", "shell: bashx\nrun: go test\n", false},
		{"shell alias to bash", "a: &b bash\nshell: *b\n", true},
		{"step not a mapping", "- bash\n", false},
		{"shell a list", "shell: [bash]\nrun: go test\n", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var doc yaml.Node
			if err := yaml.Unmarshal([]byte(c.step), &doc); err != nil {
				t.Fatal(err)
			}
			got, panicked := func() (got, panicked bool) {
				defer func() {
					if recover() != nil {
						panicked = true
					}
				}()
				return stepBash(doc.Content[0]), false
			}()
			if panicked {
				t.Fatalf("stepBash panicked on %q", c.step)
			}
			if got != c.want {
				t.Fatalf("stepBash(%q) = %v, want %v", c.step, got, c.want)
			}
		})
	}
}
