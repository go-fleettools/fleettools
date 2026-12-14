package main

import "testing"

// linesOf ends on the more of strings.Cut; its own bound is len(src)+1 lines, so
// a walk that lost that end would read extra empty lines and stop.
func TestR15LinesOfCount(t *testing.T) {
	for _, c := range []struct {
		src  string
		want int
	}{{"", 1}, {"a", 1}, {"\n", 2}, {"\n\n", 3}, {"a\nb", 2}, {"a\r\nb\r\n", 3}} {
		got := 0
		for range linesOf([]byte(c.src)) {
			got++
		}
		if got != c.want {
			t.Errorf("linesOf(%q): %d lines, want %d", c.src, got, c.want)
		}
	}
}
