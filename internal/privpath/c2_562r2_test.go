package privpath

import (
	"strings"
	"testing"
)

// C2 (security r2): the account alphabet is ASCII without a space, so the part
// of a two-word or accented account that the regexp cannot read would be
// published beside the redacted part.
func TestC2IdentitiesOfSpacedAccount(t *testing.T) {
	got := strings.Join(Identities(`C:\Users\Jean Dupont\x and /home/alice is here`), ",")
	if got != "Dupont,Jean,alice" {
		t.Errorf("Identities = %q, want Dupont,Jean,alice (prose after a path is not an account)", got)
	}
	if got := Identities(`C:\Users\Jean is here`); len(got) != 1 || got[0] != "Jean" {
		t.Errorf("a space not followed by a separator must end the account: %v", got)
	}
}

func TestC2AccountWithSpaceOrAccentIsFullyPrivate(t *testing.T) {
	cases := []struct{ text, leak string }{
		{`see C:\Users\Jean Dupont\proj\main.go here`, "Dupont"},
		{`see C:\Users\Jean Dupont\proj\main.go here`, "Jean"},
		{`see /Users/José/proj/main.go here`, "José"},
		{`see /Users/José/proj/main.go here`, "é"},
		{`see /home/müller/proj/main.go here`, "ller"},
		{`see /home/müller/proj/main.go here`, "ü"},
	}
	for _, c := range cases {
		res := Rewrite(c.text, nil, Env{})
		if strings.Contains(res.Text, c.leak) {
			t.Errorf("Rewrite(%q) = %q still holds %q", c.text, res.Text, c.leak)
		}
		if !strings.Contains(res.Text, "main.go") {
			t.Errorf("Rewrite(%q) = %q lost the public tail", c.text, res.Text)
		}
	}
}
