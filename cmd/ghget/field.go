package main

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// pick resolves the dotted path field against the JSON answer and returns the
// lines to print: one for an object path, one per element when the path
// crosses an array without a numeric segment. A string is returned unquoted,
// any other value as compact JSON. The total is bounded by maxResponse, like
// the body it comes from.
func pick(res []byte, field string) ([]string, error) {
	var v any
	if err := json.Unmarshal(res, &v); err != nil {
		return nil, fmt.Errorf("--field: answer is not JSON: %w", err)
	}
	w := walker{field: field}
	if err := w.walk(v, strings.Split(field, "."), ""); err != nil {
		return nil, err
	}
	return w.lines, nil
}

type walker struct {
	field string
	lines []string
	size  int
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
			if i, err := strconv.Atoi(k); err == nil {
				if i < 0 || i >= len(t) {
					return fmt.Errorf("--field %s: index %d out of range (array has %d elements)%s", w.field, i, len(t), where(at))
				}
				v = t[i]
				continue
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
	s, ok := v.(string)
	if !ok {
		// v came out of json.Unmarshal, so it always marshals back.
		b, _ := json.Marshal(v)
		s = string(b)
	}
	w.size += len(s) + 1
	if w.size > maxResponse {
		return fmt.Errorf("--field %s: output over %d bytes", w.field, maxResponse)
	}
	w.lines = append(w.lines, s)
	return nil
}

func where(at string) string {
	if at == "" {
		return ""
	}
	return " in element " + at
}
