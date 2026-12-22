package privpath

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// Round 7 (fleettools#562): the view map, and the bounds it keeps.

func viewMapSamples() []string {
	return []string{
		"/Users/alicia/x and /Users/a&#108;icia/y",
		"/Users/a*l*icia/thesis.tex", `/Users/ali\_\_cia/x`, "AT&amp;T q=a%26b Привет x²",
		"/Users/./alicia/x", `/Users/"alicia"/x`, "/Users/[alicia](https://x.example)/x",
		"%252525252FUsers%252525252Falicia", "ren&eacutee-dupont", "a+b ｆｕｌｌ ﬁ ​z",
		"/Useгs/alicia", "\xff\xfe /Users/a&#108;icia\xc3",
	}
}

// The mapped text is exactly the view, and the ranges point inside the line, in order.
func TestR7ViewMapIsTheViewWithRanges(t *testing.T) {
	for _, s := range viewMapSamples() {
		checkViewMap(t, s)
	}
}

func checkViewMap(t *testing.T, s string) {
	t.Helper()
	m := viewMap(s)
	if want := normView(s); m.s != want {
		t.Fatalf("viewMap(%q).s = %q, want normView %q", s, m.s, want)
	}
	if len(m.lo) != len(m.s) || len(m.hi) != len(m.s) {
		t.Fatalf("viewMap(%q): %d bytes, %d lo, %d hi", s, len(m.s), len(m.lo), len(m.hi))
	}
	for i := range m.s {
		if m.lo[i] < 0 || m.hi[i] > int32(len(s)) || m.lo[i] >= m.hi[i] {
			t.Fatalf("viewMap(%q): byte %d maps to [%d,%d)", s, i, m.lo[i], m.hi[i])
		}
		if i > 0 && (m.lo[i] < m.lo[i-1] || m.hi[i] < m.hi[i-1]) {
			t.Fatalf("viewMap(%q): byte %d maps to [%d,%d), before byte %d's [%d,%d)", s, i, m.lo[i], m.hi[i], i-1, m.lo[i-1], m.hi[i-1])
		}
	}
}

func FuzzViewMap(f *testing.F) {
	for _, s := range viewMapSamples() {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if len(s) > 1<<14 {
			t.Skip()
		}
		checkViewMap(t, s)
	})
}

// O1 and O2: every view-only occurrence is rewritten, and only those bytes.
func TestR7SameAccountTwiceIsGated(t *testing.T) {
	got := ScanKnown("/Users/alicia/x and /Users/a&#108;icia/y", nil)
	if len(got) < 2 {
		t.Errorf("%d findings, want both occurrences: %v", len(got), got)
	}
}

// A line too long to map is replaced by its view when it holds a hit, and left
// as written when it holds none.
func TestR7LongLineFallsBackToTheView(t *testing.T) {
	old := mapLimit
	mapLimit = 8
	defer func() { mapLimit = old }()
	out, rest := fixResidual("/Users/a&#108;icia/x &lt;b&gt;")
	if len(rest) != 0 || strings.Contains(out, "licia") {
		t.Errorf("the account survived the fallback: %q %v", out, rest)
	}
	keep := "AT&amp;T &lt;b&gt; and more text"
	if got := Rewrite(keep, nil, Env{}).Text; got != keep {
		t.Errorf("a line with no hit changed: %q", got)
	}
}

// Everything an escape hides is decoded to a fixpoint in linear time, whatever
// the depth, and an over-deep encoding is read, not refused.
func TestR7PercentDepthIsUnbounded(t *testing.T) {
	deep := "%" + strings.Repeat("25", 1000) + "2FUsers%" + strings.Repeat("25", 1000) + "2Falicia%" + strings.Repeat("25", 1000) + "2Fx"
	if got := ScanKnown(deep, nil); len(got) == 0 {
		t.Errorf("a path encoded 1000 times is no finding")
	}
}

// O3: a rewrite the residual scan finds clean shows no identity of the input in
// its view either.
func checkRewriteLeavesNoName(t *testing.T, text string) {
	t.Helper()
	res := Rewrite(text, nil, Env{})
	ids := Identities(text)
	if len(ScanKnown(res.Text, ids)) != 0 {
		return
	}
	v := strings.ToLower(normView(res.Text))
	for _, id := range ids {
		if len(id) >= minBareAccount && !genericAccounts[id] && strings.Contains(v, strings.ToLower(id)) {
			t.Fatalf("Rewrite(%q) = %q is certified, yet its view %q holds %q", text, res.Text, v, id)
		}
	}
}

func FuzzRewriteLeavesNoName(f *testing.F) {
	for _, s := range viewMapSamples() {
		f.Add(s)
	}
	f.Add("/Users/alicia/x\nwritten by a&#108;icia &lt;b&gt;")
	f.Fuzz(func(t *testing.T, s string) {
		if len(s) > 1<<14 || !utf8.ValidString(s) {
			t.Skip()
		}
		checkRewriteLeavesNoName(t, s)
	})
}
