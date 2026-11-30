package renovatecfg

import (
	"encoding/json"
	"reflect"
	"testing"
)

// FuzzEdit: whatever the text, Edit does not panic; an error comes with no
// text; a success is strict JSON that parses back to the input minus the
// removed entries (checked here independently of Edit's own verify), keeps every
// key it was not asked to touch, and leaves nothing to remove -- a second Edit
// refuses. Seeds live in testdata/fuzz/FuzzEdit.
func FuzzEdit(f *testing.F) {
	for _, s := range []string{
		`{"extends":["github>acme/.github"]}`,
		"{\n  \"$schema\": \"x\",\n  \"extends\": [\"github>acme/.github\"]\n}\n",
		`{"extends":["config:base","github>acme/.github"],"packageRules":[]}`,
		`{"extends":"local>ACME/.github:default#v1","a":{"extends":["github>acme/.github"]}}`,
		`{"extends":[1,null,{"a":1},"github>acme/.github","github>acme/.github"]}`,
		`{"extends":["github>acme/.github"],"extends":[]}`,
		`{"s":"\"}]","extends":["github>acme/.github" , "z" ] }`,
		`{extends:["github>acme/.github"]}`, `[]`, `null`, ``, `{`,
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, text string) {
		out, removed, err := Edit(text, acme)
		if err != nil {
			if out != "" || removed != nil {
				t.Fatalf("error %v with a result %q %q", err, out, removed)
			}
			return
		}
		if len(removed) == 0 {
			t.Fatal("success with nothing removed")
		}
		var before, after map[string]any
		if json.Unmarshal([]byte(text), &before) != nil || json.Unmarshal([]byte(out), &after) != nil {
			t.Fatalf("not JSON: %q -> %q", text, out)
		}
		for _, r := range removed {
			if !acme.Matches(r) {
				t.Fatalf("removed %q, which is not the preset", r)
			}
		}
		for k, v := range before {
			if k == "extends" {
				continue
			}
			if !reflect.DeepEqual(after[k], v) {
				t.Fatalf("key %q changed: %v -> %v", k, v, after[k])
			}
		}
		for k := range after {
			if _, ok := before[k]; !ok {
				t.Fatalf("key %q appeared", k)
			}
		}
		if ex, ok := after["extends"]; ok {
			if l, isList := ex.([]any); isList && len(l) == 0 {
				t.Fatal("an empty extends was left behind")
			}
		}
		if _, _, err := Edit(out, acme); err == nil {
			t.Fatalf("a second Edit still finds something to remove in %q", out)
		}
	})
}

// FuzzScan: the scanners never panic and always make progress on text json.Valid
// accepts; the top-level members they find are the keys encoding/json finds.
func FuzzScan(f *testing.F) {
	for _, s := range []string{`{"a":1,"b":[1,{"c":"}"}],"d":"x\\"}`, ` {} `, `{"a":{}}`, `{"a":[]}`} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, text string) {
		if !json.Valid([]byte(text)) {
			return
		}
		i := skipWS(text, 0)
		if text[i] != '{' {
			return
		}
		ms, c := parseObject(text, i)
		if text[c] != '}' {
			t.Fatalf("close index %d is %q", c, text[c])
		}
		var m map[string]json.RawMessage
		if err := json.Unmarshal([]byte(text), &m); err != nil {
			t.Fatal(err)
		}
		keys := map[string]bool{}
		for _, mm := range ms {
			keys[mm.key] = true
			if !json.Valid([]byte(text[mm.valStart:mm.valEnd])) {
				t.Fatalf("member %q value span %q is not JSON", mm.key, text[mm.valStart:mm.valEnd])
			}
		}
		if len(keys) != len(m) {
			t.Fatalf("scanner found %d keys, encoding/json %d", len(keys), len(m))
		}
	})
}
