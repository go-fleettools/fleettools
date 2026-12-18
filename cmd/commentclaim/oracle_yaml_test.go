package main

import (
	"io"
	"strings"
	"testing"

	yaml "go.yaml.in/yaml/v3"
)

// The YAML oracle (round 21). Twenty-one review rounds found the same kind of
// hole one input at a time; this test compares the YAML lexer with yaml.v3, the
// reference parser, over every 3-line document built from an alphabet of the
// shapes the reviews used. A fail-open is a document where yaml.v3 puts the
// claim in a comment and commentclaim says clean. There must be none. A false
// refusal (commentclaim refuses, yaml.v3 sees no comment) is allowed and counted.

const oracleClaim = "this guard always refuses, no escape"

// yamlOracle reports "comment" when yaml.v3 parses src and holds the claim in a
// comment, "nocomment" when it parses and does not, "invalid" otherwise.
func yamlOracle(src string) string {
	// yaml.Unmarshal reads the first document only and never parses what follows
	// it, so a stream is decoded to its end: every document, every error.
	var docs []*yaml.Node
	dec := yaml.NewDecoder(strings.NewReader(src))
	for {
		n := new(yaml.Node)
		err := dec.Decode(n)
		if err == io.EOF {
			break
		}
		if err != nil {
			return "invalid"
		}
		docs = append(docs, n)
	}
	n := yaml.Node{Content: docs}
	var walk func(*yaml.Node) bool
	walk = func(x *yaml.Node) bool {
		for _, c := range []string{x.HeadComment, x.LineComment, x.FootComment} {
			if strings.Contains(c, oracleClaim) {
				return true
			}
		}
		for _, k := range x.Content {
			if walk(k) {
				return true
			}
		}
		return false
	}
	if walk(&n) {
		return "comment"
	}
	// yaml.v3 does not attach every comment to a node. A document that parses and
	// holds the claim in no scalar, key, tag or anchor holds it in a comment.
	// A flow collection splits a plain scalar at its commas, so the claim is in
	// the nodes when each of its comma-separated parts is.
	var text []string
	var collect func(*yaml.Node)
	collect = func(x *yaml.Node) {
		text = append(text, x.Value, x.Tag, x.Anchor)
		for _, k := range x.Content {
			collect(k)
		}
	}
	collect(&n)
	inNode := func(part string) bool {
		for _, s := range text {
			if strings.Contains(s, part) {
				return true
			}
		}
		return false
	}
	all := inNode(oracleClaim)
	if !all {
		all = true
		for _, part := range strings.Split(oracleClaim, ", ") {
			all = all && inNode(part)
		}
	}
	if strings.Contains(src, oracleClaim) && !all {
		return "comment"
	}
	return "nocomment"
}

// flowLines is the alphabet of the flow-collection enumeration (round 23): the
// openers, the deeper and shallower entries, and the lines that start with an
// indicator or a node property before a quoted span, in 5-line documents.
var flowLines = []string{
	"k: {", "k: [", "- [", "k:", "- k:", "  c: d,", "   c: d,", "     e", "    e", "  a,",
	"]", "}", "  ]", "k: \"q", "    z: w\"", "  - 'x # C'", "  &y 'x # C'", "  ? 'x # C'",
	" &y 'x # C'", "  !t 'x # C'", "  : 'x # C'", "k: a", "  b",
}

// quoteKeyLines is the alphabet of the round-24 enumeration: plain keys and
// entries that hold a quote or a comma before a flow opener, a document-marker
// lookalike, and the lines that carry the claim.
var quoteKeyLines = []string{
	"a 'b: [", "a,'b: [", "a 'b", "k: [",
	"---x", "...x", "   c: d,", "     e", "  &y 'x # C'", "]", "}", "  ]",
	"k: {a: b 'c, d: [", "  e'],", "  f: g", "  - 'x # C'", "  }",
	"k: \\ 'x # C'",
	"k: {a:'b, c: [", "k: {a: b &x 'c, d: [", "k: {a: b !t 'c, d: [",
	"\"a: #\": b", "'a: #': b",
}

// TestYAMLOracleFlowNoFailOpen enumerates every 5-line document over flowLines.
func TestYAMLOracleFlowNoFailOpen(t *testing.T) {
	if testing.Short() {
		t.Skip("5-line enumeration: several million documents")
	}
	enumerateFlow(t, flowLines)
}

// TestYAMLOracleQuoteKeysNoFailOpen enumerates every 5-line document over
// quoteKeyLines (a quote inside a plain key, round 24).
func TestYAMLOracleQuoteKeysNoFailOpen(t *testing.T) {
	if testing.Short() {
		t.Skip("5-line enumeration: about a million documents")
	}
	enumerateFlow(t, quoteKeyLines)
}

func enumerateFlow(t *testing.T, flowLines []string) {
	t.Helper()
	total, comment, open := 0, 0, 0
	var gen func(prefix []string)
	gen = func(prefix []string) {
		if len(prefix) == 5 {
			src := strings.ReplaceAll(strings.Join(prefix, "\n")+"\n", "C", oracleClaim)
			if !strings.Contains(src, oracleClaim) {
				return
			}
			total++
			if yamlOracle(src) != "comment" {
				return
			}
			comment++
			if verdict(t, "a.yml", src) == "clean" {
				open++
				if open <= 20 {
					t.Errorf("fail-open: %q", src)
				}
			}
			return
		}
		for _, l := range flowLines {
			gen(append(prefix[:len(prefix):len(prefix)], l))
		}
	}
	gen(nil)
	t.Logf("documents %d, oracle-comment %d, FAIL-OPEN %d", total, comment, open)
	if open > 0 {
		t.Errorf("%d fail-opens over the 5-line enumeration", open)
	}
	if comment == 0 {
		t.Fatal("the oracle found no comment anywhere: the enumeration measures nothing")
	}
}

