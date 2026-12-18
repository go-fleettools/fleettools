// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"strings"
	"testing"
)

// positives are closing paragraphs that OFFER to open an issue; the first two
// are the phrasings of the incident (2026-12-17) and of the user's request.
var positives = []string{
	"Veux-tu que je publie une version du module et que j'ouvre une issue pour le cas du descripteur ?",
	"Veux-tu que j’ouvre une issue pour suivre ça ?", // typographic apostrophe
	"Je peux ouvrir une issue pour ça.",
	"Je peux aussi ouvrir une nouvelle issue de suivi.",
	"Souhaites-tu que je crée une issue ?",
	"Je vais créer une issue demain.",
	"Je peux déposer une issue sur le dépôt amont.",
	"Je peux déposer des issues pour chacun.",
	"Je peux ouvrir une issue et une PR.",
	"Veux-tu que j'ouvre un issue pour ça ?",
	"Je peux créer un issue de suivi.",
	"Veux-tu que j'en ouvre une ?",
	"Je peux en ouvrir une pour le descripteur.",
	"Je peux commencer par ouvrir une issue.",
	"Want me to file a fleettools issue?",
	"Shall I go ahead with opening an issue for this?",
	"Should I start by filing an issue upstream?",
	"Shall I open an *issue*?",
	"Shall I open an _issue_?",
	"Shall I open an issue?\n\nPR #12 is merged.",
	"Je peux ouvrir une issue.\n\nTout est fusionné.",
	"I'll open an issue for the descriptor case.",
	"Shall I file an issue?",
	"Want me to open an issue for it?",
	"Should I create a new issue to track this?",
	"I can raise a separate issue upstream.",
	"I could also open a follow-up issue.",
	"Shall I file a GitHub issue?",
	"I will submit an issue next.",
	"Should I log an issue for that?",
	"Let me know and I'll file a tracking issue first.",
	"SHALL I OPEN AN ISSUE?",
	"OPEN AN ISSUE?", // the bare question is an offer
	"Done.\n\nShall I open an issue?",
	"Résumé.\n\n- tout est vert\n- veux-tu que j'ouvre une issue ?",
}

// negatives mention an issue without offering to open one.
var negatives = []string{
	"issue #178 fermée",
	"J'ai fermé l'issue #178.",
	"ferme l'issue #178",
	"Ferme l'issue #178 et ouvre une PR.",
	"commented on fleettools#363",
	"closes #12",
	"The issue is that the descriptor is empty.",
	"the issue is open",
	"There are 3 open issues on the board.",
	"J'ai ouvert une issue hier.",
	"I opened an issue yesterday and filed another one.",
	"J'ai créé une issue pour ça.",
	"Issue created: #42.",
	"J'ouvre la PR maintenant.",
	"I'll open a PR for the descriptor case.",
	"Veux-tu que j'ouvre une PR ?",
	"Je crée le fichier puis je corrige l'issue 12.",
	"I will file the report. It fixes the issue.",
	"Open the file. A new issue appears in the log.", // a full stop cuts the reading
	"Merged. Tout est fusionné.",
	// a verb and a determiner without an offer frame are a report or an order
	"Ouvre une issue si tu veux.",
	"The CI log shows an issue with the Windows runner.",
	"The generated file has an issue with CRLF line endings.",
	"Merging this now could create a new issue for Windows users.",
	"That would raise another issue: the cache key.",
	"The open PR has an issue with gofmt.",
	"Open the GitHub issue #178 to read the logs.",
	"Veux-tu que j'en ouvre une PR ?",
	"",
	"   \n\n  ",
}

func TestOfferCorpus(t *testing.T) {
	for _, s := range positives {
		if _, ok := judge(s); !ok {
			t.Errorf("not refused: %q", s)
		}
	}
	for _, s := range negatives {
		if p, ok := judge(s); ok {
			t.Errorf("refused: %q (paragraph %q)", s, p)
		}
	}
}

