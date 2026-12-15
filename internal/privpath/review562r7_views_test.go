package privpath

import "testing"

// views returns the text alone when its view is identical: a duplicate would
// make every per-account count that walks the views count the same hit twice.
func TestR7ViewsDoesNotRepeatAnIdenticalView(t *testing.T) {
	for _, plain := range []string{"", "plain words only", "a/b/c"} {
		got := views(plain)
		if len(got) != 1 || got[0] != plain {
			t.Errorf("views(%q) = %q, want exactly the text", plain, got)
		}
	}
	text := "a&#x2f;b"
	got := views(text)
	if len(got) != 2 || got[0] != text || got[1] == text {
		t.Errorf("views(%q) = %q, want the text then a different view", text, got)
	}
}
