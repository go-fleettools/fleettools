package main

// Assertions on every refusal of walkKeys and readBaseline's trailing-data
// check: a scripted token reader drives the error paths a real decoder reaches
// only through malformed input, so each guard is held by what it returns, not
// by a crash after it is removed.

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type scriptStep struct {
	tok json.Token
	err error
}

// scripted yields its steps in order and io.EOF once they are used up. More
// is true while the next step is a value, a key or an error, false at a
// closing delimiter or the end, as a decoder's is.
type scripted struct {
	steps []scriptStep
	pos   int
}

func (s *scripted) Token() (json.Token, error) {
	if s.pos >= len(s.steps) {
		return nil, io.EOF
	}
	st := s.steps[s.pos]
	s.pos++
	return st.tok, st.err
}

func (s *scripted) More() bool {
	if s.pos >= len(s.steps) {
		return false
	}
	d, ok := s.steps[s.pos].tok.(json.Delim)
	return !ok || (d != '}' && d != ']')
}

var errBoom = errors.New("boom")

var errBudget = errors.New("token budget spent")

// budget wraps a real decoder and gives up after left tokens, so a walk that
// ignores the decoder's error fails an assertion instead of looping.
type budget struct {
	dec  tokenReader
	left int
}

func (b *budget) Token() (json.Token, error) {
	if b.left <= 0 {
		return nil, errBudget
	}
	b.left--
	return b.dec.Token()
}

func (b *budget) More() bool { return b.left > 0 && b.dec.More() }

func TestSec564WalkKeysReturnsTheDecoderError(t *testing.T) {
	obj, arr := json.Delim('{'), json.Delim('[')
	cases := map[string][]scriptStep{
		"the first token":     {{nil, errBoom}},
		"a key":               {{obj, nil}, {nil, errBoom}, {json.Delim('}'), nil}},
		"a nested value":      {{arr, nil}, {nil, errBoom}, {json.Delim(']'), nil}},
		"the closing token":   {{arr, nil}, {json.Delim(']'), errBoom}},
		"the closing, nested": {{arr, nil}, {arr, nil}, {json.Delim(']'), nil}},
	}
	for name, steps := range cases {
		_, _, err := walkKeys(&scripted{steps: steps})
		want := errBoom
		if name == "the closing, nested" {
			want = io.EOF // the script ends before the outer array closes
		}
		if !errors.Is(err, want) {
			t.Errorf("%s: got %v, want %v", name, err, want)
		}
	}
}

func TestSec564WalkKeysAcceptsAWellFormedScript(t *testing.T) {
	steps := []scriptStep{
		{json.Delim('{'), nil}, {"a", nil}, {json.Number("1"), nil},
		{"b", nil}, {json.Delim('['), nil}, {json.Delim(']'), nil},
		{json.Delim('}'), nil},
	}
	if dup, found, err := walkKeys(&scripted{steps: steps}); err != nil || found || dup != "" {
		t.Errorf("a well-formed script: %q %v %v", dup, found, err)
	}
}

// encoding/json matches a key to a field by simple case folding, so keys that
// fold together are one field: the Kelvin sign and the long s included.
func TestSec564FoldedKeysAreDuplicates(t *testing.T) {
	for _, doc := range []string{
		`{"total_allocs":1,"TOTAL_ALLOCS":2}`,
		`{"k":1,"K":2}`,
		`{"s":1,"ſ":2}`,
		`{"a":{"b":1,"b":2}}`,
	} {
		err := noDuplicateKeys([]byte(doc))
		if err == nil || !strings.Contains(err.Error(), "duplicate key") {
			t.Errorf("%s: %v", doc, err)
		}
	}
	// Only the top-level keys fold: nested keys (import paths) are exact.
	for _, doc := range []string{`{"a":{"Ab":1,"aB":2}}`, `{"a":1,"b":2}`, `{"ab":1,"a":2,"b":3}`, `{"x":{"X":1},"y":{"X":1}}`} {
		if err := noDuplicateKeys([]byte(doc)); err != nil {
			t.Errorf("%s: %v", doc, err)
		}
	}
}

func TestSec564HelpSaysTheBinaryMustExitZero(t *testing.T) {
	if !strings.Contains(longHelp, "must exit 0") || strings.Contains(longHelp, "/tmp/") || !strings.Contains(longHelp, "./replystamp -- --help") {
		t.Errorf("the example misleads:\n%s", longHelp)
	}
}

// The two refusals noDuplicateKeys makes itself, each asserted on both sides:
// json.Valid (malformed or trailing data refused, valid accepted) and found
// (a repeated key refused, the FIRST one named, distinct keys accepted).
func TestSec564NoDuplicateKeysBothSidesOfEachRefusal(t *testing.T) {
	for _, bad := range []string{`{"a":1`, `{"a":1} x`, `{"a":1}{"a":1}`, ``} {
		err := noDuplicateKeys([]byte(bad))
		if err == nil || !strings.Contains(err.Error(), "not one valid JSON value") {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if err := noDuplicateKeys([]byte(`{"a":1,"b":{"a":2}}`)); err != nil {
		t.Errorf("distinct keys per object: %v", err)
	}
	err := noDuplicateKeys([]byte(`{"a":{"x":1,"x":2},"b":1,"b":2}`))
	if err == nil || !strings.Contains(err.Error(), `duplicate key "x"`) {
		t.Errorf("the first repeated key must be named: %v", err)
	}
	if dup, found, err := walkKeys(&scripted{steps: []scriptStep{
		{json.Delim('{'), nil}, {"", nil}, {json.Number("1"), nil},
		{"", nil}, {json.Number("2"), nil}, {json.Delim('}'), nil},
	}}); err != nil || !found || dup != "" {
		t.Errorf("repeated empty key: %q %v %v", dup, found, err)
	}
}

func TestSec564WalkKeysRefusesARepeatedKeyAtAnyDepth(t *testing.T) {
	for _, doc := range []string{`{"k":1,"k":2}`, `{"a":{"k":1,"k":2}}`, `[{"k":1,"k":2}]`, `{"":1,"":2}`} {
		err := noDuplicateKeys([]byte(doc))
		if err == nil || !strings.Contains(err.Error(), "duplicate key") {
			t.Errorf("%s: %v", doc, err)
		}
	}
}

// readBaseline: after the object the decoder must be at EOF. Both sides of
// that guard are asserted: trailing whitespace is accepted; a second value, a
// garbage byte and a decoder error are refused, by name.
func TestSec564BaselineTrailingDataBothSides(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	const obj = `{"total_allocs":1,"packages":{"a":1}}`
	if b, err := readBaseline(write("ws", obj+" \n\t\n")); err != nil || b.TotalAllocs != 1 {
		t.Errorf("trailing whitespace: %+v %v", b, err)
	}
	for name, body := range map[string]string{
		"value":   obj + "\n" + obj,
		"garbage": obj + " x",
		"brace":   obj + "}",
	} {
		if _, err := readBaseline(write(name, body)); err == nil || !strings.Contains(err.Error(), "data after the baseline object") {
			t.Errorf("trailing %s: %v", name, err)
		}
	}
}
