package privpath

import (
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// Security review of #562, round 6. Each test states what the gate or the fix
// must do; one that fails is a witness of a defect at head a82a3ee.

// The gate must report a path that a reader sees, however it is spelled.
func TestR6GateSeesEscapedPath(t *testing.T) {
	for name, text := range map[string]string{
		// WHATWG HTML 13.2.5.80: a numeric reference without `;` is a parse
		// error and is STILL decoded. GitHub passes an HTML block through.
		"numeric reference without semicolon": "<p>&#47Users&#47alicia&#47thesis.tex</p>",
		// 13.2.5.76-79 read digits without a bound; numEnt stops at 8 / 10.
		"numeric reference, long zero padding": "<p>&#x000000002F;Users&#x000000002F;alicia&#x000000002F;thesis.tex</p>",
		"decimal reference, long zero padding": "<p>&#00000000047;Users&#00000000047;alicia&#00000000047;thesis.tex</p>",
		// The path AND one letter of the account only exist in the view.
		"view-only path, numeric":   "&#47;Users&#47;a&#108;icia&#47;thesis.tex",
		"view-only path, percent":   "%2FUsers%2Fa%6Cicia%2Fthesis.tex",
		"view-only path, json":      `\u002FUsers\u002Fa\u006Cicia\u002Fthesis.tex`,
		"view-only path, lookalike": "/Users/аlicia/thesis.tex", // Cyrillic а
		"named fraction slash":      "<p>&frasl;Users&frasl;alicia&frasl;thesis.tex</p>",
		"upper case":                "/USERS/alicia/thesis.tex",
	} {
		if f := ScanKnown(text, nil); len(f) == 0 {
			t.Errorf("%s: ScanKnown(%q) reports nothing", name, text)
		}
	}
}

// The evasion classes round 6 found that are NOT in the fix of #562; they are
// filed as #576. A case that starts to be reported fails here: move it to
// TestR6GateSeesEscapedPath and delete it from this table.
func TestR6KnownGaps(t *testing.T) {
	for name, text := range map[string]string{
		"markdown emphasis, star": "/Users/*alicia*/thesis.tex",
		"markdown emphasis, bar":  "/Users/_alicia_/thesis.tex",
		"html comment":            "/Users/<!-- -->alicia/thesis.tex",
		"hex escape":              `\x2fUsers\x2falicia\x2fthesis.tex`,
		"box-drawing slash":       "╱Users╱alicia╱thesis.tex",
		"tilde user":              "~alicia/Documents/thesis.tex",
	} {
		if f := ScanKnown(text, nil); len(f) != 0 {
			t.Errorf("%s: ScanKnown(%q) now reports %d finding(s): the gap of #576 is closed, move the case", name, text, len(f))
		}
	}
}

// The fix of every spelling the gate sees must leave no account letter, and the
// residual scan must agree (round 6: it certified the half the pattern left).
func TestR6FixRewritesTheWholeAccount(t *testing.T) {
	for _, text := range []string{
		"<p>&#47Users&#47alicia&#47thesis.tex</p>",
		"<p>&#x000000002F;Users&#x000000002F;alicia&#x000000002F;thesis.tex</p>",
		"%2FUsers%2Fa%6Cicia%2Fthesis.tex",
		`/Users/alicia/thesis.tex`,
		"/Users/a&#108;icia/thesis.tex",
		"/Users/a%6Cicia/thesis.tex",
		"/Users/ren&eacute;e-dupont/thesis.tex",
		"/Users/a**licia**/thesis.tex",
		"see /Users/bob/x and then /Users/a&#108;icia/y\nsecond /Users/alicia/z",
	} {
		out, rest := fixResidual(text)
		if len(rest) != 0 {
			t.Errorf("fix of %q left findings %v in %q", text, rest, out)
		}
		for _, leak := range []string{"licia", "dupont", "bob"} {
			if strings.Contains(normView(out), leak) {
				t.Errorf("fix of %q: output %q still shows %q to a reader", text, out, leak)
			}
		}
	}
}

// A line the view and the raw reading agree on is left as written (the fix does
// not decode the escapes of an unrelated line).
func TestR6FixLeavesAgreeingLines(t *testing.T) {
	out, _ := fixResidual("AT&amp;T &#47; /Users/alicia/x")
	if !strings.Contains(out, "AT&amp;T") {
		t.Errorf("fix rewrote an unrelated reference: %q", out)
	}
}

// A text whose escapes change nothing about the account is rewritten ONCE: the
// second pass of Rewrite exists only for lines the reader sees differently, and
// its output would be the same bytes, so the guard is observable only as cost.
func TestR6RewriteDoesNotRepeatWhenViewsAgree(t *testing.T) {
	text := "AT&amp;T &#47;\n" + strings.Repeat("see /Users/alicia/thesis.tex\n", 200)
	if normView(text) == text {
		t.Fatal("the text must differ from its view, or the guard is not reached")
	}
	raw := testing.AllocsPerRun(5, func() { rewriteRaw(text, nil, Env{}) })
	full := testing.AllocsPerRun(5, func() { Rewrite(text, nil, Env{}) })
	if full >= raw*2 {
		t.Errorf("Rewrite allocates %v against %v for one pass: it rewrote twice", full, raw)
	}
}

// Lines are re-read one by one, so a line the view cannot change stands as written
// and the lines around a re-read one are untouched.
func TestR6RewriteViewReadsLinesOneByOne(t *testing.T) {
	text := "AT&amp;T\n/Users/a&#108;icia/x\nend &lt;b&gt;"
	res := Rewrite(text, nil, Env{})
	for _, keep := range []string{"AT&amp;T\n", "\nend &lt;b&gt;"} {
		if !strings.Contains(res.Text, keep) {
			t.Errorf("Rewrite lost %q around the re-read line: %q", keep, res.Text)
		}
	}
	if strings.Contains(res.Text, "licia") {
		t.Errorf("the account survived: %q", res.Text)
	}
}

// spacedWords: no second word means the account ends where the pattern stopped,
// and the words are the rest of the account when there is one.
func TestSpacedWordsNoMatchStopsAtTheAccount(t *testing.T) {
	for name, c := range map[string]struct {
		text  string
		words []string
	}{
		"lowercase prose after a Unix account": {"/Users/alicia went home", nil},
		"capitalised words after the account":  {"/Users/Alicia Dupont/x", []string{"Dupont"}},
	} {
		l := homePath.FindStringSubmatchIndex(c.text)
		if l == nil {
			t.Fatalf("%s: no home path in %q", name, c.text)
		}
		words, end := spacedWords(c.text, l)
		if len(words) != len(c.words) || (len(words) > 0 && words[0] != c.words[0]) {
			t.Errorf("%s: words %q, want %q", name, words, c.words)
		}
		if c.words == nil && end != l[3] {
			t.Errorf("%s: end %d, want the account's end %d", name, end, l[3])
		}
	}
}

// fixResidual is what cmd/privscan's scanFile does: rewrite, then re-scan with
// the identities from before.
func fixResidual(text string) (string, []Finding) {
	res := Rewrite(text, nil, Env{})
	return res.Text, ScanKnown(res.Text, Identities(text))
}

// The fix must not certify a text that still shows part of the account.
func TestR6FixDoesNotCertifyHalfAnAccount(t *testing.T) {
	for name, c := range map[string]struct{ text, leak string }{
		"numeric reference inside the account": {"/Users/a&#108;icia/thesis.tex", "licia"},
		"percent escape inside the account":    {"/Users/a%6Cicia/thesis.tex", "licia"},
		"named reference inside the account":   {"/Users/ren&eacute;e-dupont/thesis.tex", "dupont"},
		"emphasis inside the account":          {"/Users/a**licia**/thesis.tex", "licia"},
		"markdown escape inside the account":   {`/Users/a\_licia/thesis.tex`, "licia"},
	} {
		out, rest := fixResidual(c.text)
		if len(rest) == 0 && strings.Contains(normView(out), c.leak) {
			t.Errorf("%s: fix of %q certified %q, whose reader's view %q still holds %q", name, c.text, out, normView(out), c.leak)
		}
	}
}

// decodeEscapes must never add or remove a line: ScanKnown pairs the view's
// lines with the text's by index.
func TestR6ViewKeepsLines(t *testing.T) {
	for _, text := range []string{
		"a&#10;b", "a&#x0a;b", "a%0Ab", "a%250Ab", `a\u000ab`, "a&#37;0Ab", "a&#x2028;b",
		"a%0Db", "a%E2%80%A8b", "a\u2028b", "a&NewLine;b", "a%C2%85b",
	} {
		if v := normView(text); strings.Count(v, "\n") != strings.Count(text, "\n") {
			t.Errorf("normView(%q) = %q changes the line count", text, v)
		}
	}
}

// Work must stay proportional to the input.
func TestR6ScanIsLinear(t *testing.T) {
	shapes := map[string]func(n int) string{
		"home paths":        func(n int) string { return strings.Repeat("/Users/alicia/x ", n/16) },
		"one line of paths": func(n int) string { return strings.Repeat(`\Users\Al a a`, n/13) },
		"distinct accounts": func(n int) string {
			var b strings.Builder
			for i := 0; b.Len() < n; i++ {
				b.WriteString("/Users/u")
				b.WriteString(strings.Repeat(string(rune('a'+i%26)), 1+i%7))
				b.WriteString(string(rune('a' + (i/26)%26)))
				b.WriteString(string(rune('a' + (i/676)%26)))
				b.WriteString("/x\n")
			}
			return b.String()
		},
		"entities":     func(n int) string { return strings.Repeat("&#47;Users&#47;alicia&#47;x ", n/28) },
		"spaced words": func(n int) string { return strings.Repeat(`C:\Users\Al`+strings.Repeat(" a", 200)+"\n", n/412) },
		"unc":          func(n int) string { return strings.Repeat(`\\host\share$\a\b `, n/18) },
		"percent":      func(n int) string { return strings.Repeat("%25", n/3) },
		"backslashes":  func(n int) string { return strings.Repeat(`\`, n) },
		"names inside": func(n int) string { return "/Users/alicia/x " + strings.Repeat("alicia", n/6) },
	}
	for name, mk := range shapes {
		// Linearity is a COUNT, not a time: bytes and objects allocated are exact
		// under any load, where a stopwatch is not (68 s under a loaded host).
		var bytes, objs [2]uint64
		for i, n := range []int{1 << 15, 1 << 17} {
			text := mk(n)
			var before, after runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&before)
			ScanKnown(text, nil)
			Rewrite(text, nil, Env{})
			runtime.ReadMemStats(&after)
			bytes[i] = after.TotalAlloc - before.TotalAlloc
			objs[i] = after.Mallocs - before.Mallocs
		}
		t.Logf("%-18s 32 KiB %d B %d objs, 128 KiB %d B %d objs", name, bytes[0], objs[0], bytes[1], objs[1])
		// 4x the input may cost 4x; 12x is the sign of a quadratic term. The
		// floor keeps a tiny base from turning a constant into a ratio.
		if bytes[1] > 12*bytes[0]+(1<<20) {
			t.Errorf("%s: 4x the input allocated %d B -> %d B", name, bytes[0], bytes[1])
		}
		if objs[1] > 12*objs[0]+1024 {
			t.Errorf("%s: 4x the input allocated %d -> %d objects", name, objs[0], objs[1])
		}
	}
}

// FuzzDecodeEscapes: the head has no fuzz target for decodeEscapes or
// decodeRune (only FuzzRewrite, whose seeds hold no escape).
func FuzzDecodeEscapes(f *testing.F) {
	for _, s := range []string{
		"&#47;Users&#47;alicia", "&#x2F;", "&#x110000;", "&#4294967296;", "&#xD800;", "&#0;",
		"%2F%252F%25252F", "%FF%C0%AF", `\u002F\uD83D\uDE00\u000a`, "&sol;&bsol;&shy;&Tab;",
		"&#37;0A", "%26%2347%3B", "&#10;", "%0A",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if len(s) > 1<<12 {
			t.Skip()
		}
		d := decodeEscapes(s)
		if strings.Count(d, "\n") != strings.Count(s, "\n") {
			t.Fatalf("decodeEscapes(%q) = %q changes the line count", s, d)
		}
		if strings.Count(normView(s), "\n") != strings.Count(s, "\n") {
			t.Fatalf("normView(%q) changes the line count", s)
		}
		if len(d) > len(s) {
			t.Fatalf("decodeEscapes(%q) grew: %d -> %d bytes", s, len(s), len(d))
		}
		ScanKnown(s, nil)
	})
}

// FuzzScanTerminates: an input of at most 4 KiB must be scanned and rewritten
// within seconds. The step that does not return is named with the input.
func FuzzScanTerminates(f *testing.F) {
	for _, s := range []string{
		"&#47;Users&#47;alicia", "%2F%252F%25252F", `\u002F\uD83D\uDE00\u000a`, "&sol;&bsol;&shy;&Tab;",
		`C:\Users\Al a a a`, `\\host\share$\a\b`, "/Users/alicia/x alicia",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if len(s) > 1<<12 {
			t.Skip()
		}
		steps := []struct {
			name string
			run  func()
		}{
			{"decodeEscapes", func() { decodeEscapes(s) }},
			{"normView", func() { normView(s) }},
			{"Identities", func() { Identities(s) }},
			{"ScanKnown", func() { ScanKnown(s, nil) }},
			{"Rewrite", func() { Rewrite(s, nil, Env{}) }},
		}
		for _, st := range steps {
			done := make(chan struct{})
			go func() { defer close(done); st.run() }()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatalf("%s did not return in 5s on %d bytes: %q", st.name, len(s), s)
			}
		}
	})
}

func FuzzDecodeRune(f *testing.F) {
	for _, n := range []uint64{0, 0x1f, 0x20, 0x2f, 0x7f, 0xD800, 0xDFFF, 0xFFFD, 0x10FFFF, 0x110000, 1 << 31, 1 << 32, 1<<64 - 1} {
		f.Add(n)
	}
	f.Fuzz(func(t *testing.T, n uint64) {
		got := decodeRune(n, "orig")
		if got == "orig" {
			return
		}
		r, size := utf8.DecodeRuneInString(got)
		if size != len(got) || uint64(r) != n || r < 0x20 || r == 0x7f || (r == utf8.RuneError && n != 0xFFFD) {
			t.Fatalf("decodeRune(%#x) = %q", n, got)
		}
	})
}
