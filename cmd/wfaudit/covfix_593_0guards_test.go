package main

import "testing"

// The guards below stop an index of -1, or one past the end, reaching a slice.
// Without them the code panics; a panic is luck, not an assertion, so each case
// recovers and names the value the guard must return.
func guardCase(t *testing.T, name string, f func() any, want any) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("%s: panicked (%v), the guard must return %v", name, r, want)
		}
	}()
	if got := f(); got != want {
		t.Errorf("%s: got %v, want %v", name, got, want)
	}
}

func lwordsWhy(s string) any {
	_, why := lwords(s)
	return why
}

func TestUnclosedConstructsAreRefused593r8(t *testing.T) {
	guardCase(t, "scanDouble $( not closed", func() any { j, dyn := scanDouble("$(abc", 0); return [2]any{j, dyn} }, [2]any{-1, true})
	guardCase(t, "single quote", func() any { return lwordsWhy("echo 'abc") }, "a quote that does not close")
	guardCase(t, "double quote", func() any { return lwordsWhy(`echo "abc`) }, "a quote that does not close")
	guardCase(t, "$( not closed", func() any { return lwordsWhy("echo $(abc") }, "a $( ) that does not close")
	guardCase(t, "<( not closed", func() any { return lwordsWhy("cat <(abc") }, "a <( ) that does not close")
	guardCase(t, "grep -e without a value", func() any {
		cw, _ := lwords("grep -e")
		_, _, _, why := filterShape(cw)
		return why
	}, "grep -e has no pattern")
	for _, s := range []string{"[", "[ 1 -eq 1", "[[ 1 -eq 1"} {
		guardCase(t, "cut test "+s, func() any {
			cw, _ := lwords(s)
			return cmpShape(cw)
		}, "the gate holds a "+map[string]string{"[": "[", "[ 1 -eq 1": "[", "[[ 1 -eq 1": "[["}[s]+" test cut by && or ||, so a primary of it is not checked")
	}
}

func TestSedProgramEndsAndUnclosed593r8(t *testing.T) {
	for _, p := range []string{"", "1", "/x/", "$", "1,3"} {
		guardCase(t, "sed address alone "+p, func() any { return sedProgramWhy(p) }, "")
	}
	for _, c := range []struct{ p, want string }{
		{"/abc", "a text that does not close"},
		{"s/a", "a text that does not close"},
		{"s/a/b", "a text that does not close"},
		{"y/a", "a text that does not close"},
	} {
		guardCase(t, "sed "+c.p, func() any { return sedProgramWhy(c.p) }, c.want)
	}
}

// A command word that is quoted cannot be read as the command it names: the
// checks refuse it by the reason of cmdWords, and never index an empty slice.
func TestQuotedCommandWordRefused593r8(t *testing.T) {
	guardCase(t, "quoted awk", func() any {
		return sideEffect(rawSegments(`echo 1 | Y='a' awk '{ if ($1+0 < 100) exit 1 }'`))
	}, "a awk the check cannot read: the command word cannot be read")
	guardCase(t, "quoted [", func() any {
		return foreignCheck(rawSegments(`Y="a b" [ 1 -eq 1 ]`), map[string]bool{})
	}, "the gate holds a [ test the check cannot read (the command word cannot be read)")
	guardCase(t, "quoted grep", func() any {
		return foreignCheck(rawSegments(`echo 1 | Y="a b" grep -q 1`), map[string]bool{})
	}, "the gate holds a grep the check cannot read (the command word cannot be read): Y=\"a b\" grep -q 1")
}
