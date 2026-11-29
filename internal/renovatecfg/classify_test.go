package renovatecfg

import (
	"strings"
	"testing"
)

func TestMatches(t *testing.T) {
	for entry, want := range map[string]bool{
		"github>acme/.github":               true,
		"  github>acme/.github  ":           true,
		"local>acme/.github":                true,
		"github>ACME/.GitHub":               true,
		"github>acme/.github:default":       true,
		"github>acme/.github:default.json":  true,
		"github>acme/.github#v1":            true,
		"github>acme/.github:default#v1":    true,
		"github>acme/.github:other":         false,
		"github>acme/.github:default.json5": false,
		"github>other/.github":              false,
		"gitlab>acme/.github":               false,
		"acme/.github":                      false,
		":default":                          false,
		"config:recommended":                false,
		"":                                  false,
	} {
		if got := acme.Matches(entry); got != want {
			t.Errorf("Matches(%q) = %v, want %v", entry, got, want)
		}
	}
	json5 := Inherited{Repo: "acme/.github", File: "base.json5"}
	if !json5.Matches("github>acme/.github:base.json5") || json5.Matches("github>acme/.github:base") {
		t.Error("a .json5 inherited file is named with its extension")
	}
}

func TestClassify(t *testing.T) {
	for _, c := range []struct {
		name, text string
		kind       Kind
		entry      string
		err        string
	}{
		{"stub", `{"extends":["github>acme/.github"]}`, Stub, "github>acme/.github", ""},
		{"stub with schema", `{"$schema":"x","extends":"github>acme/.github"}`, Stub, "github>acme/.github", ""},
		{"mixed by key", `{"extends":["github>acme/.github"],"labels":[]}`, Mixed, "github>acme/.github", ""},
		{"mixed by entry", `{"extends":["a","github>acme/.github"]}`, Mixed, "github>acme/.github", ""},
		{"twice", `{"extends":["github>acme/.github","local>acme/.github"]}`, Mixed, "github>acme/.github", ""},
		{"clean", `{"extends":["a"]}`, None, "", ""},
		{"no extends", `{}`, None, "", ""},
		{"json5", `{"extends":["github>acme/.github",]}`, None, "", "not strict JSON"},
		{"extends is an object", `{"extends":{}}`, None, "", "neither a string nor a list"},
	} {
		kind, entry, err := Classify(c.text, acme)
		if kind != c.kind || entry != c.entry || (err == nil) != (c.err == "") || (err != nil && !strings.Contains(err.Error(), c.err)) {
			t.Errorf("%s: %v %q %v", c.name, kind, entry, err)
		}
	}
}

func TestKindString(t *testing.T) {
	if Stub.String() != "STUB" || Mixed.String() != "MIXED" || None.String() != "none" {
		t.Fatal("kind names")
	}
}

func TestParseOrgConfig(t *testing.T) {
	on, in, err := ParseOrgConfig("module.exports = {\n inheritConfig: true,\n inheritConfigRepoName: '{{parentOrg}}/.github',\n inheritConfigFileName: 'default.json',\n};", "Acme")
	if err != nil || !on || in != (Inherited{Repo: "acme/.github", File: "default.json"}) {
		t.Fatalf("%v %+v %v", on, in, err)
	}
	on, in, err = ParseOrgConfig("{ inheritConfig: true }", "Acme")
	if err != nil || !on || in != (Inherited{Repo: "acme/renovate-config", File: "org-inherited-config.json"}) {
		t.Fatalf("defaults: %v %+v %v", on, in, err)
	}
	for _, off := range []string{"", "{ inheritConfig: false }", "// inheritConfig: true\n", "/* inheritConfig: true */"} {
		if on, in, err := ParseOrgConfig(off, "acme"); on || in != (Inherited{}) || err != nil {
			t.Errorf("%q: %v %+v %v", off, on, in, err)
		}
	}
	if _, _, err := ParseOrgConfig("{ inheritConfig: process.env.X }", "acme"); err == nil {
		t.Error("a variable is neither true nor false")
	}
}
