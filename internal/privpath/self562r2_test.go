package privpath

import (
	"runtime"
	"testing"
)

// Self and SelfNames read $HOME on unix; the three states must stay apart.
func TestSelfStatesFromHome(t *testing.T) {
	if runtime.GOOS == "windows" || runtime.GOOS == "plan9" {
		t.Skip("HOME is not the home directory here")
	}
	cases := []struct {
		home    string
		name    string
		generic bool
		names   []string
	}{
		{"", "", false, nil},
		{"/", "", false, nil},
		{".", "", false, nil},
		{"/home/runner", "runner", true, nil},
		{"/home/alicia", "alicia", false, []string{"alicia"}},
	}
	for _, c := range cases {
		t.Setenv("HOME", c.home)
		name, generic := Self()
		if name != c.name || generic != c.generic {
			t.Errorf("HOME=%q: Self = %q,%v, want %q,%v", c.home, name, generic, c.name, c.generic)
		}
		got := SelfNames()
		if len(got) != len(c.names) || (len(got) == 1 && got[0] != c.names[0]) {
			t.Errorf("HOME=%q: SelfNames = %v, want %v", c.home, got, c.names)
		}
	}
}

// Findings come out in reading order even though the path pass and the name
// pass append them separately.
func TestScanKnownFindingsAreInReadingOrder(t *testing.T) {
	text := "a long first line that names zorbulon on its own, far from the left edge\n" +
		"/Users/zorbulon/p\n" +
		"zorbulon again\n"
	fs := ScanKnown(text, []string{"zorbulon"})
	if len(fs) < 3 {
		t.Fatalf("want at least 3 findings, got %d: %v", len(fs), fs)
	}
	for i := 1; i < len(fs); i++ {
		a, b := fs[i-1], fs[i]
		if a.Line > b.Line || (a.Line == b.Line && a.Col > b.Col) {
			t.Errorf("findings out of order at %d: %+v then %+v", i, a, b)
		}
	}
}
