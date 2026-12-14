package main

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// A finding is one refusal: a claim in an added comment line that nothing
// holds, or a holder that names a test the head tree does not contain.
type finding struct {
	file string
	line int
	rule string // absolute, scoped-absolute, count-units, held-by-missing
	word string // what matched
	text string // the comment line
}

func (f finding) String() string {
	return fmt.Sprintf("%s:%d: %s: %q in %q", f.file, f.line, f.rule, f.word, f.text)
}

// The claim vocabulary. The strong set is a claim wherever it appears. The weak
// set (the quantifiers) is a claim only beside a word that says something is
// enforced, because those words fill prose that promises nothing. Never and
// cannot are not in the vocabulary: they describe inputs ("cannot read") far
// more often than they promise, and a sweep of 200 commits flagged 161 while
// they were strong and 132 while they were scoped. The cost of that choice is
// a missed claim in a comment such as "the owner writes here, nobody else".
//
// The same sweep, with every hit read by hand, took out the rest of what was
// prose and not promise. "nobody can", "nothing can", "no one can" and "no way
// to" were in 28 of 111 hits and all 28 described a problem ("a gate nobody can
// keep green", "there was no way to say"), so they are out. The word for
// impossibility counts wherever it stands ("makes it impossible to"). The word
// for every time is skipped when a neighbour makes it history or a hedge (a
// preceding has, had, was, almost, nearly or not, or a following has or have;
// "the guard that always refuses" is a promise, so "that" is no hedge). A
// quoted or backticked span that closes on its own line is a mention and not a
// claim, and so is the past tense of the construction phrase. Comments in a test file (isTestFile) are not judged for claims, since the file
// is the test that holds them; a count of packages is still judged there.
var (
	strongRe = regexp.MustCompile(`(?i)\b(?:impossible|no escape|guarantee[sd]?|by construction|without exception|fail(?:s|ed)? the build|break(?:s)? the build|no way around)\b`)
	alwaysRe = regexp.MustCompile(`(?i)\b(?:(\w+)\s+)?(always)\b(?:\s+(\w+))?`)
	notClaim = regexp.MustCompile(`(?i)^(?:almost|nearly|not|has|have|had|was|were)$`)
	// What a comment mentions without asserting: a quoted or backticked span,
	// and the past tense of the construction phrase. See maskMentions.
	historyRe = regexp.MustCompile(`(?i)\b(?:was|were)\s+\w+\s+by construction`)
	haveRe    = regexp.MustCompile(`(?i)^(?:has|have)$`)
	weakRe    = regexp.MustCompile(`(?i)\b(all|every|none|entire|exactly)\b`)
	enforce   = regexp.MustCompile(`(?i)\b(enforc\w*|prevent\w*|forbid\w*|ensur\w*)\b`)
	cardRe    = regexp.MustCompile(`(?i)\b(?:(?:of which|exactly|only|just) (two|three|four|five|six|seven|eight|nine|ten|eleven|twelve)|(two|three|four|five|six|seven|eight|nine|ten|eleven|twelve) (?:is|are))\b`)

	heldRe = regexp.MustCompile(`(?i)\bheld by:?\s+([A-Za-z_]\w*)`)

	// A trailer is bound to a file, and optionally to a line of it: "Held-by:
	// path TestName", "Held-by: path:12 TestName". One that names no file holds
	// nothing, so no trailer is a marker that waives the whole push. A measured
	// exit status is not a holder at all: nothing here runs the command, so it
	// would be a claim that excuses a claim.
	heldTrailerRe = regexp.MustCompile(`(?im)^held-by:[ \t]*(\S+?)(?::(\d+))?[ \t]+([A-Za-z_]\w*)[ \t]*$`)
	testName      = regexp.MustCompile(`^(Test|Fuzz|Benchmark|Example|test_)`)
)

// maxMention bounds a mention: a quoted or backticked span longer than this is
// prose in quotes, and its words are read.
const maxMention = 60

