package renovatecfg

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

var acme = Inherited{Repo: "acme/.github", File: "default.json"}

func TestEdit(t *testing.T) {
	const schema = `"$schema": "https://docs.renovatebot.com/renovate-schema.json"`
	cases := []struct {
		name, in, want string
		removed        []string
	}{
		{"stub without schema", `{"extends":["github>acme/.github"]}`, `{}`, []string{"github>acme/.github"}},
		{"stub without schema, newline kept", "{\n  \"extends\": [\"github>acme/.github\"]\n}\n", "{}\n", []string{"github>acme/.github"}},
		{"stub with schema first", "{\n  " + schema + ",\n  \"extends\": [\"github>acme/.github\"]\n}\n",
			"{\n  " + schema + "\n}\n", []string{"github>acme/.github"}},
		{"stub with schema last", "{\n  \"extends\": [\"github>acme/.github\"],\n  " + schema + "\n}\n",
			"{\n  " + schema + "\n}\n", []string{"github>acme/.github"}},
		{"stub as a string", `{"extends":"github>acme/.github"}`, `{}`, []string{"github>acme/.github"}},
		{"mixed: array, first entry", "{\n  \"extends\": [\"github>acme/.github\", \"config:recommended\"],\n  \"labels\": [\"deps\"]\n}\n",
			"{\n  \"extends\": [\"config:recommended\"],\n  \"labels\": [\"deps\"]\n}\n", []string{"github>acme/.github"}},
		{"mixed: array, first entry, other keys", `{"extends":["github>acme/.github","config:recommended"],"x":1}`,
			`{"extends":["config:recommended"],"x":1}`, []string{"github>acme/.github"}},
		{"mixed: array, first of three, multi-line", "{\n  \"extends\": [\n    \"github>acme/.github\",\n    \"a\",\n    \"b\"\n  ]\n}",
			"{\n  \"extends\": [\n    \"a\",\n    \"b\"\n  ]\n}", []string{"github>acme/.github"}},
		{"mixed: string extends, other keys", "{\n  \"extends\": \"github>acme/.github\",\n  \"labels\": [\"deps\"]\n}\n",
			"{\n  \"labels\": [\"deps\"]\n}\n", []string{"github>acme/.github"}},
		{"mixed: only entry but other keys: extends key goes", `{"labels":["a"],"extends":["github>acme/.github"]}`,
			`{"labels":["a"]}`, []string{"github>acme/.github"}},
		{"several matching entries", `{"extends":["github>acme/.github","local>acme/.github:default","github>ACME/.github#v1","x"]}`,
			`{"extends":["x"]}`, []string{"github>acme/.github", "local>acme/.github:default", "github>ACME/.github#v1"}},
		{"several, all of them: key removed", `{"a":1,"extends":["github>acme/.github","github>acme/.github:default.json"]}`,
			`{"a":1}`, []string{"github>acme/.github", "github>acme/.github:default.json"}},
		{"preset :default", `{"extends":["github>acme/.github:default",":default"]}`, `{"extends":[":default"]}`, []string{"github>acme/.github:default"}},
		{"preset :default.json", `{"extends":["github>acme/.github:default.json","y"]}`, `{"extends":["y"]}`, []string{"github>acme/.github:default.json"}},
		{"#ref", `{"extends":["github>acme/.github#main","y"]}`, `{"extends":["y"]}`, []string{"github>acme/.github#main"}},
		{"organisation case-insensitive", `{"extends":["github>AcMe/.GitHub","y"]}`, `{"extends":["y"]}`, []string{"github>AcMe/.GitHub"}},
		{"other presets of the same org are kept", `{"extends":["github>acme/.github","github>acme/.github:other"]}`,
			`{"extends":["github>acme/.github:other"]}`, []string{"github>acme/.github"}},
		{"non-string entries are kept", `{"extends":["github>acme/.github",1,null,{"a":"github>acme/.github"}]}`,
			`{"extends":[1,null,{"a":"github>acme/.github"}]}`, []string{"github>acme/.github"}},
		{"strings with escapes and braces do not confuse the scanner", `{"description":"a \"}\" ] , {","extends":["github>acme/.github"],"n":-1.5e3}`,
			`{"description":"a \"}\" ] , {","n":-1.5e3}`, []string{"github>acme/.github"}},
		{"key spelled with an escape", `{"extends":["github>acme/.github","z"]}`, `{"extends":["z"]}`, []string{"github>acme/.github"}},
		{"leading whitespace and CRLF", "\r\n{\r\n  \"extends\": [\"github>acme/.github\", \"z\"]\r\n}\r\n", "\r\n{\r\n  \"extends\": [\"z\"]\r\n}\r\n", []string{"github>acme/.github"}},
		{"tabs", "{\n\t\"extends\": [\n\t\t\"github>acme/.github\"\n\t],\n\t\"k\": true\n}\n", "{\n\t\"k\": true\n}\n", []string{"github>acme/.github"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, removed, err := Edit(c.in, acme)
			if err != nil {
				t.Fatal(err)
			}
			if got != c.want {
				t.Errorf("got  %q\nwant %q", got, c.want)
			}
			if !reflect.DeepEqual(removed, c.removed) {
				t.Errorf("removed %q, want %q", removed, c.removed)
			}
		})
	}
}

