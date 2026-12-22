package privpath

import (
	"strings"
	"testing"
)

func TestPrivateHostClassification(t *testing.T) {
	for host, want := range map[string]bool{
		"github.com":       false,
		"git.sr.ht":        false,
		"8.8.8.8":          false,
		"nas":              true,
		"alicia-nas.local": true,
		"NAS.LAN":          true,
		"git.internal":     true,
		"git.intranet":     true,
		"git.private":      true,
		"git.corp":         true,
		"git.home":         true,
		"nas.home.arpa":    true,
		"box.localdomain":  true,
		"x.localhost":      true,
		"192.168.1.10":     true,
		"10.0.0.1":         true,
		"172.16.4.4":       true,
		"127.0.0.1":        true,
		"169.254.1.1":      true,
		"100.64.0.1":       true,
		"100.127.255.255":  true,
		"100.128.0.1":      false,
		"0.0.0.0":          true,
		"1.2":              true,
		"1.2.3.999":        true,
	} {
		if got := privateHost(host); got != want {
			t.Errorf("privateHost(%q) = %v, want %v", host, got, want)
		}
	}
}

func TestNormalizeRemoteKeepsAPublicHost(t *testing.T) {
	if got := normalizeRemote("git@github.com:o/r.git"); got != "github.com/o/r" {
		t.Errorf("got %q", got)
	}
}

// The selection is leftmost-longest on the ORIGINAL text: `cd` starts after the
// end of `xab`, so it is replaced even though `abcd` (which overlaps `xab`) is
// the longer match ending at the same byte.
func TestNameSetLeftmostLongest(t *testing.T) {
	s := newNameSet([]string{"abcd", "cd", "xab"})
	var got []string
	text := "xabcd abcd"
	for _, h := range s.find(text) {
		got = append(got, text[h.start:h.end])
	}
	if strings.Join(got, ",") != "xab,cd,abcd" {
		t.Errorf("got %v", got)
	}
	if hits := newNameSet(nil).find("anything"); len(hits) != 0 {
		t.Errorf("an empty set found %v", hits)
	}
}

func TestUNCHostAndShareAreBothPrivateButNotTheDocument(t *testing.T) {
	const text = `see \\FILESERVER\thesis$\book\main.tex and FILESERVER, thesis, book`
	ids := Identities(text)
	if strings.Join(ids, ",") != "FILESERVER,thesis" {
		t.Errorf("Identities = %v", ids)
	}
	got := Rewrite(text, nil, Env{}).Text
	if strings.Contains(got, "FILESERVER") || strings.Contains(got, "thesis") || !strings.Contains(got, "book") {
		t.Errorf("rewrite: %s", got)
	}
}

// A finding on a line is not reported inside a path, however many names it has.
func TestScanKnownSkipsNamesInsidePathsOnTheLine(t *testing.T) {
	line := `/Users/alicia/x alicia \\SRV\alicia\d\f.txt alicia ` + "/home/alicia/y"
	fs := ScanKnown(line, []string{"alicia"})
	n := 0
	for _, f := range fs {
		if f.Kind == "account name" || f.Kind == "name" {
			n++
		}
	}
	if n != 2 {
		t.Errorf("%d bare findings, want 2 (the two outside a path): %v", n, fs)
	}
}

func TestInSpansOverlap(t *testing.T) {
	spans := [][2]int{{0, 10}, {2, 4}, {12, 14}}
	reach := spanReach(spans)
	for i, want := range map[int]bool{0: true, 3: true, 9: true, 10: false, 11: false, 12: true, 13: true, 14: false} {
		if got := inSpans(reach, spans, i); got != want {
			t.Errorf("inSpans(%d) = %v, want %v", i, got, want)
		}
	}
	if inSpans(nil, nil, 0) {
		t.Error("no spans, in a span")
	}
}
