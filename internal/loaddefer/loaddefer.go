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
//   - a DEFER cue (deferred, skipped, postponed, "not measured", "no timing"...),
//     not itself negated ("was not deferred", "none were skipped");
//   - a LOAD cue IN THE SAME SENTENCE: a reading of 8 or more ("load 248",
//     "load: 40"), a word form ("host load", "overloaded", "because of load") or a
//     target ("until load 2"). A reading below 8 ("load 1.9") is a quiet machine,
//     not a reason.
//
// A sentence that reports the load at which a measurement WAS made ("30
// interleaved rounds under load 248") has no defer cue and passes.
//
// # What excuses
//
// An excuse is local to what it excuses:
//
//   - the sentence replaces or removes the deferral it names ("replaces the
//     timings deferred"), or says it is done ("pending ... is now done");
//   - the PARAGRAPH (blank line, list item, heading or table row bounds it) holds
//     positive evidence from the offload route, in one of two forms:
//     a RESULT, a number with a unit (12 ns/op, 1.4x, 20%) in a sentence that
//     also names fractal or offload; or a FAILURE of the route read from its own
//     words ("`offload bench` exited 72", "fractal was unreachable").
//     Naming the route never answers by itself ("benchmarks on fractal to
//     follow", "tests ran on fractal"). Neither does an evidence clause that is
//     wished, planned, negated or itself deferred ("need fractal", "exit 72 is what
//     I expect", "12 ns/op still pending"). Any one current figure is enough: an
//     older version's figure beside it ("against 17 ns/op for the previous
//     release") does not cancel it. How old the result is, is not read.
//
// Fenced code, inline code, quotes and HTML comments are blanked in the sentence
// (the paritytext reader); the route is read in the raw lines of the paragraph,
// where authors write `offload bench` in a code span. A deferral quoted in a code
// span is therefore not read: the gate is against accidents, not adversaries.
//
// The scan is linear: each paragraph is judged once, however many sentences it
// holds.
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
	// Arch is set when the sentence is about arm64 or macOS code, for which the
	// amd64 fractal is no route.
	Arch bool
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

	// neutral blanks phrases that look like the cues and are not: a load
	// balancer, a deferred load of pages, "is not measured by this unit test".
	neutral = regexp.MustCompile(`(?i)\bload[\s-](balanc\w*|factor|path|order|handler|bearing)\b|\bdeferred\s+load\w*|\b(is|are)\s+not\s+(measured|timed|benchmarked)\s+by\b|` +
		// A tool described, not a run deferred: "skips rounds when the load is above 8".
		`\b(when|if|whenever)\s+(the\s+)?(\w+\s+)?load\s+(is|exceeds|goes|rises|gets)\s+(above|over|higher|too)\b`)

	// archFact: the fact the refusal asks for, that no offload host runs macOS code.
	// arm64 is not excused: the ubuntu-24.04-arm runner is a route for it.
	archFact = regexp.MustCompile(`(?i)\bno\s+(offload|fractal)\b[^.;]{0,40}\b(macos|darwin|apple)|` +
		`\b(offload|fractal)\b[^.;]{0,30}\b(cannot|can't|does\s+not|doesn't|do\s+not|don't)\s+(run|measure|build)\b[^.;]{0,20}\b(macos|darwin)`)
	// unitNoun: "load 100 connections" is a parameter of a test, not a load average.
	unitNoun = regexp.MustCompile(`(?i)^\s*(connections?|conns?|clients?|requests?|users?|threads?|workers?|goroutines?|sessions?|streams?|tasks?|jobs?|peers?)\b`)

	// deferPositive: a deferral said with a word that a negation can cancel.
	deferPositive = regexp.MustCompile(`(?i)\b(defer\w*|postpon\w+|omitt\w+|omit|tbd|left\s+out|to\s+be\s+determined|skipp?(ed|ing|s)?|withh[eo]ld\w*|withheld|pending|awaiting|` +
		`(will|to)\s+(be\s+)?(measur|run|benchmark|tim)\w*\s+(later|once|when|after)|` +
		`(left|leave|leaves)\s+for\s+(later|a\s+quiet)|waiting\s+for\s+(a\s+)?(quiet|idle|free|lower))\b`)
	// deferInherent: a deferral that is itself a negation ("not measured").
	deferInherent = regexp.MustCompile(`(?i)\b(unmeasured|not\s+yet\s+(\w+\s+){0,2}(measur|benchmark|tim(ed|ing)|run|taken)\w*|` +
		// Participles only: "never measure at a load above 8" is the rule being
		// stated, "was not measured" is a deferral.
		`(not|never)\s+(\w+\s+){0,2}(measured|benchmarked|timed|run|taken|made|done|collected|recorded|available|attempted|quoted|claimed|published)|` +
		`no\s+(\w+\s+){0,2}(measurements?|timings?|benchmarks?|numbers|figures)|` +
		`(could|can|did|do|does|was|were|will|would|is|are|have|has)n'?t\s+(\w+\s+){0,3}(measur|benchmark|time|run|taken|made)\w*|` +
		`(could|can|did|do|does|was|were|will|would)\s+not\s+(\w+\s+){0,3}(measur|benchmark|time|run|taken|made)\w*|` +
		`unable\s+to\s+(\w+\s+){0,2}(measure|benchmark|time))\b`)
	// negated: the last words before a deferral word negate it.
	// It reaches over at most two words and never over punctuation: "not measured,
	// deferred" is a deferral, "none were skipped" is not.
	negated = regexp.MustCompile(`(?i)(\b(no|not|never|nor|neither|without)\b|n't)(\s+\w+){0,2}\s*$|\bnone(\s+\w+){0,4}\s*$`)
	// joined: a conjunction between the negation and the word ends the negation:
	// "not measured and deferred" says the deferral.
	joined = regexp.MustCompile(`(?i)\b(and|so|but|yet|then|or|it|instead)\b`)

	// Load: a low reading is a quiet machine, blanked before the cues are read.
	lowReading = regexp.MustCompile(`(?i)\bload(1|5|15)?(\s+(average|avg))?(\s+|\s*[:=~<])\s*((of|at|=|:|~|below|under|<)\s*)?[0-7](\.\d+)?\b`)
	numLoad    = regexp.MustCompile(`(?i)\bload(?:1|5|15)?(?:\s+(?:average|avg))?\s*:?\s*((?:(?:was|is|of|at|stayed|stays|remained|remains|reached|hit|above|over|exceed\w*|high|too|around|about|near|below|under|=|>=|>|≥|<|~)\s*)*)(\d+(?:\.\d+)?)`)
	lowQual    = regexp.MustCompile(`(?i)below|under|<`)
	loadWord   = regexp.MustCompile(`(?i)\b(load\s+(was|is|stayed|stays|remained|remains)\s+(above|over|high|too|never|still)|` +
		`load\s+(limit|gate|threshold|above|over|too\s+high|is\s+high|was\s+high)|` +
		`(under|high|heavy|machine|host|mac|system|cpu)\s+load|` +
		`(busy|loaded|noisy|overloaded)\s+(host|machine|mac|laptop)|` +
		`(host|machine|mac|laptop)\s+(was|is|being|stayed|stays|remained)\s+(too\s+)?(busy|loaded|noisy|overloaded)|` +
		`1-?min(ute)?\s+load|overload\w*|` +
		`because\s+of\s+(the\s+)?(\w+\s+)?load|due\s+to\s+(the\s+)?(\w+\s+)?load)\b|\(limit\s+\d+\)|load\s*>\s*\d`)
	// loadTarget: a load the author waits for ("until load 2", "once load is below 3").
	loadTarget = regexp.MustCompile(`(?i)\b(until|wait\w*\s+for|once|when)\b[^.;,]{0,30}\bload\s*:?\s*((is|of|at|to|below|under|<|=|drops?|falls?|goes|go|gets?|comes?)\s*)*\d|` +
		`\b(at|under)\s+(a\s+)?(1-?min(ute)?\s+)?load\s*(average\s+)?(of\s+)?(below|under|<)\s*\d`)

	// fixing: the sentence replaces or removes the deferral it names. It binds the
	// verb to the deferral: "the new kernel replaces the scalar loop" does not.
	// The deferral word is the object, within a few words of the verb.
	fixing = regexp.MustCompile(`(?i)\b(replac\w+|supersed\w+|remov\w+)\b([^;,()]{0,90}?)\b(deferred|deferral|deferrals|pending|skipped|not\s+measured|unmeasured)\b`)
	// copula: "the timing is deferred" says the deferral, it does not remove it.
	copula = regexp.MustCompile(`(?i)\b(is|are|was|were|being)\s+(now\s+)?$`)
	// done: the deferral is over, in the same sentence.
	done = regexp.MustCompile(`(?i)\b(deferred|pending|skipped|postponed|awaiting)\s+(\w+\s+){0,5}(is|are|was|were)\s+(now\s+)?(done|measured|taken|available|run|timed|benchmarked|complete\w*)\b`)

	route = regexp.MustCompile(`(?i)\b(offload(-ccdps\S*)?|fractal|ubuntu-24\.04-arm)\b`)
	// routeAnswer: the route is the SUBJECT of an answer, or the agent of a refusal.
	routeAnswer = regexp.MustCompile(`(?i)\b(offload(-ccdps\S*)?|fractal)\b\)?(,?\s+which)?(\s+(bench|test|status))?\s+(was\s+|were\s+|is\s+|had\s+been\s+)?` +
		`(unreachable|unavailable|refused|declined|busy|held|down|timed\s+out|exit(ed|s)?\s+(code\s+|status\s+)?\d+)\b|` +
		`\b(refused|declined|held|answered)\s+by\s+(the\s+)?(offload|fractal)\b`)
	// answerHedge: a plan or a condition before the route voids an answer.
	answerHedge = regexp.MustCompile(`(?i)\b(if|unless|whether|should|would|could|might|will|when|once|until)\b[^.;]*$`)
	// routeNegated: the route is named as not used, or as a plan, in the segment.
	routeNegated = regexp.MustCompile(`(?i)\b(not|never|without)\s+(on\s+|via\s+|using\s+|with\s+|through\s+)?(the\s+)?(offload|fractal)\b|` +
		`\b(will|shall|until|once|later)\b[^.;,]{0,30}\b(offload|fractal)\b|` +
		`\b(offload|fractal)\b[^.;,]{0,40}\b((did\s+)?not|never|didn't)\s+(tried|try|used?|ask(ed)?|run|reach\w*|consult\w*)\b|` +
		`\b(offload|fractal)\b[^.;,]{0,40}\b(tried|used|asked|refused|answered)\s+nothing\b|` +
		`\bnothing\b[^.;,]{0,20}\b(on|via|with|from)\s+(the\s+)?(offload|fractal)\b|` +
		`\b(offload|fractal)\b[^.;,]{0,40}\b(later|once|until|will)\b`)
	// figure: a number with a unit, the evidence that something was measured.
	figure = regexp.MustCompile(`(?i)\d(\.\d+)?\s*(%|×|x\b|((ns|[µμu]s|ms|s|secs?|seconds?|min|fps|ops)(/(op|s))?|[kmgt]?i?b(/(op|s))?|allocs/op)\b)`)
	// voided: a deferral word anywhere in the sentence voids a result in it.
	voided = regexp.MustCompile(`(?i)\b(defer\w*|pending|skipp\w*|missing|todo|tbd|follow\w*|to\s+come|postpon\w+|omit\w*)\b`)
	// answerBench: a failure of the route read from its own words, no figure needed.
	answerBench = regexp.MustCompile(`(?i)\boffload\s+(bench|status)\b[^.;]{0,60}?\b(ran|gave|returned|printed|refused|reported|exit\w*|busy|unavailable|held|answered)\b`)
	answerExit  = regexp.MustCompile(`(?i)\b(offload|fractal)\b[^,.;]{0,25}\bexit(ed|s)?\s+(code\s+|status\s+)?\W?\s*(7\d|80)\b|` +
		`\bexit(ed|s)?\s+(code\s+|status\s+)?\W?\s*(7\d|80)\b[^,.;]{0,25}\b(offload|fractal)\b`)
	// hedge: a segment that wishes, plans or conditions does not report.
	// A deferral word voids it too: an answer that is itself deferred answers nothing.
	hedge = regexp.MustCompile(`(?i)\b(not|never|without|nothing|none|expect\w*|would|could|should|might|if|unless|need\w*|require\w*|want\w*|wait\w*|will|until|once|later|plan\w*|` +
		`defer\w*|pending|skipp\w*|missing|todo|tbd|follow\w*|come|coming|postpon\w+|omit\w*|still)\b`)
	// segments: a paragraph is read sentence by sentence.
	segments = regexp.MustCompile(`[.;!?](\s|$)|\n`)

	arch = regexp.MustCompile(`(?i)\b(arm64|aarch64|apple\s+silicon|macos|darwin|m[1-4])\b`)

	listItem = regexp.MustCompile(`^\s*([-*+]|\d+[.)])\s`)
	heading  = regexp.MustCompile(`^\s{0,3}#{1,6}\s`)
)

