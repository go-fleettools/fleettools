package privpath

import (
	"strings"
	"testing"
)

// secR4 runs what `privscan export` runs: Rewrite, then the re-scan holding the
// identities of the ORIGINAL text. It returns the output and the number of
// findings the re-scan has (0 = export would exit 0 and certify the output).
func secR4(t *testing.T, text string) (string, int) {
	t.Helper()
	res := Rewrite(text, nil, Env{})
	left := ScanKnown(res.Text, Identities(text))
	t.Logf("OUT=%q findings=%d", res.Text, len(left))
	return res.Text, len(left)
}

func secR4Leak(t *testing.T, text string, private ...string) {
	t.Helper()
	out, n := secR4(t, text)
	low := strings.ToLower(out)
	for _, p := range private {
		if strings.Contains(low, strings.ToLower(p)) && n == 0 {
			t.Errorf("certified clean (0 findings) while the output holds %q", p)
		}
	}
}

// The account inside a larger token: a default macOS host name, a key file, a
// database name, a numbered login.
func TestSecR4AccountInsideAToken(t *testing.T) {
	for _, prose := range []string{
		"host Alicias-MacBook-Pro.local",
		"key id_rsa_alicia.pub",
		"database alicia_dev",
		"login alicia2",
		"var aliciaHome",
	} {
		t.Run(prose, func(t *testing.T) {
			secR4Leak(t, "built in /Users/alicia/thesis/main.tex\n"+prose+"\n", "alicia")
		})
	}
}

// A script written without spaces: the name is never a whole token.
func TestSecR4AccountInUnspacedScript(t *testing.T) {
	secR4Leak(t, "built in /Users/田中太郎/thesis/main.tex\n田中太郎さんの報告\n", "田中太郎")
}

// A decomposed (NFD) account in the PATH: the account class has no combining mark.
func TestSecR4DecomposedAccountInPath(t *testing.T) {
	secR4Leak(t, "built in /Users/jose\u0301phine/Documents/a.tex\nsigned jose\u0301phine\n", "phine")
}

// A UNC path whose share is not ASCII.
func TestSecR4UNCNonASCIIShare(t *testing.T) {
	secR4Leak(t, "see \\\\fileserver\\jos\u00e9phine\\thesis\\main.tex\n", "fileserver", "phine")
}

// A UNC path with doubled backslashes (JSON, Go literal).
func TestSecR4UNCDoubledBackslashes(t *testing.T) {
	secR4Leak(t, `{"file": "\\\\fileserver\\alicia$\\thesis\\main.tex"}`+"\n", "fileserver", "alicia")
}

// Two names that overlap in the prose.
func TestSecR4OverlappingNames(t *testing.T) {
	secR4Leak(t, "a /home/jean-marc/x.tex b /home/marc-antoine/y.tex\nsigned jean-marc-antoine\n", "antoine", "jean")
}

// Control: a home path inside a share.
func TestSecR4ControlHomeInsideShare(t *testing.T) {
	secR4Leak(t, `see \\nas01\projects\Users\alicia\thesis.tex`+"\nby alicia on nas01\n", "alicia", "nas01")
}
