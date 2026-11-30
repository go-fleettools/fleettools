package quotapat

import "testing"

// Swept from a real transcript (d42196df…): refused at base 3fe1c8c, allowed at
// 9dde005. The model word ("Claude") and the cap word ("épuisé") now land in
// two sentences because the splitter cuts inside the bold span.
func TestReview513cBoldForecastStillAClaim(t *testing.T) {
	s := "**Attention au budget hebdomadaire Claude : il est déjà à 73 %, et il ne se renouvelle que jeudi 3 décembre à 15h.** À ce rythme, il pourrait être épuisé avant."
	if len(Claims(s)) == 0 {
		t.Fatalf("no claim in %q", s)
	}
}
