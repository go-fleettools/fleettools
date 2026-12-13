package privpath

import (
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// mapLimit is the longest line whose view is mapped back to its raw bytes: the
// map costs 8 bytes a byte for each of the ten stages of the view. A longer line
// that holds a hit is replaced whole by its view.
var mapLimit = 1 << 18

// mapped is a text with, for each of its bytes, the raw bytes it came from:
// [lo[i], hi[i]) of the text the stages started from. Both are non-decreasing.
type mapped struct {
	s      string
	lo, hi []int32
}

func newMapped(s string) mapped {
	lo, hi := make([]int32, len(s)), make([]int32, len(s))
	for i := 0; i < len(s); i++ {
		lo[i], hi[i] = int32(i), int32(i+1)
	}
	return mapped{s, lo, hi}
}

// build assembles a mapped text piece by piece.
type build struct {
	b      strings.Builder
	lo, hi []int32
}

// same copies m.s[from:to] with its ranges.
func (b *build) same(m mapped, from, to int) {
	b.b.WriteString(m.s[from:to])
	b.lo = append(b.lo, m.lo[from:to]...)
	b.hi = append(b.hi, m.hi[from:to]...)
}

// token writes out, every byte of it standing for m.s[from:to].
func (b *build) token(m mapped, out string, from, to int) {
	b.b.WriteString(out)
	for range len(out) {
		b.lo = append(b.lo, m.lo[from])
		b.hi = append(b.hi, m.hi[to-1])
	}
}

func (b *build) done() mapped { return mapped{b.b.String(), b.lo, b.hi} }

// subst is re.ReplaceAllStringFunc with the ranges kept: a replaced match is one
// token, standing for all the raw bytes the match came from.
func (m mapped) subst(re *regexp.Regexp, fn func(string) string) mapped {
	idx := re.FindAllStringIndex(m.s, -1)
	if len(idx) == 0 {
		return m
	}
	var b build
	prev := 0
	for _, x := range idx {
		b.same(m, prev, x[0])
		if r := fn(m.s[x[0]:x[1]]); r == m.s[x[0]:x[1]] {
			b.same(m, x[0], x[1])
		} else {
			b.token(m, r, x[0], x[1])
		}
		prev = x[1]
	}
	b.same(m, prev, len(m.s))
	return b.done()
}

// mapRunes is strings.Map with the ranges kept.
func (m mapped) mapRunes(f func(rune) rune) mapped {
	var b build
	for i := 0; i < len(m.s); {
		c, w := utf8.DecodeRuneInString(m.s[i:])
		switch r := f(c); {
		case r < 0:
		case r == c && (c != utf8.RuneError || w > 1):
			b.same(m, i, i+w)
		default:
			b.token(m, string(r), i, i+w)
		}
		i += w
	}
	return b.done()
}

// viewMap is normView with the ranges kept.
func viewMap(text string) mapped {
	m := newMapped(text)
	m = m.subst(numEnt, numEntValue)
	m = m.subst(namedEnt, func(s string) string { return namedEntValue[s] })
	m = m.subst(anyNamedEnt, anyNamedValue)
	m = m.subst(pct25, func(string) string { return "%" })
	m = m.subst(pctRun, pctValue)
	m = m.subst(uEsc, uEscValue)
	for {
		prev := m.s
		m = m.subst(mdEscape, firstAndLast)
		m = m.subst(mdDrop, func(s string) string { _, n := utf8.DecodeRuneInString(s); return s[:n] })
		m = m.subst(emphasis, firstAndLast)
		if m.s == prev {
			break
		}
	}
	m = m.subst(plusJoin, func(s string) string {
		_, n := utf8.DecodeRuneInString(s)
		_, l := utf8.DecodeLastRuneInString(s)
		return s[:n] + " " + s[len(s)-l:]
	})
	m = m.mapRunes(viewRune).nfkc()
	m = m.subst(prefixNoise, prefixNoiseValue)
	return m.subst(prefixLink, prefixLinkValue)
}

// firstAndLast keeps the first rune and the last rune of a match: the letter
// before and the letter after the markup between them.
func firstAndLast(s string) string {
	_, n := utf8.DecodeRuneInString(s)
	_, l := utf8.DecodeLastRuneInString(s)
	return s[:n] + s[len(s)-l:]
}

// nfkc is norm.NFKC.String with the ranges kept: each run that normalises
// independently of its neighbours is one token when it changes.
func (m mapped) nfkc() mapped {
	if norm.NFKC.IsNormalString(m.s) {
		return m
	}
	var b build
	for pos := 0; pos < len(m.s); {
		n := norm.NFKC.NextBoundaryInString(m.s[pos:], true)
		if n <= 0 {
			n = len(m.s) - pos
		}
		seg := m.s[pos : pos+n]
		if out := norm.NFKC.String(seg); out == seg {
			b.same(m, pos, pos+n)
		} else {
			b.token(m, out, pos, pos+n)
		}
		pos += n
	}
	return b.done()
}

// span is a stretch of a view, [from, to).
type span struct{ from, to int }

// viewSpans returns what must go from the view v of a line: the head of each home
// path (the prefix and the whole account) and each hunted name. names are lower
// case. A view whose lower-cased form has other offsets is one span, whole.
func viewSpans(v string, names []string) []span {
	lv := strings.ToLower(v)
	if len(lv) != len(v) {
		return []span{{0, len(v)}}
	}
	var out []span
	for _, h := range homeScanRe(rewritePath, v) {
		if genericAccounts[h.account] && len(h.escaped) == 0 {
			continue
		}
		out = append(out, span{h.start, h.start + len(h.head) + h.listLen})
	}
	for _, n := range names {
		for off := 0; ; {
			i := strings.Index(lv[off:], n)
			if i < 0 {
				break
			}
			out = append(out, span{off + i, off + i + len(n)})
			off += i + 1
		}
	}
	return out
}

// splice puts, in line, the view's text in the place of the raw bytes each span
// came from, and leaves every other byte as it was. A span covers whole tokens:
// `x**alicia` reads `xalicia`, and a span on `alicia` takes the `x` along.
func (m mapped) splice(line string, spans []span) string {
	type edit struct {
		rs, re   int
		from, to int
	}
	var edits []edit
	for _, s := range spans {
		e := edit{rs: int(m.lo[s.from]), re: int(m.hi[s.to-1]), from: s.from, to: s.to}
		for e.from > 0 && int(m.lo[e.from-1]) >= e.rs {
			e.from--
		}
		for e.to < len(m.s) && int(m.hi[e.to]) <= e.re {
			e.to++
		}
		edits = append(edits, e)
	}
	sort.Slice(edits, func(a, b int) bool { return edits[a].rs < edits[b].rs })
	var out strings.Builder
	prev := 0
	for i := 0; i < len(edits); i++ {
		e := edits[i]
		for i+1 < len(edits) && edits[i+1].rs < e.re {
			e.re = max(e.re, edits[i+1].re)
			e.to = max(e.to, edits[i+1].to)
			e.from = min(e.from, edits[i+1].from)
			i++
		}
		out.WriteString(line[prev:e.rs])
		out.WriteString(m.s[e.from:e.to])
		prev = e.re
	}
	out.WriteString(line[prev:])
	return out.String()
}
