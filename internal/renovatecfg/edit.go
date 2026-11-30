package renovatecfg

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
)

// ErrPrecedence is why Edit refuses a file whose extends lists another preset
// before the duplicate entry: removing the entry would change which setting wins.
var ErrPrecedence = errors.New("a preset precedes the duplicate entry: removing it changes precedence, fix by hand")

// Edit removes every extends entry of a strict-JSON Renovate config that names
// the inherited preset, and nothing else: every other key, entry, value and
// byte of formatting is kept, and so are the bytes before the top-level object
// and after it (a trailing newline). The extends key goes with its last entry,
// so an empty `extends: []` is never left behind; a file that held nothing but
// that extends becomes `{}`, or keeps its `$schema`.
//
// It edits the text, it does not marshal it: re-marshalling would reorder or
// reformat what it has no business touching. Text that is not strict JSON is an
// error (JSON5 is never rewritten), and so is a result that does not parse back
// to the input minus the removed entries -- Edit proves its own output.
//
// An entry that comes after a kept one is refused with ErrPrecedence.
func Edit(text string, in Inherited) (out string, removed []string, err error) {
	if !json.Valid([]byte(text)) {
		return "", nil, errors.New("not strict JSON")
	}
	open := skipWS(text, 0)
	if text[open] != '{' {
		return "", nil, errors.New("the top-level value is not an object")
	}
	members, closeIdx := parseObject(text, open)
	ext := -1
	for i, m := range members {
		if m.key != "extends" {
			continue
		}
		if ext >= 0 {
			return "", nil, errors.New(`"extends" appears twice in the file`)
		}
		ext = i
	}
	if ext < 0 {
		return "", nil, errors.New("no extends key")
	}
	m := members[ext]
	val := text[m.valStart:m.valEnd]

	items := make([]span, len(members))
	keep := make([]bool, len(members))
	for i, mm := range members {
		items[i], keep[i] = span{mm.keyStart, mm.valEnd}, true
	}
	repl := map[int]string{}

	switch val[0] {
	case '"':
		var s string
		if err := json.Unmarshal([]byte(val), &s); err != nil || !in.Matches(s) {
			return "", nil, errors.New("no extends entry names the inherited preset")
		}
		removed, keep[ext] = []string{s}, false
	case '[':
		elems, arrClose := parseArray(text, m.valStart)
		ekeep := make([]bool, len(elems))
		kept := 0
		for i, e := range elems {
			ekeep[i] = true
			if text[e.start] == '"' {
				var s string
				if json.Unmarshal([]byte(text[e.start:e.end]), &s) == nil && in.Matches(s) {
					removed, ekeep[i] = append(removed, s), false
					continue
				}
			}
			kept++
		}
		if len(removed) == 0 {
			return "", nil, errors.New("no extends entry names the inherited preset")
		}
		// Renovate applies the inherited preset first, then extends in order,
		// the later entry winning. Dropping an entry is neutral only when
		// nothing kept comes before it: otherwise the inherited preset, which
		// used to be applied again after that entry, would lose to it.
		lastRemoved := -1
		for i := range elems {
			if !ekeep[i] {
				lastRemoved = i
			}
		}
		for i := 0; i < lastRemoved; i++ {
			if ekeep[i] {
				return "", nil, ErrPrecedence
			}
		}
		if kept == 0 {
			keep[ext] = false
		} else {
			repl[ext] = text[m.keyStart:m.valStart] + rebuild(text, m.valStart, arrClose, elems, ekeep, nil)
		}
	default:
		return "", nil, errors.New("extends is neither a string nor a list")
	}

	out = text[:open] + rebuild(text, open, closeIdx, items, keep, repl) + text[closeIdx+1:]
	if err := verifyOutput(text, out, removed); err != nil {
		return "", nil, fmt.Errorf("refusing to rewrite: %w", err)
	}
	return out, removed, nil
}

// verifyOutput is verify, as a seam so a test can make the proof fail.
var verifyOutput = verify

