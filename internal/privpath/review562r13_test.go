package privpath

import (
	"strings"
	"testing"
)

// ⛔ Round 13 (H1): a second multi-word account after another climb is read whole.
// The re-read happened once, so `<C2>` of the third shape survived and the gate
// stayed silent. Two and three climbs, three shapes.
func TestR13TwoWordAccountAfterSeveralClimbsIsReadWhole(t *testing.T) {
	for name, in := range map[string]string{
		"two-climbs":         "see /home/alicia/../Jeanx Dupontx/../Marcx Leblancx/notes/x.txt here",
		"two-climbs-root":    "see /Users/alicia/../Jeanx Dupontx/../../Users/Marcx Leblancx/notes/x.txt here",
		"two-climbs-other":   "see /Users/alicia/../Jeanx Dupontx/../../home/Marcx Leblancx/notes/x.txt here",
		"three-climbs":       "see /home/alicia/../Jeanx Dupontx/../Marcx Leblancx/../Paulx Martinx/notes/x.txt here",
		"three-climbs-roots": "see /Users/alicia/../Jeanx Dupontx/../../home/Marcx Leblancx/../../Users/Paulx Martinx/notes/x.txt here",
	} {
		t.Run(name, func(t *testing.T) {
			out, refused := effect(t, in, "alicia", "jeanx", "dupontx", "marcx", "leblancx", "paulx", "martinx")
			if refused {
				t.Errorf("a readable account must be rewritten, not refused: %q", out)
			}
			for _, w := range []string{"alicia", "Jeanx", "Dupontx", "Marcx", "Leblancx", "Paulx", "Martinx"} {
				if strings.Contains(out, w) {
					t.Errorf("%q survives in %q", w, out)
				}
			}
			ids := strings.Join(Identities(in), " ")
			for _, w := range []string{"Jeanx", "Dupontx", "Marcx", "Leblancx"} {
				if !strings.Contains(ids, w) {
					t.Errorf("%q is not an identity: %v", w, Identities(in))
				}
			}
		})
	}
}
