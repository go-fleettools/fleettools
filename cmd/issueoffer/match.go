// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/go-fleettools/fleettools/internal/textprose"
)

// ⛔ What is an OFFER to open an issue. A verb of opening (open, file, create,
// raise, submit, log; ouvrir, créer, déposer, soumettre, rédiger, in any
// tense but the past participle) followed, within three words and no
// punctuation, by an INDEFINITE determiner chain and the word issue. The
// determiner is what separates the offer ("j'ouvre une issue") from the
// mentions that are not one: "the issue is that", "issue #178 fermée",
// "ferme l'issue #178", "closes #12", "commented on fleettools#363", "open
// issues" (a count, not an act). A past participle (j'ai ouvert, I opened) is a
// report, not an offer: the verb list holds no participle.
//
// \b is ASCII-only in RE2 and é is not a word byte, so the letter boundary is
// spelled out: "crée" must not end where "créé" does.
const (
	before = `(?:^|[^\p{L}])`
	after  = `(?:[^\p{L}]|$)`
	filler = `(?:\s+[\p{L}']+){0,3}\s+`
)

var offerRE = regexp.MustCompile(before +
	`(?:` +
	// English
	`(?:open|file|create|raise|submit|log)` + filler +
	`(?:(?:an?|another|one|new|separate|tracking|follow-?up|dedicated|upstream|github|gh)\s+)+issues?` +
	`|` +
	// French
	`(?:ouvr(?:e|es|ir|irai|irais|ira|ons)|crée|crées|créer|créerai|créerais|créera|cree|creer|` +
	`déposer|dépose|déposes|déposerai|déposerais|soumettre|soumets|rédiger|rédige)` + filler +
	`(?:(?:une|des|deux|plusieurs|nouvelle|nouvelles|autre|autres|petite|seconde|dernière)\s+)+issues?` +
	`)` + after)

// waiverRE is the one escape: a line of the reply that says `issue, not PR:`
// and gives a reason. A boolean or an environment variable would be a switch
// nobody reads; a reason is read by the user.
var waiverRE = regexp.MustCompile(`(?im)^[ \t>*_-]*issue, not pr:[ \t]*(.*)$`)

// reasonRE: a reason is something with a letter or a digit in it.
var reasonRE = regexp.MustCompile(`[\p{L}\p{N}]`)

// waived reports whether the reply carries a waiver line with a reason.
func waived(text string) bool {
	for _, m := range waiverRE.FindAllStringSubmatch(text, -1) {
		if reasonRE.MatchString(m[1]) {
			return true
		}
	}
	return false
}

// maxJudged bounds what is read of a reply: the last 64 KiB, which is where the
// closing paragraph stands.
const maxJudged = 64 << 10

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

// lastParagraph is the last non-blank paragraph of text.
func lastParagraph(text string) string {
	ps := paragraphBreak.Split(text, -1)
	for i := len(ps) - 1; i >= 0; i-- {
		if p := strings.TrimSpace(ps[i]); p != "" {
			return p
		}
	}
	return ""
}

// normalise lowercases and folds the typographic apostrophes.
func normalise(s string) string {
	s = strings.ToLower(s)
	return strings.NewReplacer("’", "'", "ʼ", "'", "‘", "'").Replace(s)
}

// offer returns the part of paragraph that offers to open an issue.
func offer(paragraph string) (string, bool) {
	m := offerRE.FindString(normalise(paragraph))
	if m == "" {
		return "", false
	}
	return strings.TrimSpace(m), true
}

// judge is the verdict on a whole reply: the last paragraph of what the
// assistant SAYS (code, quotations and block quotes are not read), unless the
// reply carries a waiver. It returns the offending closing paragraph.
func judge(text string) (string, bool) {
	text = tail(text, maxJudged)
	if waived(text) {
		return "", false
	}
	p := lastParagraph(textprose.Prose(text))
	if _, ok := offer(p); !ok {
		return "", false
	}
	return p, true
}