// verify checks that out is strict JSON and equals in with the removed
// entries taken out of extends (and extends itself, when that left it empty).
func verify(in, out string, removed []string) error {
	var a, b map[string]any
	if err := json.Unmarshal([]byte(in), &a); err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(out), &b); err != nil {
		return fmt.Errorf("the result is not JSON: %w", err)
	}
	drop := map[string]int{}
	for _, r := range removed {
		drop[r]++
	}
	switch e := a["extends"].(type) {
	case string:
		delete(a, "extends")
	case []any:
		var rest []any
		for _, v := range e {
			if s, ok := v.(string); ok && drop[s] > 0 {
				drop[s]--
				continue
			}
			rest = append(rest, v)
		}
		if len(rest) == 0 {
			delete(a, "extends")
		} else {
			a["extends"] = rest
		}
	}
	if !reflect.DeepEqual(a, b) {
		return errors.New("the result is not the input minus the removed entries")
	}
	return nil
}

type span struct{ start, end int }

type member struct {
	key                        string
	keyStart, valStart, valEnd int
}

// rebuild writes a container (object or array) from the items kept, with each
// kept item followed by the separator that originally followed it and the
// container's own opening and closing text unchanged, so no comma is left
// dangling. repl replaces an item's text.
func rebuild(t string, open, closeIdx int, items []span, keep []bool, repl map[int]string) string {
	last := -1
	for i := range items {
		if keep[i] {
			last = i
		}
	}
	if last < 0 {
		return t[open:open+1] + t[closeIdx:closeIdx+1]
	}
	out := t[open:items[0].start]
	for i := range items {
		if !keep[i] {
			continue
		}
		if r, ok := repl[i]; ok {
			out += r
		} else {
			out += t[items[i].start:items[i].end]
		}
		if i != last {
			out += t[items[i].end:items[i+1].start]
		}
	}
	return out + t[items[len(items)-1].end:closeIdx+1]
}

// The scanners below read text json.Valid has already accepted.

func skipWS(t string, i int) int {
	for i < len(t) && (t[i] == ' ' || t[i] == '\t' || t[i] == '\n' || t[i] == '\r') {
		i++
	}
	return i
}

// skipString returns the index after the string that starts at i.
func skipString(t string, i int) int {
	for i++; t[i] != '"'; i++ {
		if t[i] == '\\' {
			i++
		}
	}
	return i + 1
}

// skipValue returns the index after the value that starts at i.
func skipValue(t string, i int) int {
	switch t[i] {
	case '"':
		return skipString(t, i)
	case '{':
		_, c := parseObject(t, i)
		return c + 1
	case '[':
		_, c := parseArray(t, i)
		return c + 1
	}
	for i < len(t) && t[i] != ',' && t[i] != '}' && t[i] != ']' && t[i] != ' ' && t[i] != '\t' && t[i] != '\n' && t[i] != '\r' {
		i++
	}
	return i
}

// parseObject lists the members of the object that opens at i and gives the
// index of its closing brace.
func parseObject(t string, i int) ([]member, int) {
	var ms []member
	i = skipWS(t, i+1)
	for n := 0; n <= len(t) && t[i] != '}'; n++ { // n: every member takes a byte
		ks := i
		ke := skipString(t, i)
		var key string
		_ = json.Unmarshal([]byte(t[ks:ke]), &key)
		i = skipWS(t, ke) + 1 // the colon
		vs := skipWS(t, i)
		ve := skipValue(t, vs)
		ms = append(ms, member{key, ks, vs, ve})
		i = skipWS(t, ve)
		if t[i] == ',' {
			i = skipWS(t, i+1)
		}
	}
	return ms, i
}

// parseArray lists the elements of the array that opens at i and gives the
// index of its closing bracket.
func parseArray(t string, i int) ([]span, int) {
	var es []span
	i = skipWS(t, i+1)
	for n := 0; n <= len(t) && t[i] != ']'; n++ { // n: every element takes a byte
		ve := skipValue(t, i)
		es = append(es, span{i, ve})
		i = skipWS(t, ve)
		if t[i] == ',' {
			i = skipWS(t, i+1)
		}
	}
	return es, i
}
