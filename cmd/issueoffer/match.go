// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/go-fleettools/fleettools/internal/textprose"
)

// ⛔ What is an OFFER to open an issue. Two things, in this order, and neither
// alone is enough:
//
//  1. an OFFER FRAME addressed to the user, in the first or second person
//     ("shall I", "I'll", "want me to", "let me", "je peux", "que j'", "veux-tu
//     que je"), then up to six words ("also", "go ahead with", "start by");
//  2. a verb of opening (open, file, create, raise, submit, log; ouvrir, créer,
//     déposer, soumettre, rédiger; every tense and the gerund, never the past
//     participle) directly followed by an indefinite determiner, up to two
//     qualifier words ("new", "a fleettools issue") and the word issue.
//
// The frame is what separates the offer from the reports that merely hold the
// letters: "the CI log shows an issue", "the file has an issue", "this could
// create a new issue for users", "that would raise another issue", "the open PR
// has an issue", "open the GitHub issue #178". The determiner separates it from
// "the issue is that", "issue #178 fermée", "ferme l'issue #178", "closes #12",
// "commented on fleettools#363" and from "open issues" (a count, not an act).
//
// \b is ASCII-only in RE2 and é is not a word byte, so the letter boundary is
// spelled out: "crée" must not end where "créé" does.
const (
	before = `(?:^|[^\p{L}])`
	after  = `(?:[^\p{L}]|$)`
	words  = `(?:\s+[\p{L}'-]+)`
	// sep joins the frame to the verb: a space, or the apostrophe of "j'ouvre".
	sep = `(?:\s+|')`

	frameEN = `(?:(?:shall|should|can|could|may|might|will|would)\s+i` +
		`|i(?:'ll|'d|'m\s+going\s+to)` +
		`|i\s+(?:can|could|will|would|shall|should|may|might|propose\s+to|suggest|plan\s+to|want\s+to)` +
		`|me\s+to|let\s+me|let's|happy\s+to|go\s+ahead\s+and)`
	frameFR = `(?:que\s+j|que\s+je|je\s+(?:peux|pourrais|vais|veux|voudrais|propose\s+de|suggère\s+de)` +
		`|j'(?:peux|aimerais|irai)|(?:laisse|laissez|permets|permettez)-moi)`

	// directFR is a subject that offers by itself: "j'", "je", "je vous", "dois-je",
	// "puis-je", "je vous propose d'" (the verb follows at once).
	directFR = `(?:j'|je\s+(?:vous\s+|te\s+)?|(?:dois|puis)-je\s+` +
		`|je\s+(?:vous\s+|te\s+)?(?:propose|suggère)\s+d(?:e\s+|'))`

	verbEN = `(?:open(?:ing)?|fil(?:e|ing)|creat(?:e|ing)|rais(?:e|ing)|submit(?:ting)?|log(?:ging)?)`
	openFR = `ouvr(?:e|es|ir|irai|irais|ira|ons|ant)`
	verbFR = `(?:` + openFR + `|cr[ée](?:e|es|er|erai|erais|era|ant)|d[ée]pos(?:e|es|er|erai|erais|era|ant)` +
		`|soumett(?:re|ant)|soumets|rédig(?:e|es|er|erai|erais|era|eant))`

	detEN  = `(?:an?|another|one|some|new|separate)`
	detFR  = `(?:une|un|des|deux|plusieurs|nouvel|nouvelle|autre|autres)`
	qualif = `(?:\s+[\p{L}'-]+){0,2}`
)

var offerRE = regexp.MustCompile(`(?:` + before +
	`(?:` +
	// English
	frameEN + words + `{0,6}\s+` + verbEN + `\s+` + detEN + qualif + `\s+issues?` +
	`|` +
	// French
	frameFR + words + `{0,6}` + sep + verbFR + `\s+` + detFR + qualif + `\s+issues?` +
	`|` +
	// French pronoun: "que j'en ouvre une ?", "je peux en ouvrir une"
	// (the bare "une" must end the clause, or be followed by a word that does not
	// name something else: "j'en ouvre une PR" is not an offer)
	frameFR + words + `{0,6}` + sep + `en\s+` + openFR + `\s+(?:une|un)` +
	`(?:\s*[^\p{L}\s]|$|\s+(?:pour|de|afin|si|aussi|puis|demain))` +
	`|` +
	// French, the verb straight after the subject: "J'ouvre une issue ?",
	// "Je crée une issue", "Dois-je ouvrir une issue ?", "Je vous propose
	// d'ouvrir une issue" ("j'ai ouvert" has no verbFR form)
	directFR + verbFR + `\s+` + detFR + qualif + `\s+issues?` +
	`)` + after + `)` +
	`|` +
	// English, the question that is only the verb: "Open an issue for this?"
	`(?:^|[.!?]\s+)` + verbEN + `\s+` + detEN + qualif + `\s+issues?[^.!?]{0,80}\?`)

