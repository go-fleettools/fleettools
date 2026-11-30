package textprose

import (
	"reflect"
	"testing"
)

// A dot inside an unclosed ** or __ span does not end the sentence.
func TestSentencesStrictDotInsideEmphasis(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"**a 15h.** À ce rythme.", []string{"**a 15h.** À ce rythme."}},
		{"__a 15h.__ À ce rythme.", []string{"__a 15h.__ À ce rythme."}},
		{"**a** 15h. À ce rythme.", []string{"**a** 15h.", "À ce rythme."}},
		{"**a** b. __c__ d. E.", []string{"**a** b. __c__ d.", "E."}},
		{"**a! b. C", []string{"**a!", "b.", "C"}},
		{"**a\n\nb. C", []string{"**a", "b.", "C"}},
		{"*a. B", []string{"*a.", "B"}},
		{"**x***. B. C", []string{"**x***.", "B.", "C"}},
		{"***x*** a. B", []string{"***x*** a.", "B"}},
	}
	for _, c := range cases {
		if got := SentencesStrict(c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q: %q, want %q", c.in, got, c.want)
		}
	}
}
