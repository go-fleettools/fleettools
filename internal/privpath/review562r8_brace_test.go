package privpath

import (
	"strings"
	"testing"
)

// #581: a brace list `{a,b}` after a home prefix names several accounts. Every one
// of them goes, and what is left is not a half-written list.
func TestR8BraceListHuntsEveryAccount(t *testing.T) {
	cases := []struct{ in, want string }{
		{"ls /Users/{alicia,bob}/x", "ls ~/x"},
		{"ls /home/{alicia,bob}", "ls ~"},
		{"ls /Users/{alicia,bob,carol}/x/y", "ls ~/x/y"},
		{"ls /home/{alicia,bob,carol}/x", "ls ~/x"},
		{"ls /Users/{alicia}/x", "ls ~/x"},
		{"ls /Users/alicia,bob}/x", "ls ~/x"},
		{"see /Users/{alicia,bob}/x and /home/{dora,eric}/y", "see ~/x and ~/y"},
	}
	old := mapLimit
	defer func() { mapLimit = old }()
	for _, limit := range []int{8, 1 << 18} {
		mapLimit = limit
		for _, c := range cases {
			got := Rewrite(c.in, nil, Env{}).Text
			if got != c.want {
				t.Errorf("mapLimit %d: Rewrite(%q) = %q, want %q", limit, c.in, got, c.want)
			}
			low := strings.ToLower(got)
			for _, n := range []string{"alicia", "bob", "carol", "dora", "eric"} {
				if strings.Contains(low, n) {
					t.Errorf("mapLimit %d: Rewrite(%q) = %q still holds %q", limit, c.in, got, n)
				}
			}
			if strings.ContainsAny(got, "{},") {
				t.Errorf("mapLimit %d: Rewrite(%q) = %q is mangled", limit, c.in, got)
			}
			if len(ScanKnown(c.in, nil)) == 0 {
				t.Errorf("mapLimit %d: the gate finds nothing in %q", limit, c.in)
			}
		}
	}
}

// A brace that holds no account list is not one: the text stays as it was.
func TestR8BraceWithoutPathIsUntouched(t *testing.T) {
	for _, in := range []string{"echo {alicia,bob} and /tmp/x", "/Users/{ }/x", "x := map{a, b}"} {
		if got := Rewrite(in, nil, Env{}).Text; got != in {
			t.Errorf("Rewrite(%q) = %q, want it unchanged", in, got)
		}
	}
}
