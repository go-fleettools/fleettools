package main

import (
	"strings"
	"testing"
)

// Review 584c (head e5841876). Each case is a document where yaml.v3 holds the
// claim in a comment; commentclaim must not say clean.
func review584cCheck(t *testing.T, cases []string) {
	t.Helper()
	for _, s := range cases {
		src := strings.ReplaceAll(s, "C", oracleClaim)
		o := yamlOracle(src)
		v := verdict(t, "a.yml", src)
		t.Logf("oracle=%s verdict=%s %q", o, v, s)
		if o != "comment" {
			t.Errorf("witness invalid: oracle=%s for %q", o, s)
			continue
		}
		if v == "clean" {
			t.Errorf("fail-open: %q", s)
		}
	}
}

// flowScalarStart (comments.go:1054) takes a ":" glued to the end of pre as a
// node start, but in flow context "a:'b" is one plain scalar (YAML 1.2.2 7.3.3,
// ns-plain-char: ":" followed by an ns-plain-safe character). The quote then
// opens a span in flowScan, eats the "[" on the line, and the depth reaches 0
// while yaml.v3 is still inside the flow mapping.
func TestReview584cFlowColonGluedQuote(t *testing.T) {
	review584cCheck(t, []string{
		"k: {a:'b, c: [\n  d'],\n  f: g\n  - 'x # C'\n  }\n",
	})
}

// flowScalarStart (comments.go:1065-1066) takes the last WORD of pre as a node
// property or "?" indicator without checking that a node starts before it: in
// "b &x 'c", "b !t 'c" and "b ? 'c" the anchor-, tag- and "?"-looking words are
// text of the plain scalar "b ...", so the quote is text too.
func TestReview584cFlowPropertyInPlain(t *testing.T) {
	review584cCheck(t, []string{
		"k: {a: b &x 'c, d: [\n  e'],\n  f: g\n  - 'x # C'\n  }\n",
		"k: {a: b !t 'c, d: [\n  e'],\n  f: g\n  - 'x # C'\n  }\n",
	})
}

// yamlStep (comments.go:926) cuts a line at its first " #" even inside a quoted
// key, so `"a: #": b` is read as `"a:`, which ends in a colon: yamlOpensPlain
// says the line opens no plain scalar, and the next deeper line, which yaml.v3
// reads as the continuation of b, is lexed as a "- " entry whose quote hides
// the comment.
func TestReview584cQuotedKeyHashCut(t *testing.T) {
	review584cCheck(t, []string{
		"\"a: #\": b\n  - 'x # C'\n",
		"'a: #': b\n  - 'x # C'\n",
		"k:\n  \"a: #\": b\n   - 'x # C'\n",
	})
}