// steps counts the units of work of the last Scan (sentences judged, segments
// read), so that a test can assert linear growth without a clock.
var steps int

// loadedIn reads whether a load cue is in c.
func loadedIn(c string) bool {
	if loadTarget.MatchString(c) {
		return true
	}
	s := lowReading.ReplaceAllString(c, " ")
	if loadWord.MatchString(s) {
		return true
	}
	for _, m := range numLoad.FindAllStringSubmatchIndex(s, -1) {
		if !lowQual.MatchString(s[m[2]:m[3]]) && !unitNoun.MatchString(s[m[1]:]) {
			return true
		}
	}
	return false
}

// deferredIn reads whether c defers, with a negation cancelling the word it
// stands before.
func deferredIn(c string) bool {
	pos := deferPositive.FindAllStringIndex(c, -1)
	for _, p := range pos {
		lo := p[0] - 40
		if lo < 0 {
			lo = 0
		}
		if m := negated.FindString(c[lo:p[0]]); m == "" || joined.MatchString(m) {
			return true
		}
	}
	if len(pos) > 0 {
		// Every deferral word was negated ("none were skipped"): "no measurement
		// was deferred" must not count its own "no measurement".
		return false
	}
	return deferInherent.MatchString(c)
}

// judged reads whether one sentence defers a measurement because of load,
// before any excuse from the paragraph.
func judged(sentence string) bool {
	c := neutral.ReplaceAllString(sentence, " ")
	if !measure.MatchString(c) || !deferredIn(c) || !loadedIn(c) {
		return false
	}
	for _, m := range fixing.FindAllStringSubmatch(c, -1) {
		if !copula.MatchString(m[2]) {
			return false
		}
	}
	return !done.MatchString(c) && !archFact.MatchString(c)
}

