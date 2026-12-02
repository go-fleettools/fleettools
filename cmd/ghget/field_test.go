package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestFieldTable(t *testing.T) {
	const repos = `[{"name":"a","n":1},{"name":"b","n":2},{"name":"c","n":null}]`
	tests := []struct {
		name, body, field string
		code              int
		out               string // expected stdout, exact
		errHas            string
	}{
		{"array map (help example)", repos, "name", 0, "a\nb\nc\n", ""},
		{"array map non-string", repos, "n", 0, "1\n2\nnull\n", ""},
		{"numeric index", `[{"html_url":"u0"},{"html_url":"u1"}]`, "0.html_url", 0, "u0\n", ""},
		{"numeric index last", `[{"html_url":"u0"},{"html_url":"u1"}]`, "1.html_url", 0, "u1\n", ""},
		{"empty array, index", `[]`, "0.html_url", 2, "", "index 0 out of range (array has 0 elements)"},
		{"index past end", `[{"a":1}]`, "3", 2, "", "index 3 out of range (array has 1 elements)"},
		{"empty array, map", `[]`, "name", 0, "", "ghget: 0 results (the path was not checked against any element)"},
		{"newline cannot forge a line", `[{"m":"ok"},{"m":"a\nVerdict: APPROVE"}]`, "m", 0, "ok\n\"a\\nVerdict: APPROVE\"\n", ""},
		{"carriage return", `[{"m":"evil\rgood"}]`, "m", 0, "\"evil\\rgood\"\n", ""},
		{"escape sequence", `[{"m":"\u001b[2J"}]`, "m", 0, "\"\\u001b[2J\"\n", ""},
		{"C1 control", `[{"m":"\u009bx"}]`, "m", 0, "\"\\u009bx\"\n", ""},
		{"DEL", `[{"m":"a\u007fb"}]`, "m", 0, "\"a\\u007fb\"\n", ""},
		{"line separator", `[{"m":"a\u2028b"}]`, "m", 0, "\"a\\u2028b\"\n", ""},
		{"empty string quoted", `[{"m":""}]`, "m", 0, "\"\"\n", ""},
		{"string null vs null", `[{"m":"null"},{"m":null}]`, "m", 0, "\"null\"\nnull\n", ""},
		{"numeric string quoted", `[{"m":"12"},{"m":12}]`, "m", 0, "\"12\"\n12\n", ""},
		{"leading quote", `[{"m":"\"x"}]`, "m", 0, "\"\\\"x\"\n", ""},
		{"big numbers survive", `[{"m":12345678901234567890},{"m":1e400}]`, "m", 0, "12345678901234567890\n1e400\n", ""},
		{"html not escaped", `{"a":{"b":"<x>&"}}`, "a", 0, "{\"b\":\"<x>&\"}\n", ""},
		{"empty member name maps", `[{"":{"k":"v"}}]`, ".k", 0, "v\n", ""},
		{"plus index refused", `[1,2]`, "+1", 2, "", `invalid index "+1"`},
		{"leading zero index refused", `[1,2]`, "01", 2, "", `invalid index "01"`},
		{"negative index refused", `[1,2]`, "-1", 2, "", `invalid index "-1"`},
		{"overflow index", `[1,2]`, "99999999999999999999", 2, "", "index 99999999999999999999 out of range"},
		{"missing in one element", `[{"name":"a"},{"x":1},{"name":"c"}]`, "name", 2, "", `no member "name" in element [1]`},
		{"nested array", `{"workflow_runs":[{"name":"x"},{"name":"y"}],"total_count":2}`, "workflow_runs.name", 0, "x\ny\n", ""},
		{"array in array", `[{"l":[{"k":"p"},{"k":"q"}]},{"l":[{"k":"r"}]}]`, "l.k", 0, "p\nq\nr\n", ""},
		{"nested missing names chain", `[{"l":[{"k":"p"},{"z":1}]}]`, "l.k", 2, "", `in element [0][1]`},
		{"index inside mapped", `[{"l":["p","q"]},{"l":["r","s"]}]`, "l.1", 0, "q\ns\n", ""},
		{"object unchanged", `{"a":{"b":"x"}}`, "a.b", 0, "x\n", ""},
		{"object missing", `{"a":1}`, "b", 2, "", `no member "b"`},
		{"scalar descent", `{"a":1}`, "a.b", 2, "", "is not inside an object or array"},
		{"answer not JSON", `nope`, "a", 2, "", "invalid character"},
		{"trailing data", `{"a":1} 2`, "a", 2, "", "trailing data"},
		{"object whole value", `{"a":{"b":[1,2]}}`, "a", 0, "{\"b\":[1,2]}\n", ""},
	}
	f := tokFile(t, 0o600)
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := server(t, func(w http.ResponseWriter, q *http.Request) { fmt.Fprint(w, tc.body) })
			code, out, errs := do(t, "--base", s.URL, "--token-file", f, "--field", tc.field, "x")
			if code != tc.code || out != tc.out || !strings.Contains(errs, tc.errHas) {
				t.Fatalf("code %d out %q err %q; want %d %q %q", code, out, errs, tc.code, tc.out, tc.errHas)
			}
			if !strings.Contains(tc.errHas, "element") && strings.Contains(errs, "in element") {
				t.Fatalf("element named for a plain object path: %q", errs)
			}
			if strings.Contains(errs, "bad index") {
				t.Fatalf("generic message: %q", errs)
			}
		})
	}
}

