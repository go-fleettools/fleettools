package privpath

import (
	"strings"
	"testing"
)

// ⛔ Round 10 (D1): a tail may climb out of the home by any number of levels
// (POSIX 4.16: dot-dot at `/` is `/`; path/filepath.Clean eliminates `..` that
// begin a rooted path). The account met after the climb must be hunted, the
// root word (`home`, `Users`) is not an account, and the gate must not certify
// a leak.
func TestR10DotDotAnyDepthNeverLeaksAnAccount(t *testing.T) {
	for _, root := range []string{"home", "Users"} {
		for _, ups := range []int{1, 2, 3, 5, 9} {
			in := "see /" + root + "/alicia/" + strings.Repeat("../", ups) + root + "/bobbyx/notes/x.txt here"
			if ups == 1 {
				in = "see /" + root + "/alicia/../bobbyx/notes/x.txt here"
			}
			out, _ := effect(t, in, "alicia", "bobbyx")
			if !strings.Contains(out, "notes/x.txt") {
				t.Errorf("%q: the public tail was lost: %q", in, out)
			}
		}
	}
}

// The root word is a plain word of prose after such a path: it is not hunted.
func TestR10DotDotRootWordStaysInProse(t *testing.T) {
	for _, root := range []string{"home", "Users"} {
		in := "see /" + root + "/alicia/../../" + root + "/bobbyx/x\ngo " + root + " now, the " + root + " are fine\n"
		res := Rewrite(in, nil, Env{})
		if !strings.Contains(res.Text, "go "+root+" now, the "+root+" are fine") {
			t.Errorf("%s: prose was elided: %q", root, res.Text)
		}
		for _, id := range Identities(in) {
			if strings.EqualFold(id, root) {
				t.Errorf("%s was taken for an account: %v", root, Identities(in))
			}
		}
		if f := ScanKnown(res.Text, Identities(in)); len(f) != 0 {
			t.Errorf("%s: residual %v in %q", root, f, res.Text)
		}
	}
}

// A climb to `/` and out through an unknown directory hunts every name after it.
func TestR10DotDotThroughAnotherRoot(t *testing.T) {
	in := "see /home/alicia/../../mnt/home/bobbyx/x"
	out, _ := effect(t, in, "alicia", "bobbyx")
	if strings.Contains(out, "bobbyx") {
		t.Errorf("account survived: %q", out)
	}
}

// ⛔ Round 10b (D1): an account of two words reached through `..` is read whole,
// as the direct spelling is: both words are removed and both are identities.
func TestR10TwoWordAccountAfterClimbIsReadWhole(t *testing.T) {
	for name, in := range map[string]string{
		"one-up-home":  "see /home/alicia/../Jeanx Dupontx/notes/x.txt here",
		"one-up-users": "see /Users/alicia/../Jeanx Dupontx/notes/x.txt here",
		"two-up":       "see /Users/alicia/../../Users/Jeanx Dupontx/notes/x.txt here",
		"two-up-home":  "see /home/alicia/../../home/Jeanx Dupontx/notes/x.txt here",
	} {
		t.Run(name, func(t *testing.T) {
			out, refused := effect(t, in, "alicia", "jeanx", "dupontx")
			if refused {
				t.Errorf("a readable account must be rewritten, not refused: %q", out)
			}
			for _, w := range []string{"alicia", "Jeanx", "Dupontx"} {
				if strings.Contains(out, w) {
					t.Errorf("%q survives in %q", w, out)
				}
			}
			ids := strings.Join(Identities(in), " ")
			for _, w := range []string{"Jeanx", "Dupontx"} {
				if !strings.Contains(ids, w) {
					t.Errorf("%q is not an identity: %v", w, Identities(in))
				}
			}
		})
	}
}

// ⛔ Round 10b (L): after a climb to `/`, only the name in the account position is
// an account; the other directories of the path are not hunted in prose.
func TestR10ClimbToRootDoesNotHuntPlainDirectories(t *testing.T) {
	in := "see /home/alicia/../../usr/share/doc/x\nwe share the doc today\n"
	res := Rewrite(in, nil, Env{})
	if !strings.Contains(res.Text, "we share the doc today") {
		t.Errorf("prose was elided: %q", res.Text)
	}
	for _, id := range Identities(in) {
		switch strings.ToLower(id) {
		case "usr", "share", "doc":
			t.Errorf("%q was taken for an account: %v", id, Identities(in))
		}
	}
	if f := ScanKnown(res.Text, Identities(in)); len(f) != 0 {
		t.Errorf("residual %v in %q", f, res.Text)
	}
}

func TestR10TailWithoutEscapesLevels(t *testing.T) {
	kept, accts := tailWithoutEscapes([]string{"..", "..", "home", "bobbyx", "x"})
	if len(accts) != 1 || accts[0] != "bobbyx" || len(kept) != 1 || kept[0] != "x" {
		t.Errorf("two climbs then the root word: kept %v accounts %v", kept, accts)
	}
	kept, accts = tailWithoutEscapes([]string{"..", "..", "..", "..", "Users", "bobbyx"})
	if len(accts) != 1 || accts[0] != "bobbyx" || len(kept) != 0 {
		t.Errorf("four climbs stay at the root: kept %v accounts %v", kept, accts)
	}
}
