package quotapat

import "testing"

// A stray "**" (2**20) earlier on the line must not hide a bold claim after it.
func TestReview518MergeOnlyClaims(t *testing.T) {
	for _, s := range []string{
		"**Budget Claude à 73 %.** À ce rythme, épuisé avant lundi.",
		"**Sonnet: 95 % used.** The weekly cap is reached at 15h.",
		"**Opus is at 95 %.** Capped until Monday.",
	} {
		p := "The table holds 2**20 rows. " + s
		if len(Claims(s)) == 0 {
			t.Errorf("alone, no claim: %q", s)
		}
		if len(Claims(p)) == 0 {
			t.Errorf("stray ** hides the claim: %q", p)
		}
	}
}
