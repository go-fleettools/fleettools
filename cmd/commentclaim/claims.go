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
// quoted or backticked span, even one that wraps onto the next line, is a
// mention and not a claim, and so is the past tense of the construction phrase. Comments in a _test.go file are not judged for claims, since the file
// is the test that holds them; a count of packages is still judged there.
var (
	strongRe = regexp.MustCompile(`(?i)\b(?:impossible|no escape|guarantee[sd]?|by construction|without exception|fail(?:s|ed)? the build|break(?:s)? the build|no way around)\b`)
	alwaysRe = regexp.MustCompile(`(?i)\b(?:(\w+)\s+)?(always)\b(?:\s+(\w+))?`)
	notClaim = regexp.MustCompile(`(?i)^(?:almost|nearly|not|has|have|had|was|were)$`)
	// mentionRe is what a comment mentions without asserting: a quoted or
	// backticked span, and the past tense of the construction phrase.
	mentionRe = regexp.MustCompile("(?i)\"[^\"]*\"|`[^`]*`|\\b(?:was|were)\\s+\\w+\\s+by construction")
	haveRe    = regexp.MustCompile(`(?i)^(?:has|have)$`)
	weakRe    = regexp.MustCompile(`(?i)\b(all|every|none|entire|exactly)\b`)
	enforce   = regexp.MustCompile(`(?i)\b(enforc\w*|prevent\w*|forbid\w*|ensur\w*)\b`)
	cardRe    = regexp.MustCompile(`(?i)\b(?:(?:of which|exactly|only|just) (two|three|four|five|six|seven|eight|nine|ten|eleven|twelve)|(two|three|four|five|six|seven|eight|nine|ten|eleven|twelve) (?:is|are))\b`)

	heldRe     = regexp.MustCompile(`(?i)\bheld by:?\s+([A-Za-z_]\w*)`)
	measuredRe = regexp.MustCompile(`(?i)measured:\s*exit\s+\d+\s*,\s*\S+`)

	// A trailer is bound to a file, and optionally to a line of it: "Held-by:
	// path TestName", "Held-by: path:12 TestName", "Measured: path exit N, cmd".
	// One that names no file holds nothing, so no trailer is a marker that
	// waives the whole push.
	heldTrailerRe     = regexp.MustCompile(`(?im)^held-by:[ \t]*(\S+?)(?::(\d+))?[ \t]+([A-Za-z_]\w*)[ \t]*$`)
	measuredTrailerRe = regexp.MustCompile(`(?im)^measured:[ \t]*(\S+?)(?::(\d+))?[ \t]+exit[ \t]+\d+[ \t]*,[ \t]*\S+`)
	testName          = regexp.MustCompile(`^(Test|Fuzz|Benchmark|Example|test_)`)
)

// claimsOf returns the claim a comment line makes, as the matched word and the
// rule, or "" when it makes none.
func claimsOf(text string) (word, rule string) {
	text = mentionRe.ReplaceAllString(text, " ")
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

// maskMentions blanks every mention (see mentionRe) with spaces, keeping the
// newlines, so the lines of the result are the lines of the input.
func maskMentions(text string) string {
	return mentionRe.ReplaceAllStringFunc(text, func(m string) string {
		return strings.Map(func(r rune) rune {
			if r == '\n' {
				return r
			}
			return ' '
		}, m)
	})
}

// A hold is a commit trailer bound to a file, and to a line of it when line is
// not 0. A trailer that names a test has its name; a measured one has none.
type hold struct {
	file string
	line int
	name string
}

// parseTrailers reads the trailers that hold a claim. A trailer that names no
// file is not a hold.
func parseTrailers(text string) []hold {
	var out []hold
	read := func(re *regexp.Regexp, named bool) {
		for _, m := range re.FindAllStringSubmatch(text, -1) {
			h := hold{file: m[1]}
			h.line, _ = strconv.Atoi(m[2])
			if named {
				if !testName.MatchString(m[3]) {
					continue
				}
				h.name = m[3]
			}
			out = append(out, h)
		}
	}
	read(heldTrailerRe, true)
	read(measuredTrailerRe, false)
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

// analyze judges every added comment line of the diff the source describes.
//
// A claim is held when its comment block, or a trailer of the pushed commits,
// names a test that exists in the head tree or a measured exit status. The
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
func judge(file, kind string, b block, added map[int]bool, holds []hold, has func(string) (bool, error)) ([]finding, error) {
	dep := depCount(file, b, added)
	if kind == "md" || strings.HasSuffix(file, "_test.go") {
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
func depCount(file string, b block, added map[int]bool) []finding {
	var text []string
	for _, s := range b.segs {
		text = append(text, s.text)
	}
	joined := strings.ToUpper(strings.Join(text, "\n"))
	if strings.Contains(joined, "GOOS") && strings.Contains(joined, "GOARCH") && strings.Contains(joined, "CGO_ENABLED") {
		return nil
	}
	for _, s := range b.segs {
		if m := depRe.FindString(s.text); m != "" && added[s.line] {
			return []finding{{file, s.line, "dep-count", m, s.text}}
		}
	}
	return nil
}

func judgeClaims(file string, b block, added map[int]bool, holds []hold, has func(string) (bool, error)) ([]finding, error) {
	var claims []finding
	counts := map[string]bool{}
	countLine, countText := -1, ""
	var text []string
	for _, s := range b.segs {
		text = append(text, s.text)
	}
	// Mentions are masked over the whole block, so a quoted span that wraps onto
	// the next line is one mention and not two stray quotes.
	masked := strings.Split(maskMentions(strings.Join(text, "\n")), "\n")
	for i, line := range masked {
		s := b.segs[i]
		if !added[s.line] {
			continue
		}
		if w, rule := claimsOf(line); rule != "" {
			claims = append(claims, finding{file, s.line, rule, w, s.text})
		}
	}
	for _, s := range b.segs {
		if added[s.line] && countLine < 0 && len(cardinals(s.text)) > 0 {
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

	joined := strings.Join(text, "\n")
	names := namedTests(joined, heldRe)
	held := measuredRe.MatchString(joined)
	first, last := b.segs[0].line, b.segs[len(b.segs)-1].line
	for _, h := range holds {
		if h.file != file || h.line != 0 && (h.line < first || h.line > last) {
			continue
		}
		if h.name == "" {
			held = true
		} else {
			names = append(names, h.name)
		}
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
