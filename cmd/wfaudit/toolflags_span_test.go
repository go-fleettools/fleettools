package main

import (
	"strings"
	"testing"
)

// The rewrite locates its span by searching the text, the pins were validated
// on a parsed segment: when a line holds a second go run, or the package text
// elsewhere, the two disagree and the step must be left alone.
func TestFixLeavesAnAmbiguousLineAlone(t *testing.T) {
	for name, step := range map[string]string{
		"a refused command before a droppable one":  "go run -exec sandbox " + toolPin + " a ; go run -v " + toolPin + " b",
		"a local program before a pinned one":       "go run ./local --target " + toolPin + " --danger && go run -v " + toolPin + " x",
		"intermediate commands and a stray mention": "go run ./a ; rm -rf build ; notify --msg " + toolPin + " --danger ; go run -v " + toolPin,
		"two pinned run commands":                   "go run " + toolPin + " a && go run " + toolPin + " b",
		"two pinned installs":                       "go install " + toolPin + " && go install " + toolPin,
		"the package in an argument":                "go run " + toolPin + " --self " + toolPin,
	} {
		wf, report := fixOne(t, step)
		if !strings.Contains(wf, step) || strings.Contains(wf, "tool -n") {
			t.Errorf("%s: step was rewritten:\n%s", name, wf)
		}
		if !strings.Contains(report, "left alone: ci.yml:8 ") {
			t.Errorf("%s: no file:line report: %q", name, report)
		}
		if strings.Contains(report, "dropping") {
			t.Errorf("%s: report claims a drop: %q", name, report)
		}
	}
}

// TestRewriteDeletesOnlyDroppedFlagsAndVersion: for every rewritten step, the
// text around the command is untouched and the command itself becomes exactly
// the go tool call, so the deleted bytes are the dropped flags and @version.
func TestRewriteDeletesOnlyDroppedFlagsAndVersion(t *testing.T) {
	const call = `"$(go -C "${{ github.workspace }}/tools/fuzzrun" tool -n github.com/go-fleettools/fuzzrun)"`
	for _, head := range []string{"", "set -e; ", "FOO=1 ", "echo a && "} {
		for _, flags := range []string{"", "-v ", "-v -v "} {
			for _, rest := range []string{"", " a b", " --x=1 && echo done", " | cat"} {
				step := head + "go run " + flags + toolPin + rest
				wf, report := fixOne(t, step)
				want := head + call + rest
				if head == "" {
					want = "env " + want // `run: "$(...)"` would open a YAML scalar
				}
				if !strings.Contains(wf, "- run: "+want+"\n") {
					t.Errorf("%q: want %q in\n%s", step, want, wf)
				}
				if (flags != "") != strings.Contains(report, "dropping "+strings.TrimSpace(flags)+": ci.yml:8") {
					t.Errorf("%q: report %q does not match the dropped flags", step, report)
				}
			}
		}
	}
}

// TestSpanRefusalGuards holds each guard of spanRefusal on its own, so that no
// guard is carried by another one.
func TestSpanRefusalGuards(t *testing.T) {
	const a = "p/x@v1"
	for _, c := range []struct {
		name, block, verb string
		args, dropped     []string
		refuse            bool
	}{
		{"one run", "go run p/x@v1 a", "run", []string{a}, nil, false},
		{"one run with -v", "go run -v p/x@v1", "run", []string{a}, []string{"-v"}, false},
		{"folded line", "go run \\\n  -v \\\n  p/x@v1", "run", []string{a}, []string{"-v"}, false},
		{"two verbs", "go run p/x@v1 && go install q", "run", []string{a}, nil, true},
		{"two verbs, package once", "go build && go run p/x@v1", "run", []string{a}, nil, false},
		{"install twice", "go install p/x@v1 && go install p/x@v1", "install", []string{a}, nil, true},
		{"package twice", "go run p/x@v1 p/x@v1", "run", []string{a}, nil, true},
		{"package before the verb", "echo p/x@v1; go run ./l", "run", []string{a}, nil, true},
		{"extra word between", "go run -exec s p/x@v1", "run", []string{a}, nil, true},
		{"unvalidated flag between", "go run -v -x p/x@v1", "run", []string{a}, []string{"-v"}, true},
		{"missing flag between", "go run p/x@v1", "run", []string{a}, []string{"-v"}, true},
		{"install ignores the between text", "go install -trimpath p/x@v1", "install", []string{a}, nil, false},
	} {
		if got := spanRefusal(c.block, c.verb, c.args, c.dropped); (got != "") != c.refuse {
			t.Errorf("%s: spanRefusal = %q, refuse want %v", c.name, got, c.refuse)
		}
	}
}

// A package named before go run cannot be the one go run takes: the span
// between them would be reversed, so the refusal must say so by value (a
// removed check would slice backwards and crash instead).
func TestSpanRefusalNamesAPackageBeforeGoRun(t *testing.T) {
	const pkg = "github.com/o/p/cmd/a@v1.0.0"
	var got string
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("spanRefusal panicked: %v", r)
			}
		}()
		got = spanRefusal("echo "+pkg+" ; go run", "run", []string{pkg}, nil)
	}()
	if !strings.Contains(got, "comes before go run") {
		t.Errorf("spanRefusal = %q, want the comes-before-go-run refusal", got)
	}
}
