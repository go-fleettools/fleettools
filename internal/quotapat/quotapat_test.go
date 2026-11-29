package quotapat

import "testing"

func TestClaims(t *testing.T) {
	yes := []string{
		"la limite hebdomadaire de Sonnet a été atteinte aujourd'hui.",
		"The HEVC agent hit the account's 5-hour usage limit at 13:28.",
		"Deux agents sont arrêtés par la limite des 5 heures de Sonnet jusqu'à 19:30.",
		"The agent stopped on the usage limit.",
		"The agent got a 429 error from the Claude API, the session resets at 18:00.",
		"Sonnet is unavailable until tomorrow.",
		"Si la limite hebdomadaire est atteinte, on attend.",
		"Is the weekly limit reached?",
	}
	no := []string{
		"gh: API rate limit exceeded, the quota resets at 21:06.",
		"The GitHub secondary rate limit resets in 60 s.",
		"PR #429 is merged.",
		"The gate matches «la limite hebdomadaire de Sonnet».",
		"```\nthe weekly limit of Sonnet\n```",
		"Il refusera un message qui cite la limite des 5 heures.",
		"Disk quota exceeded on the runner.",
		"Done, all green.",
	}
	for _, s := range yes {
		if len(Claims(s)) == 0 {
			t.Errorf("want a claim: %q", s)
		}
	}
	for _, s := range no {
		if c := Claims(s); len(c) != 0 {
			t.Errorf("want none: %q got %+v", s, c)
		}
	}
}

func TestEvidence(t *testing.T) {
	yes := []string{
		"You've hit your 5-hour limit",
		`{"type":"error","error":{"type":"rate_limit_error"}}`,
		"API Error: 429 too many requests",
		"usage_limit_reached",
		"you reached the weekly limit",
	}
	no := []string{
		"gh: API rate limit exceeded for user ID 1 (HTTP 403)",
		"You have exceeded a secondary rate limit on github.com",
		"all tests passed",
		"",
	}
	for _, s := range yes {
		if !Evidence(s) {
			t.Errorf("want evidence: %q", s)
		}
	}
	for _, s := range no {
		if Evidence(s) {
			t.Errorf("want none: %q", s)
		}
	}
}

func TestLoose(t *testing.T) {
	if !Loose.MatchString("quota exceeded") || Loose.MatchString("all good") {
		t.Fatal("Loose changed")
	}
}

func FuzzClaims(f *testing.F) {
	f.Add("la limite hebdomadaire de Sonnet")
	f.Add("```\nx\n```«»\"")
	f.Add("")
	f.Fuzz(func(t *testing.T, s string) {
		_ = Claims(s)
		_ = Evidence(s)
	})
}