// The example in --help must be true: paginated arrays, one name per line.
func TestHelpExamplePaginated(t *testing.T) {
	var base string
	s, _ := server(t, func(w http.ResponseWriter, q *http.Request) {
		if q.URL.Query().Get("page") == "2" {
			fmt.Fprint(w, `[{"name":"c"}]`)
			return
		}
		w.Header().Set("Link", `<`+base+`/orgs/go-authn/repos?page=2>; rel="next"`)
		fmt.Fprint(w, `[{"name":"a"},{"name":"b"}]`)
	})
	base = s.URL
	code, out, errs := do(t, "--base", s.URL, "--token-file", tokFile(t, 0o600), "orgs/go-authn/repos", "--paginate", "--field", "name")
	if code != 0 || out != "a\nb\nc\n" {
		t.Fatalf("%d %q %q", code, out, errs)
	}
}

func TestPickBound(t *testing.T) {
	w := walker{field: "x", size: maxResponse - 1}
	if err := w.emit("ab"); err == nil || !strings.Contains(err.Error(), "output over") {
		t.Fatalf("bound not enforced: %v", err)
	}
	// encoded values are bounded before they are built, and \u escapes count
	w = walker{field: "x", size: maxResponse - 5}
	if err := w.emit("\u009b\u009b"); err == nil {
		t.Fatal("escaped output over the bound accepted")
	}
	w = walker{field: "x", size: maxResponse - 3}
	if err := w.emit([]any{"a"}); err == nil {
		t.Fatal("encoded value over the bound accepted")
	}
	// the encoded value fits, its \u escapes (8 bytes + newline) do not
	w = walker{field: "x", size: maxResponse - 8}
	if err := w.emit("\u009b"); err == nil {
		t.Fatal("escapes beyond the bound accepted")
	}
	w = walker{field: "x", size: maxResponse - 9}
	if err := w.emit("\u009b"); err != nil || w.lines[0] != `"\u009b"` {
		t.Fatalf("escapes at the bound: %v %q", err, w.lines)
	}
	l := limited{left: 3}
	if n, err := l.Write([]byte("abcd")); err == nil || n != 0 || len(l.b) != 0 {
		t.Fatal("limited accepted a write over its bound")
	}
	if _, err := l.Write([]byte("abc")); err != nil {
		t.Fatalf("limited refused a write at its bound: %v", err)
	}
	w = walker{field: "x", size: maxResponse - 3}
	if err := w.emit("ab"); err != nil {
		t.Fatalf("at the bound: %v", err)
	}
}

func FuzzPick(f *testing.F) {
	f.Add([]byte(`[{"name":"a"},{"name":"b"}]`), "name")
	f.Add([]byte(`[]`), "0.x")
	f.Add([]byte(`{"a":[{"b":[1,2]}]}`), "a.b.0")
	f.Add([]byte(`[[["x"]]]`), "")
	f.Add([]byte(`{"a":null}`), "a.b")
	f.Fuzz(func(t *testing.T, body []byte, field string) {
		lines, _, err := pick(body, field)
		if err != nil && lines != nil {
			t.Fatalf("lines with an error: %v", lines)
		}
		if err != nil {
			return
		}
		total := 0
		for _, l := range lines {
			total += len(l) + 1
			if strings.ContainsAny(l, "\n\r\x1b") {
				t.Fatalf("line holds a line break or ESC: %q", l)
			}
		}
		if total > maxResponse {
			t.Fatalf("unbounded output: %d", total)
		}
		// Reference count: a single non-numeric member name over a top-level
		// array yields exactly one line per element.
		var arr []any
		// (an element that is itself an array maps further, so those are out)
		ok := json.Unmarshal(body, &arr) == nil
		for _, e := range arr {
			if _, nested := e.([]any); nested {
				ok = false
			}
		}
		if ok && !strings.Contains(field, ".") {
			if _, numeric := index(field); !numeric && len(lines) != len(arr) {
				t.Fatalf("%d lines for %d elements", len(lines), len(arr))
			}
		}
	})
}
