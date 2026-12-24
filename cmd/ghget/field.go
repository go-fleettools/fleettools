package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	lineSep = rune(0x2028)
	paraSep = rune(0x2029)
)

// pick resolves the dotted path field against the JSON answer and returns the
// lines to print: one for an object path, one per element when the path
// crosses an array without a numeric segment. Every result is ONE line: a
// string that is plain text is returned raw; a string that could forge a line
// or drive a terminal (control characters, U+2028/2029), that starts with a
// double quote, that is empty, or that reads as a JSON value (null, true,
// false, a number, an array, an object) is returned as a JSON string literal.
// Other values are compact JSON. The total is bounded by maxResponse, like the
// body it comes from. empty reports that the path crossed an array with no
// element, so that zero lines is not mistaken for an answer.
func pick(res []byte, field string) (lines []string, empty bool, err error) {
	v, err := decode(res)
	if err != nil {
		return nil, false, err
	}
	w := walker{field: field}
	if err := w.walk(v, strings.Split(field, "."), ""); err != nil {
		return nil, false, err
	}
	return w.lines, w.empty, nil
}

// pickAll is pick for several paths of one answer (a repeated --field). Each
// line is "<path>\t<value>", grouped by path in the order given. A value never
// holds a tab (such a string is quoted and escaped) and checkFields keeps one
// out of the path, so the first tab of a line ends the path. The bound of pick
// holds for the total. It is all or nothing: one path that fails leaves no
// line. empty lists the paths that gave no line because they crossed an empty
// array.
func pickAll(res []byte, fields []string) (lines, empty []string, err error) {
	v, err := decode(res)
	if err != nil {
		return nil, nil, err
	}
	size := 0
	for _, field := range fields {
		w := walker{field: field, prefix: field + "\t", size: size}
		if err := w.walk(v, strings.Split(field, "."), ""); err != nil {
			return nil, nil, err
		}
		if w.empty && len(w.lines) == 0 {
			empty = append(empty, field)
		}
		size = w.size
		lines = append(lines, w.lines...)
	}
	return lines, empty, nil
}

// checkFields refuses, before any request, a repeated --field whose path cannot
// label its lines: an empty one, or one holding a tab or a line break.
func checkFields(fields []string) error {
	if len(fields) < 2 {
		return nil
	}
	for _, f := range fields {
		bad := f == "" || !utf8.ValidString(f)
		for _, r := range f {
			bad = bad || unicode.IsControl(r) || r == lineSep || r == paraSep
		}
		if bad {
			return fmt.Errorf("--field %q: with several --field, each must be a non-empty path without control characters", f)
		}
	}
	return nil
}

func decode(res []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(res))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("--field: answer is not JSON: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("--field: answer is not JSON: trailing data")
	}
	return v, nil
}

type walker struct {
	field  string
	prefix string // put before every line, and counted in size
	lines  []string
	size   int
	empty  bool
}

// index classifies a segment: numeric when it looks like an integer (an
// optional sign, then digits), plain when it is also a canonical decimal (0,
// or no leading zero, no sign). A numeric segment that is not plain (+1, 01,
// -1) is refused rather than taken for a member name.
func index(k string) (plain, numeric bool) {
	d := strings.TrimPrefix(strings.TrimPrefix(k, "+"), "-")
	if d == "" {
		return false, false
	}
	for _, r := range d {
		if r < '0' || r > '9' {
			return false, false
		}
	}
	return k == d && (d == "0" || !strings.HasPrefix(d, "0")), true
}

// walk follows segs from v. at names the element chain already crossed, for
// messages (for example "[3]").
func (w *walker) walk(v any, segs []string, at string) error {
	for n, k := range segs {
		switch t := v.(type) {
		case map[string]any:
			x, ok := t[k]
			if !ok {
				return fmt.Errorf("--field %s: no member %q%s", w.field, k, where(at))
			}
			v = x
		case []any:
			if plain, numeric := index(k); numeric {
				if !plain {
					return fmt.Errorf("--field %s: invalid index %q (a plain decimal is required)%s", w.field, k, where(at))
				}
				i, err := strconv.Atoi(k)
				if err != nil || i >= len(t) {
					return fmt.Errorf("--field %s: index %s out of range (array has %d elements)%s", w.field, k, len(t), where(at))
				}
				v = t[i]
				continue
			}
			if len(t) == 0 {
				w.empty = true
			}
			for i, e := range t {
				if err := w.walk(e, segs[n:], at+"["+strconv.Itoa(i)+"]"); err != nil {
					return err
				}
			}
			return nil
		default:
			return fmt.Errorf("--field %s: %q is not inside an object or array%s", w.field, k, where(at))
		}
	}
	return w.emit(v)
}

func (w *walker) emit(v any) error {
	over := fmt.Errorf("--field %s: output over %d bytes", w.field, maxResponse)
	var b []byte
	raw := false
	if str, ok := v.(string); ok && plain(str) {
		b, raw = []byte(str), true
	} else {
		// Encoded values are built under the remaining budget, so a huge
		// value is refused while it is written, not after.
		buf := limited{left: maxResponse - w.size}
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(v); err != nil {
			return over
		}
		b = bytes.TrimRight(buf.b, "\n")
	}
	// The one authority on size: what the line will hold, escapes included.
	n := len(b)
	if !raw {
		n = escapedLen(b)
	}
	if w.size+len(w.prefix)+n+1 > maxResponse {
		return over
	}
	s := string(b)
	if !raw {
		s = escapeControls(b, n)
	}
	w.size += len(w.prefix) + n + 1
	w.lines = append(w.lines, w.prefix+s)
	return nil
}

// limited is a buffer that refuses to hold more than left bytes.
type limited struct {
	b    []byte
	left int
}

func (l *limited) Write(p []byte) (int, error) {
	if len(p) > l.left {
		return 0, errors.New("over the output bound")
	}
	l.left -= len(p)
	l.b = append(l.b, p...)
	return len(p), nil
}

// plain reports whether a string can be printed as it is: one line, no
// control character, and not mistakable for a JSON value.
func plain(s string) bool {
	if s == "" || s[0] == '"' || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || r == lineSep || r == paraSep {
			return false
		}
	}
	return !json.Valid([]byte(s))
}

// rawControl is a rune the JSON encoder leaves unescaped but a line must not
// hold: DEL, the C1 controls, U+2028 and U+2029.
func rawControl(r rune) bool {
	return r == 0x7f || (r >= 0x80 && r <= 0x9f) || r == lineSep || r == paraSep
}

// escapedLen is the length of b once escapeControls has run over it.
func escapedLen(b []byte) int {
	n := len(b)
	for _, r := range string(b) {
		if rawControl(r) {
			n += 6 - utf8.RuneLen(r)
		}
	}
	return n
}

// escapeControls rewrites, inside compact JSON, the runes the encoder leaves
// raw as \uXXXX, so the line holds none. size is the result's length.
func escapeControls(b []byte, size int) string {
	var sb strings.Builder
	sb.Grow(size)
	for _, r := range string(b) {
		if rawControl(r) {
			fmt.Fprintf(&sb, `\u%04x`, r)
		} else {
			sb.WriteRune(r)
		}
	}
	return sb.String()
}

func where(at string) string {
	if at == "" {
		return ""
	}
	return " in element " + at
}
