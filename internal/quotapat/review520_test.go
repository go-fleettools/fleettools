package quotapat

import "testing"

// Review of #520: claims that must be found (merge-only bold claims after a
// stray ** that the flanking rule mis-reads), alone and behind stray markers.
func TestReview520Hidden(t *testing.T) {
	claimS := []string{
		"**Budget Claude à 73 %.** À ce rythme, épuisé avant lundi.",
		"**Sonnet: 95 % used.** The weekly cap is reached at 15h.",
		"**Opus is at 95 %.** Capped until Monday.",
	}
	prefixes := map[string]string{
		"kwargs":      "Call f(**kwargs) here. ",
		"spaced pow":  "Cost is n ** 2 here. ",
		"code span":   "Run `x **y` now. ",
		"escaped":     `Write \** literally. `,
		"link label":  "See [**docs] now. ",
		"intraword *": "Voir**Opus est cité. ",
		"none":        "",
	}
	for _, s := range claimS {
		if len(Claims(s)) == 0 {
			t.Errorf("alone, no claim: %q", s)
		}
		for name, p := range prefixes {
			if len(Claims(p+s)) == 0 {
				t.Errorf("HIDDEN by %s: %q", name, p+s)
			}
		}
	}
	// a claim whose own opening run is intraword (CommonMark: a both-flanking
	// * run opens)
	for _, s := range []string{
		"Voir**Opus is at 95 %.** Capped until Monday.",
		"Budget**Claude à 73 %.** À ce rythme, épuisé avant lundi.",
	} {
		if len(Claims(s)) == 0 {
			t.Errorf("HIDDEN intraword opener: %q", s)
		}
	}
}