// maskMentions blanks the spans of text that mention a word without asserting
// it: a "…" or a `…` that closes within maxMention bytes. A " opens a mention
// only where a quote can open one (at the start, or after a byte that is not a
// letter, a digit or a quote, and before a byte that is not a space) and closes
// it only where one can close (after a byte that is not a space, before a byte
// that is not a letter or a digit). An inch mark (3.5") follows a digit, so it
// opens nothing, and two of them mask no claim between them. A backtick has the
// space rule only, since Markdown writes `x` anywhere. The words in a span that does
// not close, or does not close in time, are read. A mention is thus the one way
// a comment names a claim word without making the claim, and the rule it is
// held to is that the span be short and closed.
func maskMentions(text string) string {
	var b strings.Builder
	for i := 0; i < len(text); {
		c := text[i]
		if c == '"' || c == '`' {
			if end := mentionEnd(text, i); end > 0 {
				b.WriteByte(' ')
				i = end
				continue
			}
		}
		b.WriteByte(c)
		i++
	}
	return b.String()
}

// mentionEnd is the index past the mention that opens at text[i], or 0.
func mentionEnd(text string, i int) int {
	q := text[i]
	if i+1 >= len(text) || text[i+1] == ' ' || q == '"' && i > 0 && (isWord(text[i-1]) || text[i-1] == '"') {
		return 0
	}
	for j := i + 1; j < len(text) && j <= i+maxMention; j++ {
		if text[j] != q || text[j-1] == ' ' || q == '"' && j+1 < len(text) && isWord(text[j+1]) {
			continue
		}
		return j + 1
	}
	return 0
}

// claimsOf returns the claim a comment line makes, as the matched word and the
// rule, or "" when it makes none.
func claimsOf(text string) (word, rule string) {
	text = maskMentions(text)
	text = historyRe.ReplaceAllString(text, " ")
	if m := strongRe.FindString(text); m != "" {
		return m, "absolute"
	}
	for _, m := range alwaysRe.FindAllStringSubmatch(text, -1) {
		if !notClaim.MatchString(m[1]) && !haveRe.MatchString(m[3]) {
			return m[2], "absolute"
		}
	}
	if w := weakRe.FindString(text); w != "" && enforce.MatchString(text) {
		return w, "scoped-absolute"
	}
	return "", ""
}

// cardinals returns the distinct counts a line states, lower-cased.
func cardinals(text string) []string {
	var out []string
	for _, m := range cardRe.FindAllStringSubmatch(text, -1) {
		out = append(out, strings.ToLower(m[1]+m[2]))
	}
	return out
}

// A hold is a commit trailer bound to a file, and to a line of it when line is
// not 0, naming the test that holds the claim.
type hold struct {
	file string
	line int
	name string
}

// parseTrailers reads the trailers that hold a claim. A trailer that names no
// file is not a hold.
func parseTrailers(text string) []hold {
	var out []hold
	for _, m := range heldTrailerRe.FindAllStringSubmatch(text, -1) {
		if !testName.MatchString(m[3]) {
			continue
		}
		h := hold{file: m[1], name: m[3]}
		h.line, _ = strconv.Atoi(m[2])
		out = append(out, h)
	}
	return out
}

// namedTests returns the test names a text names as its holder.
func namedTests(text string, re *regexp.Regexp) []string {
	var out []string
	for _, m := range re.FindAllStringSubmatch(text, -1) {
		if testName.MatchString(m[1]) {
			out = append(out, m[1])
		}
	}
	return out
}

// maxHolderNames bounds the distinct holder names one push may name: each one
// costs a git grep and a read of every file that matches.
const maxHolderNames = 64

// analyze judges every added comment line of the diff the source describes.
//
// A claim is held when its comment block, or a trailer of the pushed commits,
// names a test that exists in the head tree. The
// holder is read per block, not per claim: a comment of five sentences with one
// "held by TestX" is held as a whole. That trade-off lets a comment name its
// test once; it also lets a second claim in the same block ride on the first.
func analyze(src source) ([]finding, error) {
	added, err := src.Added()
	if err != nil {
		return nil, err
	}
	trailers, err := src.Trailers()
	if err != nil {
		return nil, err
	}
	holds := parseTrailers(strings.Join(trailers, "\n"))
	known := map[string]bool{}
	has := func(name string) (bool, error) {
		if v, ok := known[name]; ok {
			return v, nil
		}
		if len(known) >= maxHolderNames {
			return false, fmt.Errorf("more than %d distinct holder names: the push is refused, not cut short", maxHolderNames)
		}
		v, err := src.HasTest(name)
		known[name] = v
		return v, err
	}

	files := make([]string, 0, len(added))
	for f := range added {
		if kindOf(f) != "" {
			files = append(files, f)
		}
	}
	sort.Strings(files)

	var out []finding
	for _, f := range files {
		data, err := src.File(f)
		if err != nil {
			return nil, err
		}
		if err := lexCheck(f, kindOf(f), data); err != nil {
			return nil, err
		}
		for _, b := range blocksOf(kindOf(f), data) {
			fs, err := judge(f, kindOf(f), b, added[f], holds, has)
			if err != nil {
				return nil, err
			}
			out = append(out, fs...)
		}
	}
	return out, nil
}