// answered reads whether a block of raw lines holds a real answer from the
// offload route about a measurement.
func answered(block string) bool {
	for _, seg := range segments.Split(block, -1) {
		steps++
		if !route.MatchString(seg) || routeNegated.MatchString(seg) {
			continue
		}
		for _, p := range routeAnswer.FindAllStringIndex(seg, -1) {
			lo := p[0] - 40
			if lo < 0 {
				lo = 0
			}
			if !answerHedge.MatchString(seg[lo:p[0]]) {
				return true
			}
		}
		for _, re := range answerForms {
			for _, p := range re.FindAllStringIndex(seg, -1) {
				if !hedged(seg, p[0], p[1]) {
					return true
				}
			}
		}
		if resultIn(seg) {
			return true
		}
	}
	return false
}

// answerForms are the shapes of a failure of the route that a hedge can void.
var answerForms = []*regexp.Regexp{answerBench, answerExit}

// resultIn reads whether seg holds a result: a figure with a unit and the route
// named, neither of them wished, planned or itself deferred. Naming the route
// alone never answers; a figure for an older version beside a current one does
// not cancel it.
func resultIn(seg string) bool {
	figs := figure.FindAllStringIndex(seg, -1)
	if len(figs) == 0 {
		return false
	}
	from := -1
	for _, p := range route.FindAllStringIndex(seg, -1) {
		if !hedged(seg, p[0], p[1]) {
			from = p[0]
			break
		}
	}
	if from < 0 {
		return false
	}
	// A deferral said before the evidence ("deferred, then measured on fractal")
	// is the one the evidence answers; one said from it on voids it.
	if figs[0][0] < from {
		from = figs[0][0]
	}
	if voided.MatchString(seg[from:]) {
		return false
	}
	for _, p := range figs {
		if !hedged(seg, p[0], p[1]) {
			return true
		}
	}
	return false
}