// waiverRE is the one escape: a line of the reply that says `issue, not PR:`
// and gives a reason. A boolean or an environment variable would be a switch
// nobody reads; a reason is read by the user.
var waiverRE = regexp.MustCompile(`(?im)^[ \t*_-]*issue, not pr:[ \t]*(.*)$`)

// placeholderRE is a <…> template slot: the reason of the block message itself
// is `<reason>`, which is not one.
var placeholderRE = regexp.MustCompile(`<[^>]*>`)

// reasonRE: a reason is something with a letter or a digit in it.
var reasonRE = regexp.MustCompile(`[\p{L}\p{N}]`)

// waived reports whether the reply carries a waiver line with a reason. It is
// given the PROSE of the reply: a waiver inside a code fence, a code span or a
// block quote is a quotation of one, not the assistant's reason.
func waived(prose string) bool {
	for _, m := range waiverRE.FindAllStringSubmatch(prose, -1) {
		if reasonRE.MatchString(placeholderRE.ReplaceAllString(m[1], "")) {
			return true
		}
	}
	return false
}

// maxJudged bounds what is read of a reply: the last 64 KiB, which is where the
// closing paragraphs stand.
const maxJudged = 64 << 10

// judgedParagraphs is how many closing paragraphs are judged: the last, and the
// one before it ("Shall I open an issue?" then a one-line status).
const judgedParagraphs = 2

// tail keeps the last n bytes of s, starting on a rune boundary.
func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[len(s)-n:]
	for len(s) > 0 && !utf8.RuneStart(s[0]) {
		s = s[1:]
	}
	return s
}

var paragraphBreak = regexp.MustCompile(`\n[ \t]*\n`)

// closingParagraphs are the last n non-blank paragraphs of text, last first.
func closingParagraphs(text string, n int) []string {
	var out []string
	for len(out) < n {
		p, rest := lastParagraph(text)
		if p == "" {
			break
		}
		out = append(out, p)
		text = rest
	}
	return out
}

// lastParagraph is the last non-blank paragraph of text and what precedes it.
func lastParagraph(text string) (string, string) {
	ps := paragraphBreak.Split(text, -1)
	for i := len(ps) - 1; i >= 0; i-- {
		if p := strings.TrimSpace(ps[i]); p != "" {
			return p, strings.Join(ps[:i], "\n\n")
		}
	}
	return "", ""
}

// normalise lowercases, folds the typographic apostrophes and drops the
// emphasis marks (*issue*, _issue_).
func normalise(s string) string {
	s = strings.ToLower(s)
	return strings.NewReplacer("’", "'", "ʼ", "'", "‘", "'", "*", "", "_", "").Replace(s)
}

// offer returns the part of paragraph that offers to open an issue.
func offer(paragraph string) (string, bool) {
	m := offerRE.FindString(normalise(paragraph))
	if m == "" {
		return "", false
	}
	return strings.TrimSpace(m), true
}

// judge is the verdict on a whole reply: the last two paragraphs of what the
// assistant SAYS (code, quotations and block quotes are not read), unless the
// reply carries a waiver. It returns the offending paragraph.
func judge(reply string) (string, bool) {
	text := textprose.Prose(tail(reply, maxJudged))
	if waived(text) {
		return "", false
	}
	p, ok := offering(closingParagraphs(text, judgedParagraphs))
	if !ok {
		return "", false
	}
	return p, true
}

// offering is the first of paragraphs that offers to open an issue.
func offering(paragraphs []string) (string, bool) {
	for _, p := range paragraphs {
		if _, ok := offer(p); ok {
			return p, true
		}
	}
	return "", false
}
