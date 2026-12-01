package main

import (
	"reflect"
	"strings"
	"testing"
)

// splitQuoted answers what cmd/go's quoted.Split answers, on both sides of each
// guard: empty and blank input, a word ending the input, a quote ending it.
func TestSplitQuoted(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want []string
		err  string
	}{
		{"", nil, ""},
		{"   \t\n", nil, ""},
		{"-a", []string{"-a"}, ""},
		{"-a ", []string{"-a"}, ""},
		{" -a  -b\t-c", []string{"-a", "-b", "-c"}, ""},
		{`"-modfile=x"`, []string{"-modfile=x"}, ""},
		{`"-modfile=x" `, []string{"-modfile=x"}, ""},
		{`'a b' c`, []string{"a b", "c"}, ""},
		{`""`, []string{""}, ""},
		{`"a"'b'`, []string{"a", "b"}, ""},
		{`"a`, nil, `unterminated " string`},
		{`'`, nil, `unterminated ' string`},
		{`-a "`, nil, `unterminated " string`},
	} {
		got, err := splitQuoted(tc.in)
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) || got != nil {
				t.Errorf("%q: got %q, %v; want error %q", tc.in, got, err, tc.err)
			}
			continue
		}
		if err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%q: got %q, %v; want %q", tc.in, got, err, tc.want)
		}
	}
}