// hedged reads whether the match seg[from:to] is wished, planned or conditioned:
// a hedge word in its own clause (back to the last comma, colon, semicolon or
// parenthesis), inside it, or in the few words after it.
func hedged(seg string, from, to int) bool {
	lo := from - 60
	if lo < 0 {
		lo = 0
	}
	pre := seg[lo:from]
	if i := strings.LastIndexAny(pre, ",;:()|"); i >= 0 {
		pre = pre[i+1:]
	}
	hi := to + 40
	if hi > len(seg) {
		hi = len(seg)
	}
	post := seg[to:hi]
	if i := strings.IndexAny(post, ",;:()|"); i >= 0 {
		post = post[:i]
	}
	return hedge.MatchString(pre) || hedge.MatchString(seg[from:to]) || hedge.MatchString(post)
}

// blocks maps each raw line to its paragraph, with the paritytext boundaries.
type blocks struct {
	lines []string
	start []int // per line: first line of its paragraph
	end   []int // per line: one past the last line of its paragraph
	memo  map[int]bool
}

func newBlocks(lines []string) *blocks {
	b := &blocks{lines: lines, start: make([]int, len(lines)), end: make([]int, len(lines)), memo: map[int]bool{}}
	from := 0
	for i, l := range lines {
		t := strings.TrimSpace(l)
		if i > from && (t == "" || listItem.MatchString(l) || heading.MatchString(l) || strings.HasPrefix(t, "|")) {
			for j := from; j < i; j++ {
				b.end[j] = i
			}
			from = i
		}
		b.start[i] = from
	}
	for j := from; j < len(lines); j++ {
		b.end[j] = len(lines)
	}
	return b
}

