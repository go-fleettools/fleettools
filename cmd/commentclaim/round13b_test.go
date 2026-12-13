package main

import (
	"strconv"
	"strings"
	"testing"
)

// Empty block comments after the last segment of a line are counted, not stored
// (CI run 49118878056 ran out of address space on 4 Mi of them); the text of the
// line stays what joining one segment each with a space gave.
func TestR13EmptyBlockCommentsOweOneSpaceEach(t *testing.T) {
	for _, c := range []struct{ src, want string }{
		{"/* x *//**//**/ /* y */\n", "1:x   y"},
		{"/**//**/ /* x */\n", "1:  x"},
		{"/* x *//**//**/\n", "1:x  "},
		{"/**/\n", "1:"},
		{"/* x */ // y\n/**/\n", "1:x y\n2:"},
		{"/* x *//**/\n/* y */\n", "1:x \n2:y"},
		{"/* a\n\n b */\n", "1:a\n2:\n3:b"},
	} {
		var got []string
		for _, b := range blocksOf("js", []byte(c.src)) {
			for _, s := range b.segs {
				got = append(got, strconv.Itoa(s.line)+":"+s.text)
			}
		}
		if g := strings.Join(got, "\n"); g != c.want {
			t.Errorf("%q: got %q, want %q", c.src, g, c.want)
		}
	}
}
