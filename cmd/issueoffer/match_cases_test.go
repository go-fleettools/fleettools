// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package main

import "testing"

// Offers the matcher must refuse, in the phrasings the user meets most.
func TestOffersAreRefused(t *testing.T) {
	for _, s := range []string{
		"Shall I go ahead with opening an issue for this?", // gerund: open+ing
		"Should I start by filing an issue upstream?",      // gerund
		"Want me to file a fleettools issue?",              // repo name as qualifier
		"Veux-tu que j'ouvre un issue pour ça ?",           // masculine "un" (franglais)
		"Je peux créer un issue de suivi.",                 // masculine "un"
		"Veux-tu que j'en ouvre une ?",                     // pronoun "en"
		"Shall I open an *issue*?",                         // emphasis on the noun
		"Shall I open an issue?\n\nPR #12 is merged.",      // offer in the penultimate paragraph
		// plain forms, no frame word
		"J'ouvre une issue pour ça ?",
		"Je crée une issue pour le suivi ?",
		"Dois-je ouvrir une issue ?",
		"Je vous propose d'ouvrir une issue.",
		"Open an issue for this?",
		"Tout est vert. Open an issue for the descriptor?",
	} {
		if _, ok := judge(s); !ok {
			t.Errorf("offer not refused: %q", s)
		}
	}
}

// Mentions that are not offers: reports, state of an issue, quotations.
func TestMentionsAreNotRefused(t *testing.T) {
	for _, s := range []string{
		"The CI log shows an issue with the Windows runner.",
		"The generated file has an issue with CRLF line endings.",
		"Merging this now could create a new issue for Windows users.",
		"That would raise another issue: the cache key.",
		"The open PR has an issue with gofmt.",
		"Open the GitHub issue #178 to read the logs.",
		"issue #12 is closed",
		"The issue is that the cache is stale.",
		"j'ai ouvert la PR #5",
		"J'ai ouvert une PR pour ça.",
		"Issue #178 fermée.",
		"Ferme l'issue #178.",
		"Closes #12. Commented on fleettools#363.",
		"Open the issue #12 to see why?",
		"Les tests passent. `Shall I open an issue?` est ce que la porte refuse.",
		"> Je crée une issue pour le suivi ?",
		"```\nOpen an issue for this?\n```",
	} {
		if p, ok := judge(s); ok {
			t.Errorf("mention refused: %q (%q)", s, p)
		}
	}
}

// The waiver is read on prose: a quotation of the gate's own line, with its
// placeholder, waives nothing.
func TestQuotedWaiverDoesNotWaive(t *testing.T) {
	for _, s := range []string{
		"The gate wants this line:\n\n```\nissue, not PR: <reason>\n```\n\nShall I open an issue?",
		"> issue, not PR: <reason>\n\nShall I open an issue?",
	} {
		if _, ok := judge(s); !ok {
			t.Errorf("waived by a quoted placeholder: %q", s)
		}
	}
}
