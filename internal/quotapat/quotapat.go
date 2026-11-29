// Package quotapat holds the words of a Claude usage limit, in English and
// French, shared by the gates that refuse an unprobed claim of one: modelgate
// (a model-waiver that cites a limit) and quotaclaim (a reply that does).
package quotapat

import (
	"regexp"

	"github.com/go-fleettools/fleettools/internal/textprose"
)

// Loose finds a text that cites a limit, a quota, a 429, a reset or an
// unavailable thing. It is deliberately wide: modelgate applies it to a short
// waiver reason, where every hit is worth a probe line.
var Loose = regexp.MustCompile(`(?i)\b(limit\w*|quota\w*|429|resets?|unavailable|indisponible\w*)\b`)

// word wraps alternatives so they match whole words, accented endings included
// (\b is ASCII-only in RE2).
func word(alts string) *regexp.Regexp {
	return regexp.MustCompile(`(?i)(?:^|[^\p{L}\p{N}])(?:` + alts + `)(?:$|[^\p{L}\p{N}])`)
}

var (
	// modelTok / capTok: the whole of the model-naming test. A sentence that
	// holds a Claude model word AND a cap word is a claim, wherever the two
	// stand in it and whatever else it names: no clause split, no window, no
	// subject filter (each one was an escape the reviews found).
	modelTok = word(`claude|opus|sonnet|haiku|fable`)
	capTok   = word(`limits?|limites?|quotas?|429|caps?|capped|rate[- ]limited|throttled|exhausted|out\s+of\s+(?:usage|quota|credits?)|credits?|crédits?|unavailable|indisponible\p{L}*|plafon\p{L}*|épuisé\p{L}*|quota\s+dépassé|limite\s+de\s+débit`)

	// strong: only a Claude usage limit is spelled like this.
	strong = []*regexp.Regexp{
		word(`(?:5|five|cinq)[- ]?(?:hours?|heures?|h)\s+(?:usage\s+)?(?:limit|limite|quota)\p{L}*`),
		word(`(?:weekly|hebdomadaire)\s+(?:usage\s+)?(?:limit|limite|quota|cap)\p{L}*`),
		word(`(?:limit|limite|quota)\p{L}*\s+(?:hebdo\p{L}*|hebdomadaire\p{L}*|weekly)`),
		word(`hit\s+your\s+[^.\n]{0,40}limit`),
		word(`usage[- ]limit\p{L}*|limite\s+d['’]usage|quota\s+d['’]usage`),
		word(`plafon\p{L}*\s+(?:hebdo\p{L}*|weekly)`),
		word(`out\s+of\s+(?:claude\s+)?(?:credits?|usage|quota)\p{L}*`),
		word(`claude\s+(?:usage|credits?|quota)\s+(?:is\s+|are\s+|est\s+)?(?:exhausted|used\s+up|depleted|épuisé\p{L}*)`),
	}
	// weak: spelled the same for GitHub, a disk or a RAM; a claim only when the
	// sentence names none of those.
	weak = []*regexp.Regexp{
		word(`rate[- ]limit\p{L}*`),
		// an HTTP status, not a PR number (#429) or a rate (429 Ko/s)
		word(`(?:error|erreur|http|status|code|got|returned|hit|a|the|un|une|le|la)\s+429|429\s+(?:error|erreur|response|from|too|status)|\(429\b`),
		word(`resets?\s+(?:at|on|in|le|à|\d)[\p{L}\p{N}]*|se\s+réinitialise\p{L}*|réinitialisation`),
		word(`(?:indisponible|unavailable)\s+(?:jusqu\p{L}*|until|till)`),
		word(`plafon\p{L}*[^.\n]{0,60}(?:quota|limite|limit)\p{L}*`),
		word(`(?:à cause|because|due to|en raison)\s+(?:of\s+|de\s+)?(?:du|the|a|le|la|ce|this|that)?\s*(?:quota|rate[- ]limit|limite)\p{L}*`),
	}
	// claudeCtx: what a weak pattern needs beside it to be about Claude. On
	// this fleet "the quota" and "resets at" are GitHub's budget nine times in
	// ten (measured over 67 transcripts), so a bare one is not a claim.
	// weakNoun: a weak pattern ("resets at") is a claim only beside a usage noun.
	weakNoun = word(`usage|weekly|hebdo\p{L}*|5-hour|five-hour|quota\p{L}*|credits?|crédits?|limit\p{L}*|limite\p{L}*|plafon\p{L}*|plafond|429|unavailable|indisponible\p{L}*`)
	// numericCap: "a weekly limit of 10 PRs" is someone's budget, not Claude's.
	numericCap = regexp.MustCompile(`(?i)\b(?:limit|quota|cap|limite|plafond)\p{L}*\s+(?:of|de)\s+\d`)
	claudeCtx  = word(`agents?|sub-?agents?|sonnet|opus|haiku|fable|claude|anthropic|session|weekly|hebdo\p{L}*|5-hour|5 ?h|7-day|7 jours|plan|compte|account|team|modèle|model`)
	// other: the sentence is about something else that has a quota or a limit.
	other = word(`github|gh|rest|graphql|api\.github\.com|secondary|renovate|prwait|ghmerge|ghrelease|ghrun|ghscopes|disk|disque|ram|mémoire|memory|cpu|storage|stockage|inode|fd|ulimit|goroutines?|context|contexte|upload|bande passante|bandwidth|proxy|docker|registry|cluster|namespace|vm|runner|runners|connectors?|connecteurs?|oauth|mcp|aws|vllm|gateway|passerelle|retry|retries|backoff|terms of use|release|releases`)
)