// judge is the verdict on one comment block.
func judge(file, kind string, b block, added lineSet, holds []hold, has func(string) (bool, error)) ([]finding, error) {
	dep := depCount(file, b, added)
	if kind == "md" || isTestFile(file) {
		return dep, nil
	}
	fs, err := judgeClaims(file, b, added, holds, has)
	return append(fs, dep...), err
}

// depRe is a package or dependency count stated with its number. The count of
// `go list -deps` moves with GOOS, GOARCH and CGO_ENABLED (measured 214, 215
// and 216 for darwin/arm64, linux/amd64 without cgo and linux/amd64 with cgo),
// so a number without its triplet is a number about nothing in particular.
var depRe = regexp.MustCompile(`(?i)\b\d+\s+(?:(?:direct |transitive )?(?:packages?|dependenc(?:y|ies)|deps)|are the standard library)\b`)

// depCount refuses an added line that states such a count when its block does
// not name all three of GOOS, GOARCH and CGO_ENABLED. No holder rescues it.
func depCount(file string, b block, added lineSet) []finding {
	// The block is read segment by segment, not joined: a block of millions of
	// one-line comments would hold its text twice (round 15). The segments are
	// joined by a newline, so no name spans two of them, and a name is four bytes
	// at the least.
	var goos, goarch, cgo bool
	for _, s := range b.segs {
		if len(s.text) < 4 {
			continue
		}
		u := strings.ToUpper(s.text)
		goos = goos || strings.Contains(u, "GOOS")
		goarch = goarch || strings.Contains(u, "GOARCH")
		cgo = cgo || strings.Contains(u, "CGO_ENABLED")
	}
	if goos && goarch && cgo {
		return nil
	}
	for _, s := range b.segs {
		if m := depRe.FindString(s.text); m != "" && added.has(s.line) {
			return []finding{{file, s.line, "dep-count", m, s.text}}
		}
	}
	return nil
}

func judgeClaims(file string, b block, added lineSet, holds []hold, has func(string) (bool, error)) ([]finding, error) {
	var claims []finding
	counts := map[string]bool{}
	countLine, countText := -1, ""
	// A mention is read one line at a time: a quote that does not close on its
	// own line masks nothing, so a stray quote (3.5") cannot hide the claim on
	// the lines after it. A mention that wraps is therefore read as text, and a
	// claim word inside it is a finding to reword: the failure is closed.
	for _, s := range b.segs {
		if !added.has(s.line) {
			continue
		}
		if w, rule := claimsOf(s.text); rule != "" {
			claims = append(claims, finding{file, s.line, rule, w, s.text})
		}
		if countLine < 0 && len(cardinals(s.text)) > 0 {
			countLine, countText = s.line, s.text
		}
	}
	for _, s := range b.segs {
		for _, c := range cardinals(s.text) {
			counts[c] = true
		}
	}
	if countLine >= 0 && len(counts) >= 2 {
		claims = append(claims, finding{file, countLine, "count-units", "several counts", countText})
	}
	if len(claims) == 0 {
		return nil, nil
	}

	text := make([]string, 0, len(b.segs))
	for _, s := range b.segs {
		text = append(text, s.text)
	}
	joined := strings.Join(text, "\n")
	names := namedTests(joined, heldRe)
	held := false
	first, last := b.segs[0].line, b.segs[len(b.segs)-1].line
	for _, h := range holds {
		if h.file != file || h.line != 0 && (h.line < first || h.line > last) {
			continue
		}
		names = append(names, h.name)
	}
	var missing []finding
	for _, n := range names {
		ok, err := has(n)
		if err != nil {
			return nil, fmt.Errorf("looking for test %s: %w", n, err)
		}
		if ok {
			held = true
		} else {
			missing = append(missing, finding{file, b.segs[0].line, "held-by-missing", n, "no such test in the head tree"})
		}
	}
	if held {
		return missing, nil
	}
	return append(claims, missing...), nil
}
