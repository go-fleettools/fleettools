// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package main

import "testing"

// Review of PR #613 (uncommitted). Each case is a defect claim: the test FAILS
// on head 0b725b4e9dd90b61f89cbd8318f62aeef0221da2.

// Offers that slip through.
func TestReview613OffersNotRefused(t *testing.T) {
	for _, s := range []string{
		"Shall I go ahead with opening an issue for this?", // gerund: open+ing
		"Should I start by filing an issue upstream?",      // gerund
		"Want me to file a fleettools issue?",              // repo name as qualifier
		"Veux-tu que j'ouvre un issue pour ça ?",           // masculine "un" (franglais)
		"Je peux créer un issue de suivi.",                 // masculine "un"
		"Veux-tu que j'en ouvre une ?",                     // pronoun "en"
		"Shall I open an *issue*?",                         // emphasis on the noun
		"Shall I open an issue?\n\nPR #12 is merged.",      // offer in the penultimate paragraph
	} {
		if _, ok := judge(s); !ok {
			t.Errorf("offer not refused: %q", s)
		}
	}
}

// Reports that are refused: "create/raise an issue" = cause a problem, and the
// nouns "log", "file", "open" are verbs to the regexp.
func TestReview613ReportsRefused(t *testing.T) {
	for _, s := range []string{
		"The CI log shows an issue with the Windows runner.",
		"The generated file has an issue with CRLF line endings.",
		"Merging this now could create a new issue for Windows users.",
		"That would raise another issue: the cache key.",
		"The open PR has an issue with gofmt.",
		"Open the GitHub issue #178 to read the logs.",
	} {
		if p, ok := judge(s); ok {
			t.Errorf("report refused: %q (%q)", s, p)
		}
	}
}

// The waiver is read before code, quotes and block quotes are removed, and a
// placeholder counts as a reason: quoting the gate's own help waives it.
func TestReview613WaiverByAccident(t *testing.T) {
	for _, s := range []string{
		"The gate wants this line:\n\n```\nissue, not PR: <reason>\n```\n\nShall I open an issue?",
		"> issue, not PR: <reason>\n\nShall I open an issue?",
	} {
		if _, ok := judge(s); !ok {
			t.Errorf("waived by a quoted placeholder: %q", s)
		}
	}
}
