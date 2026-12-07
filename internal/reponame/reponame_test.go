package reponame

import "testing"

func TestSplitAccepts(t *testing.T) {
	for _, c := range []struct{ in, o, r string }{
		{"go-tex/engine", "go-tex", "engine"},
		{"  go-tex/engine\n", "go-tex", "engine"},
		{"A_b.c-1/Z.9_x-", "A_b.c-1", "Z.9_x-"},
		{"o/.github", "o", ".github"},
		{"o/a...b", "o", "a...b"},
		{"0/9", "0", "9"},
		{"a/z", "a", "z"},
		{"A/Z", "A", "Z"},
	} {
		o, r, err := Split(c.in)
		if err != nil || o != c.o || r != c.r {
			t.Errorf("Split(%q) = %q, %q, %v; want %q, %q", c.in, o, r, err, c.o, c.r)
		}
	}
}

func TestSplitRefuses(t *testing.T) {
	for _, s := range []string{
		"", "noslash", "/", "o/", "/r", "a/b/c", "o/r/",
		".", "./r", "o/.", "..", "../r", "o/..",
		"o/r?x=", "o/r#", "o/r%2f", "o /r", "o/r s", "o/r\x00", "o\n/r",
		"o@/r", "o/r:", "o/ré", "é/r", "o/r[", "o/r`", "o/r{", "o/r~", "o/r/",
		"/" + "a", "o\\r", "@/r", "o/r@", "o\t/r", "o/r\x7f",
	} {
		if o, r, err := Split(s); err == nil {
			t.Errorf("Split(%q) = %q, %q, nil; want an error", s, o, r)
		}
	}
}
