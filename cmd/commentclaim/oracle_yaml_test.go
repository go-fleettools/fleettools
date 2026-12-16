package main

import (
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
	var n yaml.Node
	if err := yaml.Unmarshal([]byte(src), &n); err != nil {
		return "invalid"
	}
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
	return "nocomment"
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
		for _, q := range []string{"\"", "'", "`"} {
			for _, ln := range strings.Split(src, "\n") {
				i := strings.Index(ln, oracleClaim)
				if i < 0 {
					continue
				}
				if (strings.HasSuffix(ln[:i], q) && strings.Contains(ln[i:], q)) ||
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
