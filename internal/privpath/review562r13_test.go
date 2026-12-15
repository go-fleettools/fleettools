package privpath

import (
	"fmt"
	"strings"
	"testing"
	"time"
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

func climbLine(n int) string {
	var b strings.Builder
	b.WriteString("see /home/alicia")
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, "/../Fn%d Ln%d", i, i)
	}
	b.WriteString("/notes here")
	return b.String()
}

func bestOf(n int, f func()) time.Duration {
	best := time.Duration(1 << 62)
	for i := 0; i < n; i++ {
		t0 := time.Now()
		f()
		if d := time.Since(t0); d < best {
			best = d
		}
	}
	return best
}

// ⛔ Round 13 (H1, review c): the loop that reads a chain of multi-word accounts
// took quadratic time (5 s for 288 KB). Quadruple the line: a linear reader takes
// about 4 times as long, a quadratic one about 16; the bound is a ratio of two
// sizes, never a wall-clock absolute.
func TestR13ClimbChainIsLinear(t *testing.T) {
	small, large := climbLine(2000), climbLine(8000)
	run := func(in string) func() {
		return func() { Rewrite(in, nil, Env{}) }
	}
	run(small)() // warm up
	ts, tl := bestOf(3, run(small)), bestOf(3, run(large))
	if ratio := float64(tl) / float64(ts); ratio > 9 {
		t.Errorf("4x the input took %.1fx the time (%v -> %v): not linear", ratio, ts, tl)
	}
	out := Rewrite(large, nil, Env{}).Text
	if strings.Contains(out, "Ln7999") || strings.Contains(out, "Fn7999") {
		t.Errorf("last account survives: %q", out[len(out)-40:])
	}
}

// Line 179 of home.go (a spaced account that matches nothing) must return the
// first word only, never panic; asserted, not left to a crash.
func TestR13SpacedWordsWithNoMatchReturnsNothing(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("spacedWords panicked: %v", r)
		}
	}()
	text := `/Users/Jean and/x`
	if w, end := spacedWords(text, []int{0, 11, 7, 11}); len(w) != 0 || end != 11 {
		t.Errorf("got %v, %d", w, end)
	}
}