// answeredAt reads the paragraph of the 1-based line, once.
func (b *blocks) answeredAt(line int) bool {
	i := line - 1
	if i < 0 || i >= len(b.lines) {
		return false
	}
	s := b.start[i]
	if v, ok := b.memo[s]; ok {
		return v
	}
	v := answered(strings.Join(b.lines[s:b.end[i]], " "))
	b.memo[s] = v
	return v
}

// Scan returns the sentences of text that defer a measurement because of load.
func Scan(text string) []Finding {
	if len(text) > MaxText {
		text = text[:MaxText]
	}
	steps = 0
	us := paritytext.Units(text)
	bl := newBlocks(strings.Split(text, "\n"))
	var out []Finding
	for _, u := range us {
		steps++
		if !judged(u.Text) || bl.answeredAt(u.Line) {
			continue
		}
		out = append(out, Finding{Sentence: u.Text, Line: u.Line, Arch: arch.MatchString(u.Text)})
	}
	return out
}

// Examples are the honest wordings the refusal recommends; a test feeds each
// of them back through the gate, so that the advice can never be refused.
var Examples = []string{"measured on fractal: 12 ns/op", "`offload bench` exited 72"}

// Refusal is what the author reads: the rule, the sentences, the way forward.
func Refusal(what string, found []Finding) error {
	var b strings.Builder
	fmt.Fprintf(&b, "the %s defers a measurement because of load, in %d place(s).\n", what, len(found))
	fmt.Fprintf(&b, "  Fleet rule: %s.\n", Rule)
	archSeen := false
	for i, f := range found {
		archSeen = archSeen || f.Arch
		if i < 5 {
			fmt.Fprintf(&b, "  %s\n", f)
		}
	}
	if len(found) > 5 {
		fmt.Fprintf(&b, "  … and %d more\n", len(found)-5)
	}
	b.WriteString("Do not wait for this Mac: run `offload status`, then `offload bench` (bare-metal fractal, one exclusive core, never the Mac) or run on an offload-ccdps VM, and report the numbers.\n")
	if archSeen {
		b.WriteString("For arm64 code fractal is no route (it is amd64): use the GitHub `ubuntu-24.04-arm` runner. No offload host runs macOS code: say so as a fact (what cannot be measured, and why), not as a wait for a quiet Mac.\n")
	}
	b.WriteString("To reword honestly, say in the same paragraph what you did and what it answered (for example, " + strings.Join(Examples, ", or ") + "); a deferral quoted in a code span is not read.")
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
