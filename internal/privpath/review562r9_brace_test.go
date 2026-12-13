package privpath

import (
	"strings"
	"testing"
)

// effect asserts the PROPERTY of the --fix gate, not a spelling: after Rewrite, no
// account named in the input survives in the view of the output, or the gate
// (ScanKnown with the identities from before) refuses the output.
func effect(t *testing.T, in string, words ...string) (out string, refused bool) {
	t.Helper()
	ids := Identities(in)
	res := Rewrite(in, nil, Env{})
	gate := ScanKnown(res.Text, ids)
	lv := strings.ToLower(normView(res.Text))
	var leaked []string
	for _, w := range words {
		if strings.Contains(lv, w) {
			leaked = append(leaked, w)
		}
	}
	if len(leaked) > 0 && len(gate) == 0 {
		t.Errorf("FAILOPEN %q: %q survive in %q and the gate is silent", in, leaked, res.Text)
	}
	return res.Text, len(gate) > 0
}

// ⛔ Round 8 (D1): a brace list with a space, nested, or of three accounts.
func TestR9BraceListEffect(t *testing.T) {
	for name, in := range map[string]string{
		"space":      "see /Users/{alicia, bobbyx}/notes",
		"three":      "see /Users/{alicia,bobbyx,carolx}/notes",
		"nested":     "see /Users/{alicia,{bobbyx,carolx}}/notes",
		"nested-sp":  "see /Users/{alicia, {bobbyx, carolx}}/notes",
		"escaped":    "see /Users/{alicia,b&#111;bbyx}/notes",
		"home":       "see /home/{alicia, bobbyx}/notes",
		"generic1st": "see /Users/{user, bobbyx}/notes",
		"win":        `see C:\Users\{alicia, bobbyx}\notes`,
		"unclosed":   "see /Users/{alicia, bobbyx/notes",
		"open-sp":    "see /Users/{ alicia, bobbyx }/notes",
		"unclosed-n": "see /Users/{alicia,{bobbyx,carolx}/notes",
	} {
		t.Run(name, func(t *testing.T) {
			effect(t, in, "alicia", "bobbyx", "carolx")
		})
	}
}

// The readable forms are cleaned, not refused: the list is read whole.
func TestR9BraceListIsReadWhole(t *testing.T) {
	for name, in := range map[string]string{
		"space":      "see /Users/{alicia, bobbyx}/notes",
		"nested":     "see /Users/{alicia,{bobbyx,carolx}}/notes",
		"generic1st": "see /Users/{user, bobbyx}/notes",
	} {
		t.Run(name, func(t *testing.T) {
			out, refused := effect(t, in, "alicia", "bobbyx", "carolx")
			if refused {
				t.Errorf("%q: a list the reader can parse must be rewritten, not refused: %q", in, out)
			}
			if strings.Contains(out, "{") && !strings.Contains(out, "{user") {
				t.Errorf("%q: half a list is left: %q", in, out)
			}
		})
	}
}

func TestR9BraceListUnreadableIsRefused(t *testing.T) {
	for name, in := range map[string]string{
		"unclosed": "see /Users/{alicia, bobbyx/notes",
	} {
		t.Run(name, func(t *testing.T) {
			ids := Identities(in)
			res := Rewrite(in, nil, Env{})
			if len(ScanKnown(res.Text, ids)) == 0 && strings.Contains(strings.ToLower(normView(res.Text)), "bobbyx") {
				t.Errorf("%q: the gate must refuse an unreadable list: %q", in, res.Text)
			}
			if len(ScanKnown(in, nil)) == 0 {
				t.Errorf("%q: the scan must flag an unreadable brace list", in)
			}
		})
	}
}

func TestR9BraceTemplatesAreLeftAlone(t *testing.T) {
	for _, in := range []string{
		"see /Users/{username}/notes",
		"see /home/{{ .User }}/notes",
		"see /home/{user}/x and /Users/{username}/y",
	} {
		if f := ScanKnown(in, nil); len(f) != 0 {
			t.Errorf("%q: a template is no account: %v", in, f)
		}
	}
}

// N1: the `e:` of `file:` is not a drive letter.
func TestR9FileURLKeepsItsScheme(t *testing.T) {
	in := "see file:///Users/alicia/notes"
	out, _ := effect(t, in, "alicia")
	if !strings.Contains(out, "file:") {
		t.Errorf("the scheme was eaten: %q", out)
	}
	if strings.Contains(out, "fil~") {
		t.Errorf("a drive letter was read from a scheme: %q", out)
	}
	for _, d := range []string{`C:\Users\alicia\notes`, `e:/Users/alicia/notes`, "see c:/home/alicia/x"} {
		if f := ScanKnown("x "+d, []string{"alicia"}); len(f) == 0 {
			t.Errorf("%q: a drive path must still be found", d)
		}
	}
}
