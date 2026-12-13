package privpath

import (
	"runtime"
	"strings"
	"testing"
)

// Security review r5 (second pass) of #562 at f20606b. All names are synthetic.
// Each case runs what export runs (helper r5, review562r5_sec_test.go): Rewrite,
// then ScanKnown with the identities of the ORIGINAL. A failure is a text that is
// certified (0 residual findings) while a private name is still in the output.

func TestSecR5bHomeShapes(t *testing.T) {
	cases := []struct {
		name, text string
		private    []string
	}{
		{"shell-escaped space", "cd /Users/Jean\\ Dupont/Documents/x.tex\n", []string{"dupont"}},
		{"shell-escaped space lower", "cd /home/jean\\ dupont/x.tex\n", []string{"dupont"}},
		{"plus for space", "in file:///Users/Jean+Dupont/x.tex\n", []string{"dupont"}},
		{"no-break space", "in C:\\Users\\Jean\u00a0Dupont\\x.tex\n", []string{"dupont"}},
		{"spaced unix lower", "in /Users/jean dupont/Documents/x.tex\n", []string{"dupont"}},
		{"spaced windows lower at end", "cd C:\\Users\\jean dupont\n", []string{"dupont"}},
		{"domain then account", "in /home/CONTOSO/jdupont/thesis/x.tex\n", []string{"jdupont"}},
		{"domain then account lower", "in /home/contoso.example/jdupont/x.tex\n", []string{"jdupont"}},
		{"file uri lower users", "in file:///users/roberto/y.tex\n", []string{"roberto"}},
		{"html entity leading zero", "in &#047;Users&#047;roberto&#047;x\n", []string{"roberto"}},
		{"html entity long hex", "in &#x002F;Users&#x002F;roberto&#x002F;x\n", []string{"roberto"}},
		{"html named entity", "in &sol;Users&sol;roberto&sol;x\n", []string{"roberto"}},
		{"double percent", "in %252FUsers%252Froberto%252Fx\n", []string{"roberto"}},
		{"json escape", "in \\u002fUsers\\u002froberto\\u002fx\n", []string{"roberto"}},
		{"division slash", "in /Users\u2215roberto\u2215x.tex\n", []string{"roberto"}},
		{"fraction slash", "in \u2044Users\u2044roberto\u2044x.tex\n", []string{"roberto"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { r5(t, c.text, c.private...) })
	}
}

// Two prefixes that are not recognised yet: go-fleettools/fleettools#570.
func TestSecR5bHomesAndDocumentsAndSettings(t *testing.T) {
	t.Skip("go-fleettools/fleettools#570: /homes/ and Documents and Settings are not home prefixes yet")
	r5(t, "in C:\\Documents and Settings\\roberto\\Desktop\\x.tex\n", "roberto")
	r5(t, "in /homes/roberto/x.tex\n", "roberto")
}

func TestSecR5bProseVariants(t *testing.T) {
	cases := []struct {
		name, text string
		private    []string
	}{
		{"greek omicron", "in /Users/roberto/x.tex\nsigned r\u03bfbert\u03bf\n", []string{"r\u03bfbert\u03bf"}},
		{"greek alpha", "in /Users/alicia/x.tex\nsigned \u03b1lici\u03b1\n", []string{"\u03b1lici\u03b1"}},
		{"cyrillic komi de", "in /Users/dupont/x.tex\nsigned \u0501upont\n", []string{"\u0501upont"}},
		{"latin alpha", "in /Users/alicia/x.tex\nsigned \u0251lici\u0251\n", []string{"\u0251lici\u0251"}},
		{"left-to-right mark", "in /Users/alicia/x.tex\nsigned ali\u200ecia\n", []string{"ali\u200ecia"}},
		{"invisible times", "in /Users/alicia/x.tex\nsigned ali\u2062cia\n", []string{"ali\u2062cia"}},
		{"variation selector", "in /Users/alicia/x.tex\nsigned ali\ufe0fcia\n", []string{"ali\ufe0fcia"}},
		{"tag character", "in /Users/alicia/x.tex\nsigned ali\U000e0061cia\n", []string{"ali\U000e0061cia"}},
		{"html soft hyphen", "in /Users/alicia/x.tex\nsigned ali&shy;cia\n", []string{"ali&shy;cia"}},
		{"markdown emphasis inside", "in /Users/alicia/x.tex\nsigned ali**cia**\n", []string{"ali**cia"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { r5(t, c.text, c.private...) })
	}
}

func TestSecR5bShareShapes(t *testing.T) {
	cases := []struct {
		name, text string
		private    []string
	}{
		{"file uri with host", "see file://fileserver/alicia$/thesis/main.tex\n", []string{"fileserver", "alicia"}},
		{"smb uri", "see smb://fileserver/alicia$/thesis/main.tex\n", []string{"fileserver", "alicia"}},
		{"webdav host", "see \\\\fileserver@SSL\\alicia$\\thesis\\main.tex\n", []string{"fileserver", "alicia"}},
		{"odd lead", "see \\\\\\fileserver\\alicia$\\thesis\\main.tex\n", []string{"fileserver", "alicia"}},
		{"share root only", "net use Z: \\\\fileserver\\alicia$\n", []string{"fileserver", "alicia"}},
		{"share root quoted", "net use Z: \"\\\\fileserver\\alicia$\" /persistent:yes\n", []string{"fileserver", "alicia"}},
		{"scp host", "scp roberto@fileserver:/home/roberto/x.tex .\n", []string{"fileserver"}},
		{"ipv6 literal", "see \\\\[fe80::1]\\alicia$\\thesis\\main.tex\n", []string{"alicia"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { r5(t, c.text, c.private...) })
	}
}

// Issue #569 at this head: the gate's own redaction of a share whose second
// component is a home word.
func TestSecR5bIssue569(t *testing.T) {
	t.Skip("go-fleettools/fleettools#569: RedactKnown (Redact) leaves the host of a share whose second component is a home word; its callers are tracked there")
	text := "see \\\\fileserver\\home\\alicia\\thesis\\x.tex\n"
	out, n := RedactKnown(text, nil)
	t.Logf("RedactKnown: %q (%d)", out, n)
	if strings.Contains(out, "fileserver") {
		t.Errorf("RedactKnown leaves the host: %q", out)
	}
	r5(t, text, "fileserver", "alicia")
}

// Memory: what Rewrite and the re-scan allocate for a non-ASCII text, as a
// multiple of the input. export accepts 64 MiB.
func TestSecR5bMemoryMultiple(t *testing.T) {
	t.Skip("go-fleettools/fleettools#572: allocation is 84-143x the input, no bound yet")
	line := "in /Users/alicia/x.tex \u00e9t\u00e9 \u043f\u0440\u0438\u0432\u0435\u0442 \u4e16\u754c signed alicia\n"
	text := strings.Repeat(line, (2<<20)/len(line))
	for name, f := range map[string]func(){
		"Rewrite":   func() { Rewrite(text, nil, Env{}) },
		"ScanKnown": func() { ScanKnown(text, []string{"alicia"}) },
		"one line":  func() { Rewrite(strings.ReplaceAll(text, "\n", " "), nil, Env{}) },
	} {
		var a, b runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&a)
		f()
		runtime.ReadMemStats(&b)
		mult := float64(b.TotalAlloc-a.TotalAlloc) / float64(len(text))
		t.Logf("%s: %d bytes in, %.1fx allocated in total", name, len(text), mult)
		if mult > 64 {
			t.Errorf("%s allocates %.0fx its input: 64 MiB in is over %.0f GiB", name, mult, mult*64/1024)
		}
	}
}

// Time: one long line holding many distinct accounts and their bare names.
func TestSecR5bOneLineManyAccounts(t *testing.T) {
	build := func(n int) string {
		var b strings.Builder
		for k := 0; k < n; k++ {
			b.WriteString("/home/acct")
			b.WriteString(strings.Repeat("q", 1+k%7))
			b.WriteString(string(rune('a'+k%26)) + string(rune('a'+(k/26)%26)) + string(rune('a'+(k/676)%26)))
			b.WriteString("/x signed by them ")
		}
		return b.String() + "\n"
	}
	small, large := build(2000), build(8000)
	for name, f := range map[string]func(string){
		"Rewrite":   func(s string) { Rewrite(s, nil, Env{}) },
		"ScanKnown": func(s string) { ScanKnown(s, nil) },
	} {
		// A COUNT, not a time: a stopwatch read x11.3 on a loaded host for an
		// unchanged tree. Bytes and objects allocated are exact under any load.
		count := func(s string) (uint64, uint64) {
			var before, after runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&before)
			f(s)
			runtime.ReadMemStats(&after)
			return after.TotalAlloc - before.TotalAlloc, after.Mallocs - before.Mallocs
		}
		bs, os := count(small)
		bl, ol := count(large)
		t.Logf("%s: input x4, %d B %d objs -> %d B %d objs", name, bs, os, bl, ol)
		// Linear is x4; x8 is the sign of a term that grows faster.
		if bl > 8*bs+(1<<20) {
			t.Errorf("%s: input x4 allocated %d B -> %d B", name, bs, bl)
		}
		if ol > 8*os+1024 {
			t.Errorf("%s: input x4 allocated %d -> %d objects", name, os, ol)
		}
	}
}