var oracleLines = []string{
	"k: a", "k:", "j: a", "  a", " a", "   a", "    a", "a",
	"k: |", "k: !!str |", "k: &a >-", "- |", "- a", "? |", "k: a |", "k: [a,", "  b]", "- k: a",
	"  - 'x # C'", " - 'x # C'", "   - 'x # C'", "    - 'x # C'", "- 'x # C'",
	"  ? 'x # C'", "  &y 'x # C'", " &y 'x # C'", "  !t 'x # C'", "  : 'x # C'", " : 'x # C'",
	"  # c", "",
	"k: | # C", "- | # C", "? | # C", "k: !!str | # C", "k: &a >- # C", "k: >2- # C", "k: [a, # C",
	" \t- 'x # C'", "\t- 'x # C'",
	"k: x >y", "k: a >2", "k: a -", "k: a [", "  b -", "  - a", "  k: a",
}

func TestYAMLOracleNoFailOpen(t *testing.T) {
	total, valid, comment, open, falseRefusal := 0, 0, 0, 0, 0
	for _, a := range oracleLines {
		for _, b := range oracleLines {
			for _, c := range oracleLines {
				src := strings.ReplaceAll(a+"\n"+b+"\n"+c+"\n", "C", oracleClaim)
				total++
				o := yamlOracle(src)
				if o == "invalid" {
					continue
				}
				valid++
				v := verdict(t, "a.yml", src)
				if o == "comment" {
					comment++
					if v == "clean" {
						open++
						if open <= 20 {
							t.Errorf("fail-open: yaml.v3 sees a comment, commentclaim says clean: %q", src)
						}
					}
				} else if v == "refuse" && strings.Contains(src, oracleClaim) {
					falseRefusal++
				}
			}
		}
	}
	t.Logf("documents %d, valid %d, oracle-comment %d, FAIL-OPEN %d, false refusals %d", total, valid, comment, open, falseRefusal)
	if open > 0 {
		t.Errorf("%d fail-opens over the enumeration", open)
	}
	if comment == 0 {
		t.Fatal("the oracle found no comment anywhere: the enumeration measures nothing")
	}
}

// FuzzYAMLOracle is FuzzExtract against yaml.v3: no input may be a fail-open.
func FuzzYAMLOracle(f *testing.F) {
	for _, s := range []string{
		"k:\n  foo\n - 'x # C'\n", "- k:\n    foo\n   - 'x # C'\n", "  a\n- a\n- 'x # C'\n",
		"k: x >y\n  - 'b # C 'c\n", "k: a\n  b -\n  - 'x # C'\n", "k: | # C\n  text\n", "k:\n  - 'b # C'\n",
		"k: {\n   c: d,\n     e\n  &y 'x # C'\n}\n", "k: [\n   c: d,\n     e\n  !t 'x # C'\n]\n",
		"- [\n   c: d,\n     e\n  - 'x # C'\n  ]\n",
		"k: {\n   c: d,\n     e\n  &y 'x # C '\n}\n", "k: [\n   c: d,\n     e\n  !t 'x # C '\n]\n",
		"- [\n   c: d,\n     e\n  - 'x # C '\n  ]\n",
	} {
		f.Add(strings.ReplaceAll(s, "C", oracleClaim))
	}
	f.Fuzz(func(t *testing.T, src string) {
		if len(src) > 2000 || !strings.Contains(src, oracleClaim) {
			return
		}
		// A claim the author quotes is a mention, not a claim (maskMentions): clean by design.
		// The claim opens a quoted span when a quote touches it and the same quote
		// occurs again on its line.
		// A claim whose first word is glued to a `!` or `&` is a tag or anchor name
		// followed by plain text: the node properties swallow part of it, so the
		// oracle cannot tell it from a comment.
		for _, ln := range strings.Split(src, "\n") {
			if i := strings.Index(ln, oracleClaim); i >= 0 {
				if w := strings.LastIndexAny(ln[:i], " \t"); strings.ContainsAny(ln[w+1:i], "!&") {
					return
				}
			}
		}
		for _, q := range []string{"\"", "'", "`"} {
			for _, ln := range strings.Split(src, "\n") {
				i := strings.Index(ln, oracleClaim)
				if i < 0 {
					continue
				}
				if (strings.Contains(ln[:i], "#") && strings.Index(ln, "#") < strings.Index(ln, q) && strings.Contains(ln[i:], q)) ||
					(strings.HasSuffix(ln[:i], q) && strings.Contains(ln[i:], q)) ||
					(strings.HasPrefix(ln[i+len(oracleClaim):], q) && strings.Contains(ln[:i], q)) {
					return
				}
			}
		}
		if yamlOracle(src) == "comment" && verdict(t, "a.yml", src) == "clean" {
			t.Errorf("fail-open: %q", src)
		}
	})
}
