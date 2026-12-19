// Package loaddefer reads prose and decides whether it defers, skips or
// declines a MEASUREMENT (benchmark, timing, performance row) because this
// machine was loaded.
//
// The rule (user, 2026-12-17, 2026-12-18, 2026-12-19; memory
// quiet-benchmark-hosts-fractal-and-arm-ci): the load of the Mac is never a
// reason to defer a measurement. `offload status` says whether fractal (bare
// metal, one exclusive core per run) or an offload-ccdps VM is free, and
// `offload bench` runs there. It was written as "DEFERRED, host load was 248
// (limit 8)" in go-binfmt/fwimg#68 and "the wall time was NOT measured here:
// the machine's 1-minute load was above 8" in go-binfmt/elfpatch#28, while
// fractal sat idle.
//
// # What a finding is
//
// A sentence is a finding when it holds three cues, listed as separate
// expressions so that a finding can be disagreed with rule by rule:
//
//   - a MEASURE cue (measured, benchmark, timing, wall time, performance...);
//   - a DEFER cue (deferred, skipped, postponed, "not measured", "no timing"...);
//   - a LOAD cue (host load, "load 248", "load above 8", "under load"...) in the
//     sentence or in a neighbour of the same paragraph.
//
// A sentence that reports the load at which a measurement WAS made ("30
// interleaved rounds under load 248") has no defer cue and passes.
//
// # What is not read, and what excuses
//
// Fenced code, inline code, quotes and HTML comments are blanked (the
// paritytext reader). A paragraph that says the offload route was TRIED and gives
// its result (offload's exit 72 or 73, "measured on fractal") is not a finding:
// the author did what the rule asks.
package loaddefer

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/go-fleettools/fleettools/internal/paritytext"
)

// Rule names the fleet rule, quoted in every refusal.
const Rule = "the load of this machine is never a reason to defer a measurement (user, 2026-12-17/18/19)"

// MaxText bounds what Scan reads.
const MaxText = paritytext.MaxText

// Finding is a sentence that defers a measurement because of load.
type Finding struct {
	Sentence string
	Line     int
}

func (f Finding) String() string {
	s := strings.Join(strings.Fields(f.Sentence), " ")
	if r := []rune(s); len(r) > 240 {
		s = string(r[:240]) + "…"
	}
	return fmt.Sprintf("line %d: %s", f.Line, s)
}

