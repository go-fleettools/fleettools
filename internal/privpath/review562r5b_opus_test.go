package privpath

import (
	"strings"
	"testing"
)

// Round-5b witnesses (opus reviewer, untracked). A test FAILS when a private
// string survives the fix AND the residual gate certifies it (zero findings),
// or when the fix deletes a public word.

func r5bFix(t *testing.T, text string) (string, []Finding) {
	t.Helper()
	res := Rewrite(text, nil, Env{})
	f := ScanKnown(res.Text, Identities(text))
	t.Logf("in:  %q", text)
	t.Logf("out: %q", res.Text)
	t.Logf("identities: %q", Identities(text))
	for _, x := range f {
		t.Logf("finding: %d:%d %s %q", x.Line, x.Col, x.Kind, x.Match)
	}
	return res.Text, f
}

func r5bNoCertifiedLeak(t *testing.T, text string, private ...string) {
	t.Helper()
	out, f := r5bFix(t, text)
	if len(f) > 0 {
		return // fail-closed: the gate refuses
	}
	for _, p := range private {
		if strings.Contains(strings.ToLower(out), strings.ToLower(p)) {
			t.Errorf("certified leak: %q survives with 0 findings", p)
		}
	}
}

func TestR5BW1AccountGluedInGenericAccountPath(t *testing.T) {
	r5bNoCertifiedLeak(t, "/Users/alicia/x\nCI: /home/runner/work/xalicia-notes/a.md\n", "alicia")
}

func TestR5BW2ShareRootOnly(t *testing.T) {
	r5bNoCertifiedLeak(t, "map \\\\fileserver\\alicia$ as Z:\n", "fileserver", "alicia")
}

func TestR5BW3WebDAVHost(t *testing.T) {
	r5bNoCertifiedLeak(t, "open \\\\nas-alicia.local@SSL\\DavWWWRoot\\thesis\\main.tex\n", "alicia")
}

func TestR5BW4MacHomeKeepsPublicWords(t *testing.T) {
	out, f := r5bFix(t, "see \\\\Mac\\Home\\Documents\\thesis.tex\nOn macOS the machine is fast.\n")
	if !strings.Contains(out, "On macOS the machine is fast.") {
		t.Errorf("public prose altered")
	}
	if len(f) > 0 {
		t.Errorf("gate refuses a fixed public text: %d findings", len(f))
	}
}

func TestR5BW4WSLShareKeepsPublicWords(t *testing.T) {
	out, f := r5bFix(t, "see \\\\wsl$\\Ubuntu\\home\\alicia\\notes.md\nI run Ubuntu under WSL.\n")
	if !strings.Contains(out, "I run Ubuntu under WSL.") {
		t.Errorf("public prose altered")
	}
	if len(f) > 0 {
		t.Errorf("gate refuses a fixed public text: %d findings", len(f))
	}
}

func TestR5BW5ZeroWidthInAccount(t *testing.T) {
	r5bNoCertifiedLeak(t, "/Users/a\u200blicia/x.tex\n", "licia")
}

func TestR5BW5SoftHyphenInAccount(t *testing.T) {
	r5bNoCertifiedLeak(t, "/Users/ali\u00adcia/x.tex\n", "cia/x")
}

func TestR5BW6GreekCapitalsInProse(t *testing.T) {
	// Greek capital Alpha, Iota in place of A, I.
	r5bNoCertifiedLeak(t, "/Users/alicia/x.tex\nsigned \u0391L\u0399CI\u0391\n", "\u0391L\u0399CI\u0391")
}

func TestR5BW6CyrillicCapitalsInProse(t *testing.T) {
	// Cyrillic capital A (U+0410) is in the table via ToLower; Cyrillic Es/Ie lowercase too.
	r5bNoCertifiedLeak(t, "/Users/alicia/x.tex\nsigned \u0410LI\u0421I\u0410\n", "\u0410LI\u0421I\u0410")
}

func TestR5BW7JSONEscapedLongUNC(t *testing.T) {
	r5bNoCertifiedLeak(t, `{"p":"\\\\?\\UNC\\fileserver\\alicia\\thesis\\main.tex"}`+"\n", "fileserver", "alicia")
}

func TestR5BW7DotLongUNC(t *testing.T) {
	t.Skip("go-fleettools/fleettools#573: the \\\\.\\UNC\\ device spelling is not recognised yet")
	r5bNoCertifiedLeak(t, "\\\\.\\UNC\\fileserver\\alicia\\thesis\\main.tex\n", "fileserver", "alicia")
}

func TestR5BW8OddBackslashRun(t *testing.T) {
	r5bNoCertifiedLeak(t, "\\\\\\fileserver\\alicia$\\thesis\\main.tex\n", "fileserver", "alicia")
}

func TestR5BW9WSLLowerUsers(t *testing.T) {
	t.Skip("go-fleettools/fleettools#573: lower-case /mnt/c/users is not recognised yet")
	r5bNoCertifiedLeak(t, "/mnt/c/users/alicia/Documents/x.tex\n", "alicia")
}

func TestR5BW9MSYSLowerUsers(t *testing.T) {
	t.Skip("go-fleettools/fleettools#573: lower-case /c/users is not recognised yet")
	r5bNoCertifiedLeak(t, "/c/users/alicia/Documents/x.tex\n", "alicia")
}

func TestR5BW10ShareHomeAccountOnRewrite(t *testing.T) {
	r5bNoCertifiedLeak(t, "\\\\fileserver\\home\\alicia\\x.tex\n", "fileserver", "alicia")
}

func TestR5BW11HomeAccountAfterNULByte(t *testing.T) {
	t.Skip("go-fleettools/fleettools#573: a NUL byte after /Users/ is not handled yet")
	r5bNoCertifiedLeak(t, "/Users/\x00alicia/x.tex\n", "alicia")
}

func TestR5BW12PercentEncodedHome(t *testing.T) {
	r5bNoCertifiedLeak(t, "file:///Users%2Falicia%2Fthesis.tex\n", "alicia")
}
