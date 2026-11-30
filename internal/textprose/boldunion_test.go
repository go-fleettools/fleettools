package textprose

import (
	"reflect"
	"testing"
)

func TestBoldMergeOnlyAtTheClosingDot(t *testing.T) {
	for _, tc := range []struct {
		name, in string
		want     []string
	}{
		{"dot closing the span merges", "**Budget Claude à 73 %.** À ce rythme, épuisé.",
			[]string{"**Budget Claude à 73 %.** À ce rythme, épuisé."}},
		{"underscores too", "__Budget Claude à 73 %.__ À ce rythme.",
			[]string{"__Budget Claude à 73 %.__ À ce rythme."}},
		{"dot inside the span splits", "**Weekly limit reached. I will rerun the sweep.**",
			[]string{"**Weekly limit reached.", "I will rerun the sweep.**"}},
		{"an unclosed ** merges nothing", "It holds 2**20 rows. Then more.",
			[]string{"It holds 2**20 rows.", "Then more."}},
		{"a dot before a lone marker is not a closer", "**Bold.* Then more.",
			[]string{"**Bold.", "* Then more."}},
	} {
		got := SentencesStrict(tc.in)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestReadingsAreStrictLinesAndTheirFlatVersions(t *testing.T) {
	in := "**Limit hit.** Then GitHub\nfoo bar."
	got := Readings(in)
	if len(got) != 4 {
		t.Fatalf("%d readings, want 4", len(got))
	}
	want := [][]string{
		SentencesStrict(in),
		SentencesLines(in),
		split(softWrap([]rune(in)), false),
		split([]rune(in), false),
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Readings = %q, want %q", got, want)
	}
	if reflect.DeepEqual(got[0], got[2]) {
		t.Errorf("merged and flat readings must differ here: %q", got[0])
	}
	if len(got[0]) != 1 || len(got[2]) != 2 {
		t.Errorf("merged %q, flat %q", got[0], got[2])
	}
}
