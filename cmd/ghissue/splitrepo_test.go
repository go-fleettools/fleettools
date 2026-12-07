package main

import "testing"

func TestSplitRepoRefusesUnsafeParts(t *testing.T) {
	for _, s := range []string{
		"", "o", "o/", "/r", "o/r/x", "o/r?x=", "o/r#f", "o?/r", "o#/r", "o/r%2f", "o/r x", "o /r x",
		"./r", "o/.", "../r", "o/..", "o/r\nx", "o/r;", "o/r\\", "o/é", "o/r@", "o/r:",
	} {
		if o, r, err := splitRepo(s); err == nil {
			t.Errorf("splitRepo(%q) = %q, %q, nil; want an error", s, o, r)
		}
	}
}

func TestSplitRepoAcceptsNames(t *testing.T) {
	for _, c := range []struct{ in, o, r string }{
		{"go-fleettools/fleettools", "go-fleettools", "fleettools"},
		{"o/r.github.io", "o", "r.github.io"},
		{"my_org/my_repo", "my_org", "my_repo"},
		{" o/r ", "o", "r"},
		{"A1/b-2.c_3", "A1", "b-2.c_3"},
		{"o/.github", "o", ".github"},
		{"o/a..b", "o", "a..b"},
	} {
		o, r, err := splitRepo(c.in)
		if err != nil || o != c.o || r != c.r {
			t.Errorf("splitRepo(%q) = %q, %q, %v; want %q, %q", c.in, o, r, err, c.o, c.r)
		}
	}
}
