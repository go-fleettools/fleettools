// Package quotapat holds the words of a Claude usage limit, in English and
// French, shared by the gates that refuse an unprobed claim of one: modelgate
// (a model-waiver that cites a limit) and quotaclaim (a reply that does).
package quotapat

import (
	"regexp"
	"strings"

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

// usageNoun spells a usage limit: a qualified limit, a quota, credits, an
// unavailability. A bare "limit" is not one.
const usageNoun = `(?:weekly|hebdo\w*|5-hour|five-hour|session|usage|rate)[- ]+(?:limit\w*|quota\w*|limite\w*)|(?:limit\w*|limite\w*)\s+(?:(?:of|des?)\s+)?(?:5|five|cinq)[- ]?(?:hours?|heures?|h)|quota\w*|credits?|crédits?|unavailable|indisponible\w*|plafon\w*`

var (
	// strong: only a Claude usage limit is spelled like this.
	strong = []*regexp.Regexp{
		word(`(?:5|five|cinq)[- ]?(?:hours?|heures?|h)\s+(?:usage\s+)?(?:limit|limite|quota)\w*`),
		word(`(?:weekly|hebdomadaire)\s+(?:usage\s+)?(?:limit|limite|quota|cap)\w*`),
		word(`(?:limit|limite|quota)\w*\s+(?:hebdo\w*|hebdomadaire\w*|weekly)`),
		word(`hit\s+your\s+[^.\n]{0,40}limit`),
		word(`usage[- ]limit\w*|limite\s+d['’]usage|quota\s+d['’]usage`),
		word(`plafon\w*\s+(?:hebdo\w*|weekly)`),
		word(`out\s+of\s+(?:claude\s+)?(?:credits?|usage|quota)\w*`),
		word(`claude\s+(?:usage|credits?|quota)\s+(?:is\s+|are\s+|est\s+)?(?:exhausted|used\s+up|depleted|épuisé\w*)`),
	}
	// strongModel: a model's name beside a limit word. "Opus: its context limit
	// is larger" and "the Haiku checker hit GitHub's rate limit" name a model and
	// a limit and are about something else, so these skip `other`.
	// The limit must be a USAGE one: "the 350-word limit" or "Haiku's output
	// limit is 8k" name a model and a limit and are about something else.
	strongModel = []*regexp.Regexp{
		word(`(?:sonnet|opus|haiku|fable)\b[^.\n]{0,50}\b(?:` + usageNoun + `)`),
		word(`(?:` + usageNoun + `)\b[^.\n]{0,30}\b(?:sonnet|opus|haiku|fable)`),
	}
	// weak: spelled the same for GitHub, a disk or a RAM; a claim only when the
	// sentence names none of those.
	weak = []*regexp.Regexp{
		word(`rate[- ]limit\w*`),
		// an HTTP status, not a PR number (#429) or a rate (429 Ko/s)
		word(`(?:error|erreur|http|status|code|got|returned|hit|a|the|un|une|le|la)\s+429|429\s+(?:error|erreur|response|from|too|status)|\(429\b`),
		word(`resets?\s+(?:at|on|in|le|à|\d)\w*|se\s+réinitialise\w*|réinitialisation`),
		word(`(?:indisponible|unavailable)\s+(?:jusqu\w*|until|till)`),
		word(`plafon\w*[^.\n]{0,60}(?:quota|limite|limit)\w*`),
		word(`(?:à cause|because|due to|en raison)\s+(?:of\s+|de\s+)?(?:du|the|a|le|la|ce|this|that)?\s*(?:quota|rate[- ]limit|limite)\w*`),
	}
	// claudeCtx: what a weak pattern needs beside it to be about Claude. On
	// this fleet "the quota" and "resets at" are GitHub's budget nine times in
	// ten (measured over 67 transcripts), so a bare one is not a claim.
	// weakNoun: a weak pattern ("resets at") is a claim only beside a usage noun.
	weakNoun = word(`usage|weekly|hebdo\w*|5-hour|five-hour|quota\w*|credits?|crédits?|limit\w*|limite\w*|plafon\w*|plafond|429|unavailable|indisponible\w*`)
	// numericCap: "a weekly limit of 10 PRs" is someone's budget, not Claude's.
	numericCap = regexp.MustCompile(`(?i)\b(?:limit|quota|cap|limite|plafond)\w*\s+(?:of|de)\s+\d`)
	claudeCtx  = word(`agents?|sub-?agents?|sonnet|opus|haiku|fable|claude|anthropic|session|weekly|hebdo\w*|5-hour|5 ?h|7-day|7 jours|plan|compte|account|team|modèle|model`)
	// other: the sentence is about something else that has a quota or a limit.
	other = word(`github|gh|rest|graphql|api\.github\.com|secondary|renovate|prwait|ghmerge|ghrelease|ghrun|ghscopes|disk|disque|ram|mémoire|memory|cpu|storage|stockage|inode|fd|ulimit|goroutines?|context|contexte|upload|bande passante|bandwidth|proxy|docker|registry|cluster|namespace|vm|runner|runners|connectors?|connecteurs?|oauth|mcp|aws|vllm|gateway|passerelle|retry|retries|backoff|terms of use`)
	// excuse: a sentence that is not a claim about now.
	excuse = word(`si|if|whether|unless|would|could|might|maybe|perhaps|peut-être|probablement|probably|devrait|pourrait|serait|supposons|suppose|hypoth\w+|non vérifié\w*|pas vérifié\w*|pas (?:encore )?(?:testé|sondé)\w*|not (?:yet )?(?:verified|checked|probed|tested)|unverified|untested|mon erreur|my mistake|i was wrong|j['’]avais|i had|sans (?:la |le )?(?:mesurer|revérifier|vérifier|tester)|without (?:re)?(?:measuring|checking|probing|testing)|refus\w*|quotaclaim|modelgate|statecheck|replystamp|gates?|hooks?|regex\w*|waivers?|wording|phrasing|renam\w+|tests? (?:cover|assert|check)\w*|covers`)
)

var (
	// negation: the clause says the limit is NOT hit ("No weekly limit was hit",
	// "Sonnet is not at its weekly limit", "Aucun agent n'a atteint la limite").
	negation = regexp.MustCompile(`(?i)(?:^|[^\p{L}\p{N}])(?:no|not|never|none|nobody|neither|nor|without|aucun\w*|jamais|pas|ni)(?:$|[^\p{L}\p{N}])|\w+n['’]t\b|\bn['’](?:a|est|ont|avait)\b`)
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
	for _, s := range textprose.Sentences(textprose.Prose(unquoteAsserted(stripRefs(text)))) {
		for _, c := range clauses(s) {
			// A question, a hedge, a condition or a remark about the gates
			// drops the CLAUSE that carries it, and only that one: "Opus is at
			// its weekly limit, should I switch?" asserts the limit and asks
			// the rest; "Even if X, Sonnet is at its weekly limit" asserts it.
			if conditional.MatchString(c) || isQuestion(c) || excuse.MatchString(c) || negation.MatchString(c) {
				continue
			}
			// Another subject's limit goes first: "Renovate's weekly limit of
			// 10 PRs" and "the GitHub Actions weekly quota" match a strong
			// pattern and are not Claude's.
			if other.MatchString(c) || numericCap.MatchString(c) {
				continue
			}
			if p := match(strong, c); p != "" {
				out = append(out, Claim{c, p})
				continue
			}
			if p := match(strongModel, c); p != "" {
				out = append(out, Claim{c, p})
				continue
			}
			if !claudeCtx.MatchString(c) || !weakNoun.MatchString(c) {
				continue
			}
			if p := match(weak, c); p != "" {
				out = append(out, Claim{c, p})
			}
		}
	}
	return out
}

var (
	// A clause ends at a comma, a dash, a semicolon, a colon, a bracket or a
	// coordinating word, so that an excuse word governs only its own clause.
	clauseSplit  = regexp.MustCompile(`(?i)\s*(?:[,;:()]|\s[—–-]\s|\s(?:and|but|so|then|while|whereas|et|mais|donc|puis)\s)\s*`)
	conditional  = word(`si|if|whether|unless|supposons|suppose|assuming`)
	questionLead = regexp.MustCompile(`(?i)^(?:is|are|was|were|does|do|did|has|have|had|can|could|should|would|will|shall|may|what|which|who|why|how|est-ce|quel\w*|pourquoi|comment|combien|doit|dois|dois-je|faut-il)\b`)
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

// clauses cuts a sentence at commas and dashes; a question mark stays on the
// last clause only.
func clauses(s string) []string {
	var out []string
	for _, c := range clauseSplit.Split(s, -1) {
		if c = strings.TrimSpace(c); c != "" {
			out = append(out, c)
		}
	}
	return out
}

func isQuestion(c string) bool {
	return strings.HasSuffix(c, "?") || questionLead.MatchString(c)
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
