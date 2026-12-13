package privpath

import (
	"strings"
	"testing"
)

// Opus review of #562 at 0284218 (round 6, re-review). Untracked witnesses.

// O1: a line holding the SAME account twice, once plain and once cut by an
// escape, has no view-only home (viewOnlyHomes dedups by account), so
// rewriteView never re-reads it; the raw rewrite leaves the tail of the escaped
// account and the residual scan certifies it.
func TestR6rSameAccountTwiceOnOneLine(t *testing.T) {
	for name, c := range map[string]struct{ text, leak string }{
		"numeric":  {"/Users/alicia/x and /Users/a&#108;icia/y", "licia"},
		"percent":  {"/Users/alicia/x and /Users/a%6Cicia/y", "licia"},
		"named":    {"/Users/renée-dupont/x and /Users/ren&eacute;e-dupont/y", "dupont"},
		"emphasis": {"/Users/alicia/x and /Users/a**licia**/y", "licia"},
	} {
		out, rest := fixResidual(c.text)
		if len(rest) == 0 && strings.Contains(normView(out), c.leak) {
			t.Errorf("%s: fix of %q certified %q, whose view %q still holds %q", name, c.text, out, normView(out), c.leak)
		}
	}
}

// O2: a line that rewriteView re-reads is REPLACED by its whole normalised view,
// so every other escape, emphasis, confusable and compatibility form on that
// line is rewritten too: HTML escapes become live markup, a URL's query changes
// meaning, Cyrillic prose is folded to Latin look-alikes.
func TestR6rViewLineKeepsTheRestOfTheLine(t *testing.T) {
	for _, keep := range []string{
		"&lt;script&gt;",
		"AT&amp;T",
		"q=a%26b",
		"Привет",
		"x²",
		"a*b*c",
		`snake\_case`,
	} {
		text := "/Users/a&#108;icia/thesis.tex " + keep
		out, rest := fixResidual(text)
		if len(rest) != 0 {
			t.Fatalf("control: fix of %q left %v", text, rest)
		}
		if !strings.Contains(out, keep) {
			t.Errorf("fix of %q rewrote %q, unrelated to the path: %q", text, keep, out)
		}
	}
}

// O3: same, through the second loop of rewriteView (a residual finding on a line
// whose view differs), when the home path is the plain one.
func TestR6rResidualLineKeepsTheRestOfTheLine(t *testing.T) {
	text := "/Users/alicia/x\nwritten by a&#108;icia &lt;b&gt;"
	out, _ := fixResidual(text)
	if !strings.Contains(out, "&lt;b&gt;") {
		t.Errorf("fix of %q rewrote the unrelated escape: %q", text, out)
	}
}
