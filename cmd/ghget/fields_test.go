package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

// A repeated --field used to keep only the last one, silently, exit 0
// (2026-12-24: a `merged` check printed a title).
func TestRepeatedField(t *testing.T) {
	const pr = `{"merged":true,"merge_commit_sha":"abc","title":"t\tu","l":[{"n":"a","i":1},{"n":"b","i":2}],"e":[]}`
	tests := []struct {
		name, body string
		fields     []string
		code       int
		out        string
		errHas     string
	}{
		{"the witnessed call", pr, []string{"merged", "merge_commit_sha", "title"}, 0,
			"merged\ttrue\nmerge_commit_sha\tabc\ntitle\t\"t\\tu\"\n", ""},
		{"order given, duplicates kept", pr, []string{"title", "merged", "merged"}, 0,
			"title\t\"t\\tu\"\nmerged\ttrue\nmerged\ttrue\n", ""},
		{"mapped paths grouped and labelled", pr, []string{"l.n", "l.i"}, 0, "l.n\ta\nl.n\tb\nl.i\t1\nl.i\t2\n", ""},
		{"empty array named", pr, []string{"e.x", "merged"}, 0, "merged\ttrue\n",
			"--field e.x: 0 results"},
		{"one missing prints nothing", pr, []string{"merged", "nope"}, 2, "", `no member "nope"`},
		{"missing first", pr, []string{"nope", "merged"}, 2, "", `no member "nope"`},
		{"empty path refused", pr, []string{"merged", ""}, 2, "", "non-empty path"},
		{"tab in path refused", pr, []string{"a\tb", "merged"}, 2, "", "non-empty path"},
		{"line separator refused", pr, []string{"merged", "a\u2028"}, 2, "", "non-empty path"},
		{"not JSON", "nope", []string{"a", "b"}, 2, "", "not JSON"},
		{"comma is not a separator", pr, []string{"merged,title"}, 2, "", `no member "merged,title"`},
		{"one empty field is the body", `{"a":1}`, []string{""}, 0, "{\"a\":1}\n", ""},
	}
	f := tokFile(t, 0o600)
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := server(t, func(w http.ResponseWriter, q *http.Request) { fmt.Fprint(w, tc.body) })
			args := []string{"--base", s.URL, "--token-file", f, "x"}
			for _, x := range tc.fields {
				args = append(args, "--field", x)
			}
			code, out, errs := do(t, args...)
			if code != tc.code || out != tc.out || !strings.Contains(errs, tc.errHas) {
				t.Fatalf("code %d out %q err %q; want %d %q %q", code, out, errs, tc.code, tc.out, tc.errHas)
			}
		})
	}
}

func TestRepeatedFieldRefusedWithOutput(t *testing.T) {
	s, _ := server(t, func(w http.ResponseWriter, q *http.Request) {})
	code, _, errs := do(t, "--base", s.URL, "--token-file", tokFile(t, 0o600), "--output", "-", "--field", "a", "--field", "b", "x")
	if code != 2 || !strings.Contains(errs, "cannot be combined") {
		t.Fatalf("code %d err %q", code, errs)
	}
}

type fullDisk struct{}

func (fullDisk) Write([]byte) (int, error) { return 0, errors.New("no space left") }

func TestAnswerWriteError(t *testing.T) {
	s, _ := server(t, func(w http.ResponseWriter, q *http.Request) { fmt.Fprint(w, `{"a":1}`) })
	cmd := RootCmd()
	cmd.SetArgs([]string{"--base", s.URL, "--token-file", tokFile(t, 0o600), "x"})
	cmd.SetOut(fullDisk{})
	cmd.SetErr(io.Discard)
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "no space left") {
		t.Fatalf("a failed write was not reported: %v", err)
	}
}

// The output bound holds for the total of all paths, labels included.
func TestPickAllBound(t *testing.T) {
	w := walker{field: "x", prefix: "x\t", size: maxResponse - 5}
	if err := w.emit("ab"); err != nil || w.size != maxResponse {
		t.Fatalf("at the bound: %v %d", err, w.size)
	}
	w = walker{field: "x", prefix: "x\t", size: maxResponse - 4}
	if err := w.emit("ab"); err == nil {
		t.Fatal("label not counted in the bound")
	}
	body := []byte(`{"a":"` + strings.Repeat("y", maxResponse/2) + `"}`)
	if _, _, err := pickAll(body, []string{"a"}); err != nil {
		t.Fatalf("one copy: %v", err)
	}
	if lines, _, err := pickAll(body, []string{"a", "a"}); err == nil || lines != nil {
		t.Fatalf("two copies exceed the bound: %v", err)
	}
}

func FuzzPickAll(f *testing.F) {
	f.Add([]byte(`[{"name":"a\tb"},{"name":"c\nd"}]`), "name", "0.name")
	f.Add([]byte(`{"a\tb":1,"e":[]}`), "e.x", "a")
	f.Fuzz(func(t *testing.T, body []byte, a, b string) {
		fields := []string{a, b}
		if checkFields(fields) != nil {
			return
		}
		lines, _, err := pickAll(body, fields)
		if err != nil {
			if lines != nil {
				t.Fatalf("lines with an error: %v", lines)
			}
			return
		}
		// Reference: the lines are those of pick for each path, labelled.
		var want []string
		for _, p := range fields {
			one, _, err := pick(body, p)
			if err != nil {
				t.Fatalf("pickAll accepted what pick refuses: %v", err)
			}
			for _, l := range one {
				if strings.ContainsAny(l, "\t\n\r") {
					t.Fatalf("value holds a separator: %q", l)
				}
				want = append(want, p+"\t"+l)
			}
		}
		if strings.Join(lines, "\n") != strings.Join(want, "\n") {
			t.Fatalf("got %q want %q", lines, want)
		}
	})
}
