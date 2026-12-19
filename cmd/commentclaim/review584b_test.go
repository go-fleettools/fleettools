package main

import (
	"strings"
	"testing"

	yaml "go.yaml.in/yaml/v3"
)

func yamlUnmarshalForReview(b []byte, v any) error { return yaml.Unmarshal(b, v) }

// Review 584b: an unquoted backslash is skipped with the byte after it (line
// 741, a shell rule), and the skip bypasses yamlState.step, so a plain scalar
// that starts with "\ " leaves ys.plain false and the quote after it opens a
// span that hides the comment. YAML 1.2.2 7.3.3: "\" is a valid ns-plain-first,
// and a plain scalar has no escapes.
func TestReview584bBackslashPlainHidesComment(t *testing.T) {
	for _, s := range []string{
		"k: \\ 'x # C'\n",
		"- \\ 'x # C'\n",
		"\\ 'x # C'\n",
		"k: \\\t'x # C'\n",
		"k: [\\ 'x # C']\n",
		"k: \\ \"x # C\"\n",
	} {
		src := strings.ReplaceAll(s, "C", oracleClaim)
		o := yamlOracle(src)
		v := verdict(t, "a.yml", src)
		t.Logf("oracle=%s verdict=%s %q", o, v, src)
		if o == "comment" && v == "clean" {
			t.Errorf("fail-open: %q", src)
		}
	}
}

// Witness 2: in flow context flowScan opens a span at any quote after a blank,
// even inside a plain scalar (b 'c). The span runs to the next line and eats
// the "[" it should count, then the "]" takes the depth to 0 while yaml.v3 is
// still inside the flow mapping: the multi-line plain scalar "g - 'x" is not
// seen as a continuation (yCont false) and the quote hides the comment.
func TestReview584bFlowQuoteInPlainMiscounts(t *testing.T) {
	src := strings.ReplaceAll("k: {a: b 'c, d: [\n  e'],\n  f: g\n  - 'x # C'\n  }\n", "C", oracleClaim)
	var v map[string]map[string]any
	if err := yamlUnmarshalForReview([]byte(src), &v); err != nil {
		t.Fatalf("yaml.v3 rejects the witness: %v", err)
	}
	t.Logf("yaml.v3 values: %q", v)
	if got := v["k"]["f"]; got != "g - 'x" {
		t.Fatalf("yaml.v3 reads f as %q", got)
	}
	if yamlOracle(src) != "comment" {
		t.Fatal("oracle does not see the comment")
	}
	if verdict(t, "a.yml", src) == "clean" {
		t.Errorf("fail-open: %q", src)
	}
}

func TestReview584bProbes(t *testing.T) {
	for _, s := range []string{
		"k: [a 'b, [\n  c'],\n  d\n  - 'x # C'\n  ]\n",
		"k: [a 'b, [\n  c'],\n  d\n  : 'x # C'\n  ]\n",
		"k: {a: b 'c, d: [\n  e'],\n  f: g\n  - 'x # C'\n  }\n",
		"k: [a \"b, [\n  c\"],\n  d\n  - 'x # C'\n  ]\n",
		"k: a\r  - 'x # C'\n",
		"k: [a,\r  - 'x # C']\n",
		"k: \"a\\\n  - 'x # C'\n",
		"k: >\n  a\n- 'x # C'\n",
	} {
		src := strings.ReplaceAll(s, "C", oracleClaim)
		o := yamlOracle(src)
		v := verdict(t, "a.yml", src)
		t.Logf("oracle=%s verdict=%s %q", o, v, src)
		if o == "comment" && v == "clean" {
			t.Errorf("fail-open: %q", src)
		}
	}
}
