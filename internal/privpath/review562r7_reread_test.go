package privpath

import "testing"

// A line too long to map is read through its view: a hit makes the view stand
// for the line; no hit leaves the line as it was; a short line keeps its raw
// spelling outside the hit.
func TestR7RereadLineLongAndShort(t *testing.T) {
	hit := "/Users/a&#108;icia/x &lt;b&gt;"
	miss := "AT&amp;T &lt;b&gt; and more text"

	old := mapLimit
	defer func() { mapLimit = old }()

	mapLimit = 8
	if got, want := rereadLine(hit, nil), normView(hit); got != want {
		t.Errorf("long line with a hit: %q, want its view %q", got, want)
	}
	if got := rereadLine(miss, nil); got != miss {
		t.Errorf("long line without a hit changed: %q", got)
	}

	mapLimit = 1 << 18
	got := rereadLine(hit, nil)
	if got == normView(hit) || got == hit {
		t.Errorf("short line with a hit: %q, want only the hit respelled (view %q)", got, normView(hit))
	}
	if got := rereadLine(miss, nil); got != miss {
		t.Errorf("short line without a hit changed: %q", got)
	}
}

// splice with no span is the identity: rereadLine relies on it.
func TestR7SpliceWithoutSpansIsTheLine(t *testing.T) {
	for _, line := range []string{"", "plain", "a&#108;b &lt;c&gt;"} {
		if got := viewMap(line).splice(line, nil); got != line {
			t.Errorf("splice(%q, nil) = %q", line, got)
		}
	}
}