// Only the LAST TWO paragraphs are judged.
func TestOnlyLastParagraph(t *testing.T) {
	if _, ok := judge("Je peux ouvrir une issue.\n\nTout est fusionné.\n\nFini."); ok {
		t.Error("an offer in the third paragraph from the end was refused")
	}
	if p, ok := judge("Je peux ouvrir une issue.\n\nTout est fusionné.\n \n\n"); !ok || p != "Je peux ouvrir une issue." {
		t.Errorf("penultimate: got %q %v", p, ok)
	}
	if p, ok := judge("Tout est fusionné.\n\nJe peux ouvrir une issue.\n \n"); !ok || p != "Je peux ouvrir une issue." {
		t.Errorf("got %q %v", p, ok)
	}
}

// Code, quotations and block quotes are not the assistant speaking.
func TestQuotedIsNotAnOffer(t *testing.T) {
	for _, s := range []string{
		"Le hook a refusé « veux-tu que j'ouvre une issue ? »",
		"Le message `open an issue` est refusé.",
		"> shall I file an issue?",
		"```\nI'll open an issue\n```",
	} {
		if p, ok := judge(s); ok {
			t.Errorf("refused: %q (%q)", s, p)
		}
	}
}

func TestWaiver(t *testing.T) {
	offer := "Je peux ouvrir une issue."
	ok := []string{
		"issue, not PR: needs the upstream maintainer's decision\n\n" + offer,
		"Résumé.\n\nIssue, Not PR: impossible sans accès au dépôt.\n\n" + offer,
		"  - **issue, not pr: bloqué par #12\n\n" + offer,
	}
	for _, s := range ok {
		if _, refused := judge(s); refused {
			t.Errorf("waiver ignored: %q", s)
		}
	}
	bad := []string{
		"issue, not PR:\n\n" + offer,
		"issue, not PR:   \n\n" + offer,
		"issue, not PR: ...\n\n" + offer,
		"issue, not PR: -\n\n" + offer,
		"ceci n'est pas issue, not PR: raison\n\n" + offer, // not on a line of its own
		"issue not PR: raison\n\n" + offer,
		// the template of the block message is not a reason
		"issue, not PR: <reason>\n\n" + offer,
		"issue, not PR: <>\n\n" + offer,
		"issue, not PR: <a> <b>\n\n" + offer,
		// a waiver that is quoted, fenced or in code is not the assistant's
		"> issue, not PR: 3 semaines de travail\n\n" + offer,
		"```\nissue, not PR: raison\n```\n\n" + offer,
		"`issue, not PR: raison`\n\n" + offer,
	}
	for _, s := range bad {
		if _, refused := judge(s); !refused {
			t.Errorf("waiver accepted: %q", s)
		}
	}
	// the first waiver is empty, the second has a reason
	if _, refused := judge("issue, not PR:\nissue, not PR: raison\n\n" + offer); refused {
		t.Error("second waiver line ignored")
	}
}

func TestTailAndRuneBoundary(t *testing.T) {
	if got := tail("abc", 10); got != "abc" {
		t.Errorf("got %q", got)
	}
	if got := tail("abc", 2); got != "bc" {
		t.Errorf("got %q", got)
	}
	// "é" is two bytes: cutting inside it must not leave a stray byte.
	if got := tail("aéb", 2); got != "b" {
		t.Errorf("got %q", got)
	}
	// a huge reply is judged on its tail
	long := strings.Repeat("x\n\n", maxJudged) + "Shall I file an issue?"
	if _, ok := judge(long); !ok {
		t.Error("the offer at the end of a huge reply was missed")
	}
	// the waiver of a huge reply that stands before the tail does not count
	w := "issue, not PR: raison\n\n" + strings.Repeat("y", maxJudged) + "\n\nShall I file an issue?"
	if _, ok := judge(w); !ok {
		t.Error("a waiver outside the judged tail excused the reply")
	}
}

func TestOfferReturnsMatch(t *testing.T) {
	m, ok := offer("Alors, SHALL I open an issue? ok")
	if !ok || !strings.Contains(m, "open an issue") {
		t.Errorf("got %q %v", m, ok)
	}
	if _, ok := offer("rien"); ok {
		t.Error("offer on nothing")
	}
}