var (
	// The gate does not judge whether a claim is TRUE, nor parse its negation or
	// its hedges (that never converges: "Not only did Sonnet hit its limit"); it
	// stops a cap claim that no live evidence backs. A false refusal costs one
	// `aiquota status`.
	// refs: a link target, a file name or an identifier names a thing; the words
	// inside it are not prose ("sonnet-weekly-limit-2026-11-28.md"). Code spans
	// are already dropped by textprose.Prose.
	linkTarget = regexp.MustCompile(`\]\([^)\s]*\)`)
	fileName   = regexp.MustCompile(`[\w./~-]+\.(?:md|go|json|jsonl|txt|ya?ml|toml|sh|js|ts|py|html|csv|log)\b`)
	camelCase  = regexp.MustCompile(`\b[a-z]+(?:[A-Z][A-Za-z]*)+\b`)
)

// stripRefs blanks the link targets, file names, code spans and identifiers of a
// text.
func stripRefs(text string) string {
	for _, re := range []*regexp.Regexp{linkTarget, fileName, camelCase} {
		text = re.ReplaceAllString(text, " ")
	}
	return text
}

// Claim is a sentence that states a Claude usage limit.
type Claim struct {
	Sentence string
	Pattern  string
}

// Claims returns the sentences of text, outside code and quotations, that
// state a Claude usage limit as a fact.
func Claims(text string) []Claim {
	var out []Claim
	for _, s := range textprose.SentencesStrict(textprose.Prose(unquoteAsserted(stripRefs(text)))) {
		// Purely lexical, per SENTENCE: conditions, questions, negations and
		// clause structure are NOT parsed (it never converges).
		// A model word and a cap word in one sentence: a claim, whatever else
		// the sentence names ("Sonnet hit its weekly limit during the GitHub
		// merge").
		if modelTok.MatchString(s) && capTok.MatchString(s) {
			out = append(out, Claim{s, "model+cap"})
			continue
		}
		// No model named: only the spellings that are Claude's own, and
		// another subject's limit ("Renovate's weekly limit of 10 PRs", "the
		// GitHub Actions weekly quota") is not one.
		if other.MatchString(s) || numericCap.MatchString(s) {
			continue
		}
		if p := match(strong, s); p != "" {
			out = append(out, Claim{s, p})
			continue
		}
		if !claudeCtx.MatchString(s) || !weakNoun.MatchString(s) {
			continue
		}
		if p := match(weak, s); p != "" {
			out = append(out, Claim{s, p})
		}
	}
	return out
}

var (
	// assertedQuote: a quotation that is the PREDICATE of the sentence, as in
	// `Opus is "at its weekly limit"`. Scare quotes assert; a quotation after a
	// colon or a verb of saying (the usual way to quote a message) does not.
	assertedQuote = regexp.MustCompile(`(?i)\b(is|are|was|were|est|sont|reste|remains|now)\s+["“«]\s*((?:at|à|over|out\s+of|hit|reached|capped|exhausted|atteint|épuisé)\b[^"”»\n]{0,80}?)\s*["”»]`)
)

// unquoteAsserted removes the quotation marks around a quotation that is a
// sentence's predicate, so that what it says is judged as prose.
func unquoteAsserted(text string) string {
	return assertedQuote.ReplaceAllString(text, "$1 $2")
}

func match(res []*regexp.Regexp, s string) string {
	for _, re := range res {
		if re.MatchString(s) {
			return re.String()
		}
	}
	return ""
}

var (
	// hard: the words an Anthropic usage-limit error is written in.
	hard = regexp.MustCompile(`(?i)hit\s+your\s+[^.\n]{0,40}limit|usage_limit_reached|rate_limit_error|(?:weekly|5-hour|five-hour|usage)\s+limit`)
	// soft: spelled the same for GitHub.
	// A bare "429" is a PR number ("Merged fleettools#429") as often as a
	// status, so it counts only spelled as one.
	soft = regexp.MustCompile(`(?i)\b(?:http|status|error|code)[:\s]+429\b|\b429\s+(?:too many|error|response)|too many requests|rate[- ]limit`)
	// github: what makes a soft marker GitHub's.
	github = regexp.MustCompile(`(?i)api rate limit exceeded|secondary rate limit|github|api\.github\.com|\bgh:|\bgh api\b|x-ratelimit`)
)

// Evidence reports whether text, a tool result or a task notification, carries
// a usage-limit error of the model provider. A GitHub rate limit is another
// subject and is not one.
func Evidence(text string) bool {
	if hard.MatchString(text) {
		return true
	}
	return soft.MatchString(text) && !github.MatchString(text)
}