// Renovate applies the inherited preset, then extends in order, the later entry
// winning: dropping an entry that a kept one precedes would let that kept entry
// override the preset where the duplicate used to restore it.
func TestEditRefusesWhenAPresetPrecedesTheDuplicate(t *testing.T) {
	for name, in := range map[string]string{
		"one before":             `{"extends":["config:recommended","github>acme/.github"]}`,
		"in the middle":          `{"extends":["a","github>acme/.github","b"]}`,
		"before the last of two": `{"extends":["github>acme/.github","y","github>acme/.github:default"]}`,
		"non-string before":      `{"extends":[{"a":1},"github>acme/.github"]}`,
	} {
		out, removed, err := Edit(in, acme)
		if !errors.Is(err, ErrPrecedence) || out != "" || removed != nil {
			t.Errorf("%s: %q %v %v", name, out, removed, err)
		}
	}
	// Nothing kept before the entry: the order of what is applied is unchanged.
	if _, _, err := Edit(`{"extends":["github>acme/.github","github>acme/.github:default","y"]}`, acme); err != nil {
		t.Errorf("entries only after: %v", err)
	}
}

func TestEditRefuses(t *testing.T) {
	cases := map[string]string{
		"json5 comment":        "{\n // c\n \"extends\": [\"github>acme/.github\"]\n}",
		"json5 trailing comma": `{"extends":["github>acme/.github",]}`,
		"unquoted key":         `{extends:["github>acme/.github"]}`,
		"empty":                ``,
		"array at top":         `["github>acme/.github"]`,
		"no extends":           `{"labels":["a"]}`,
		"nothing duplicated":   `{"extends":["config:recommended"]}`,
		"string, not ours":     `{"extends":"config:recommended"}`,
		"extends is a number":  `{"extends":5}`,
		"extends twice":        `{"extends":["github>acme/.github"],"extends":["x"]}`,
		"other org":            `{"extends":["github>other/.github"]}`,
	}
	for name, in := range cases {
		t.Run(name, func(t *testing.T) {
			if out, _, err := Edit(in, acme); err == nil {
				t.Fatalf("edited %q into %q", in, out)
			}
		})
	}
}

// Edit proves its own output: if the text it built did not parse back to the
// input minus the removed entries, verify says so.
func TestVerifyRefusesAWrongResult(t *testing.T) {
	in := `{"extends":["github>acme/.github","z"],"k":1}`
	removed := []string{"github>acme/.github"}
	for name, out := range map[string]string{
		"not json":        `{"extends":["z"],"k":1`,
		"dropped a key":   `{"extends":["z"]}`,
		"kept the entry":  in,
		"changed a value": `{"extends":["z"],"k":2}`,
		"extra key":       `{"extends":["z"],"k":1,"q":0}`,
	} {
		if err := verify(in, out, removed); err == nil {
			t.Errorf("%s: verify accepted %s", name, out)
		}
	}
	if err := verify(in, `{"extends":["z"],"k":1}`, removed); err != nil {
		t.Errorf("a right result refused: %v", err)
	}
	if err := verify(`{"extends":"github>acme/.github","k":1}`, `{"k":1}`, removed); err != nil {
		t.Errorf("string extends: %v", err)
	}
	if err := verify(`{"extends":"github>acme/.github"`, `{}`, removed); err == nil {
		t.Error("an unparsable input was accepted")
	}
}

// The scanners are given text json.Valid accepted; check them on the awkward cases.
func TestScanners(t *testing.T) {
	ms, c := parseObject(`{ "a" : [1, {"b":"}"}] , "c":"x\\" }`, 0)
	if len(ms) != 2 || ms[0].key != "a" || ms[1].key != "c" || c != len(`{ "a" : [1, {"b":"}"}] , "c":"x\\" `) {
		t.Fatalf("members %+v close %d", ms, c)
	}
	es, c := parseArray(`[ true, null,12 , "q\"]" ]`, 0)
	if len(es) != 4 || c != len(`[ true, null,12 , "q\"]" `) {
		t.Fatalf("elements %+v close %d", es, c)
	}
	if got := skipValue(`12,`, 0); got != 2 {
		t.Errorf("skipValue literal = %d", got)
	}
	if got := skipValue(`null }`, 0); got != 4 {
		t.Errorf("skipValue literal before space = %d", got)
	}
	if got := skipValue("-1.5\n,", 0); got != 4 {
		t.Errorf("skipValue literal before newline = %d", got)
	}
	if got := skipValue("7\t,", 0); got != 1 {
		t.Errorf("skipValue literal before tab = %d", got)
	}
	if got := skipValue("7\r\n,", 0); got != 1 {
		t.Errorf("skipValue literal before CR = %d", got)
	}
	if got := skipValue("7]", 0); got != 1 {
		t.Errorf("skipValue literal before ] = %d", got)
	}
	if got := skipValue("7}", 0); got != 1 {
		t.Errorf("skipValue literal before } = %d", got)
	}
	if got := skipWS(" \t\r\nx", 0); got != 4 {
		t.Errorf("skipWS = %d", got)
	}
}

func TestEditResultIsJSON(t *testing.T) {
	out, _, err := Edit(`{"extends":["github>acme/.github","x"]}`, acme)
	if err != nil || !json.Valid([]byte(out)) || strings.Contains(out, "acme") {
		t.Fatalf("%q, %v", out, err)
	}
}

// A repeated key is refused as such, whichever copy is the one that matches.
func TestEditRefusesARepeatedExtendsByName(t *testing.T) {
	for _, in := range []string{
		`{"extends":["github>acme/.github"],"extends":["x"]}`,
		`{"extends":["x"],"extends":["github>acme/.github"]}`,
	} {
		if _, _, err := Edit(in, acme); err == nil || !strings.Contains(err.Error(), "appears twice") {
			t.Errorf("%q: %v", in, err)
		}
	}
}