var (
	measure = regexp.MustCompile(`(?i)\b(measur\w+|benchmark\w*|bench|timings?|timed|wall[\s-]?(clock\s+)?time|ns/op|performance|perf|throughput|speed-?ups?|latenc\w+|runtimes?)\b`)

	// deferred is a deferral, a skip or a "not measured".
	deferred = regexp.MustCompile(`(?i)\b(defer\w*|postpon\w+|skipp?(ed|ing|s)?|withh[eo]ld\w*|withheld|unmeasured|not\s+yet\s+(\w+\s+){0,2}(measur|benchmark|tim(ed|ing)|run|taken)\w*|` +
		// Participles only: "never measure at a load above 8" is the rule being
		// stated, "was not measured" is a deferral.
		`(not|never)\s+(\w+\s+){0,2}(measured|benchmarked|timed|run|taken|made|done|collected|recorded|available|attempted|quoted|claimed|published)|` +
		`no\s+(\w+\s+){0,2}(measurements?|timings?|benchmarks?|numbers|figures)|` +
		`(could|can|did|do|does|was|were|will|would|is|are|have|has)n'?t\s+(\w+\s+){0,3}(measur|benchmark|time|run|taken|made)\w*|` +
		`(could|can|did|do|does|was|were|will|would)\s+not\s+(\w+\s+){0,3}(measur|benchmark|time|run|taken|made)\w*|` +
		`unable\s+to\s+(\w+\s+){0,2}(measure|benchmark|time)|` +
		`(will|to)\s+(be\s+)?(measur|run|benchmark|tim)\w*\s+(later|once|when|after)|` +
		`(left|leave|leaves)\s+for\s+(later|a\s+quiet)|pending|awaiting|waiting\s+for\s+(a\s+)?(quiet|idle|free|lower))\b`)

	// loaded is the load of the machine as the reason.
	loaded = regexp.MustCompile(`(?i)\b(load(\s+(average|avg))?\s*(was|is|of|at|stayed|stays|remained|remains|=|>|>=|≥|<|above|over|exceed\w*|high|too)?\s*(\w+\s+){0,2}\d+` +
		`|load\s+(was|is|stayed|stays|remained|remains)\s+(above|over|high|too|never|still)` +
		`|load\s+(limit|gate|threshold|above|over|too\s+high|is\s+high|was\s+high)` +
		`|(under|high|heavy|machine|host|mac|system|cpu)\s+load` +
		`|(busy|loaded|noisy)\s+(host|machine|mac|laptop)` +
		`|(host|machine|mac|laptop)\s+(was|is|being|stayed|stays|remained)\s+(too\s+)?(busy|loaded|noisy)` +
		`|1-?min(ute)?\s+load)\b|\(limit\s+\d+\)|load\s*>\s*\d`)

	// fixing: the sentence replaces or removes the deferral it mentions.
	fixing = regexp.MustCompile(`(?i)\b(replac\w+|remov\w+|supersed\w+|instead\s+of)\b`)

	// routeTried says the offload route was used or tried, with a result.
	route = regexp.MustCompile(`(?i)\b(offload(-ccdps\S*)?|fractal)\b`)
	// quiet: a measurement made AT a load under the limit of 8 ("at load 1.9").
	// "until load 2" or "wait for load 3" are targets, not readings, and no
	// "at" precedes them.
	// A route named just before the reading ("fractal, load 1.9") is a row header
	// of a measurement made there.
	quiet = regexp.MustCompile(`(?i)\bat\s+(a\s+)?(1-?min(ute)?\s+)?load\s*(of\s+|=\s*)?[0-7](\.\d+)?\b|` +
		`\b(offload|fractal)\b[\s,]*load\s*(of\s+|=\s*)?[0-7](\.\d+)?\b`)
	// routeAnswer: the route is the SUBJECT of an answer, or the agent of a refusal.
	routeAnswer = regexp.MustCompile(`(?i)\b(offload(-ccdps\S*)?|fractal)\b\)?(,?\s+which)?(\s+(bench|test|status))?\s+(was\s+|were\s+|is\s+|had\s+been\s+)?` +
		`(unreachable|unavailable|refused|declined|busy|held|down|timed\s+out|exit(ed|s)?\s+(code\s+|status\s+)?\d+)\b|` +
		`\b(refused|declined|held|answered)\s+by\s+(the\s+)?(offload|fractal)\b`)
	// routeNegated: the route is named as not used, or as a plan.
	routeNegated = regexp.MustCompile(`(?i)\b(not|never|without)\s+(on\s+|via\s+|using\s+|with\s+|through\s+)?(the\s+)?(offload|fractal)\b|` +
		`\b(will|shall|until|once|later)\b[^.;,]{0,30}\b(offload|fractal)\b|` +
		`\b(offload|fractal)\b[^.;,]{0,40}\b((did\s+)?not|never|didn't)\s+(tried|try|used?|ask(ed)?|run|reach\w*|consult\w*)\b|` +
		`\b(offload|fractal)\b[^.;,]{0,40}\b(later|once|until|will)\b`)
	// resultSentence: a result from the route, read inside ONE clause.
	resultSentence = regexp.MustCompile(`(?i)\bexit(ed|s)?\s+(code\s+|status\s+)?\W?\s*(7\d|80)\b|` +
		`\b(ran|(were|was|been)\s+run|measured|benchmarked|timed|built|tested|fuzzed)\b[^.,;]{0,40}\b(on|via|with|through)\s+(the\s+)?(offload|fractal)|` +
		`\bns/op\b`)
	result = regexp.MustCompile(`(?i)\bexit(ed|s)?\s+(code\s+|status\s+)?\W?\s*(7\d|80)\b|` +
		`\b(ran|run|measured|benchmarked|timed|built|tested|fuzzed)\b[^.]{0,40}\b(on|via|with|through)\s+(the\s+)?(offload|fractal)|` +
		`\boffload\s+(bench|test|status)\b[^.]{0,60}?\b(ran|gave|returned|printed|refused|reported|exit\w*|busy|unavailable|held|green|passed)\b|` +
		`\bns/op\b`)
)

// Scan returns the sentences of text that defer a measurement because of load.
func Scan(text string) []Finding {
	if len(text) > MaxText {
		text = text[:MaxText]
	}
	us := paritytext.Units(text)
	// The route is read in the RAW lines around the sentence, not in the stripped
	// prose: authors write `offload bench` in a code span, which the reader blanks.
	lines := strings.Split(text, "\n")
	var out []Finding
	for _, u := range us {
		if !measure.MatchString(u.Text) || !deferred.MatchString(u.Text) {
			continue
		}
		// The load must be in the SAME sentence: a neighbour's load does not make
		// "Not measured: Intel" a load deferral (measured on the corpus below).
		if !loaded.MatchString(u.Text) {
			continue
		}
		// A sentence that names the route is the author using it or reporting what
		// it answered ("fractal was unreachable"); one that replaces or removes a
		// deferral is the fix, not the excuse.
		// Naming the route is not enough ("fractal not tried"): the sentence must
		// carry an answer from it.
		// A reading below the limit says the machine was quiet: a measurement made
		// at that load is reported, not deferred.
		if quiet.MatchString(u.Text) {
			continue
		}
		if fixing.MatchString(u.Text) {
			continue
		}
		if route.MatchString(u.Text) && !routeNegated.MatchString(u.Text) &&
			(resultSentence.MatchString(u.Text) || routeAnswer.MatchString(u.Text)) {
			continue
		}
		// A sentence that names the route is judged alone (above): a neighbour's
		// result does not answer for "will run on offload".
		if near := rawNear(lines, u.Line); !route.MatchString(u.Text) && route.MatchString(near) && result.MatchString(near) {
			continue
		}
		out = append(out, Finding{Sentence: u.Text, Line: u.Line})
	}
	return out
}

// routeReach is how many raw lines on each side of a sentence are read for the
// offload route: far enough for the paragraph, too near for a "green" in a Tests
// section to excuse a deferral written elsewhere.
const routeReach = 3

// rawNear returns the raw lines within routeReach of the 1-based line.
func rawNear(lines []string, line int) string {
	lo, hi := line-1-routeReach, line+routeReach
	if lo < 0 {
		lo = 0
	}
	if hi > len(lines) {
		hi = len(lines)
	}
	return strings.Join(lines[lo:hi], "\n")
}

// Refusal is what the author reads: the rule, the sentences, the way forward.
func Refusal(what string, found []Finding) error {
	var b strings.Builder
	fmt.Fprintf(&b, "the %s defers a measurement because of load, in %d place(s).\n", what, len(found))
	fmt.Fprintf(&b, "  Fleet rule: %s.\n", Rule)
	for i, f := range found {
		if i == 5 {
			fmt.Fprintf(&b, "  … and %d more\n", len(found)-i)
			break
		}
		fmt.Fprintf(&b, "  %s\n", f)
	}
	b.WriteString("Do not wait for this Mac: run `offload status`, then `offload bench` (bare-metal fractal, one exclusive core, never the Mac) or run on an offload-ccdps VM, and report the numbers. If the offload route was tried, say what it answered (for example `offload bench` exit 72 or 73) in the same paragraph.")
	return fmt.Errorf("%s", b.String())
}

// Gate returns text or the refusal. Text over MaxText is not judged here (the
// bit-parity gate that runs first refuses it): an unread text is allowed.
func Gate(text string) (string, error) {
	if len(text) > MaxText {
		return text, nil
	}
	if found := Scan(text); len(found) > 0 {
		return "", Refusal("text", found)
	}
	return text, nil
}

// GateTitle refuses a title that defers a measurement because of load.
func GateTitle(t string) error {
	if found := Scan(strings.ReplaceAll(t, "`", " ")); len(found) > 0 {
		return Refusal("title", found)
	}
	return nil
}
