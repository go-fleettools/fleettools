package privpath

import (
	"strings"
	"testing"
	"time"
)

// Review of #562 at 3e919d9 (opus, round 2). Each test FAILS on that head.

// R2-1. Identities claims to return "UNC hosts and UNC share names"
// (privpath.go:317-320), and the PR says the re-scan holds "accounts, UNC host,
// UNC share". uncPath has no capture group for the host, and parts[0] of
// m[2] is always "" (m[2] starts with a backslash), so the host is never an
// identity: Rewrite leaves it bare in the prose, and the re-scan cannot see it.
func TestReview562R2UNCHostIsAnIdentity(t *testing.T) {
	const text = `copied from \\FILESERVER\share\thesis\main.tex` + "\nask the admins of FILESERVER\n"
	ids := Identities(text)
	found := false
	for _, n := range ids {
		if n == "FILESERVER" {
			found = true
		}
	}
	if !found {
		t.Errorf("Identities(%q) = %v: the UNC host is missing", text, ids)
	}
	if res := Rewrite(text, nil, Env{}); strings.Contains(res.Text, "FILESERVER") {
		t.Errorf("the UNC host survives the rewrite:\n%s", res.Text)
	}
}

// R2-2. normalizeRemote's rule is "a dotted host is public" (clone.go:215).
// A LAN name with a dot and a private IP address are dotted too, and both are
// written into the text as a "public module path".
func TestReview562R2DottedPrivateRemoteIsNotPublic(t *testing.T) {
	for _, u := range []string{
		"alicia-nas.local:git/thesis.git",
		"ssh://git@192.168.1.10/alicia/thesis.git",
		"git@nas.home.arpa:thesis.git",
	} {
		if got := normalizeRemote(u); got != "" {
			t.Errorf("normalizeRemote(%q) = %q: a private host becomes the public module path", u, got)
		}
	}
}

func minDuration(f func()) time.Duration {
	best := time.Duration(1<<62 - 1)
	for i := 0; i < 3; i++ {
		t0 := time.Now()
		f()
		if d := time.Since(t0); d < best {
			best = d
		}
	}
	return best
}

// R2-3. The PR says the name pass is "one linear Aho-Corasick pass". find walks
// the whole dict chain at every byte (names.go:120), so with K names that are
// suffixes of one another the cost is bytes x K. Here the input grows by ~5 %
// while K grows 16x. Ratio only: the host load was ~60, absolute times mean
// nothing.
func TestReview562R2NamePassIsLinearInTheInput(t *testing.T) {
	build := func(k int) string {
		var b strings.Builder
		for j := 3; j < 3+k; j++ {
			b.WriteString("/Users/" + strings.Repeat("b", j) + "/x\n")
		}
		b.WriteString(strings.Repeat("b", 1<<18))
		return b.String()
	}
	small, large := build(25), build(200)
	ts := minDuration(func() { Rewrite(small, nil, Env{}) })
	tl := minDuration(func() { Rewrite(large, nil, Env{}) })
	ratio := float64(tl) / float64(ts)
	t.Logf("input %d -> %d bytes (x%.2f), time x%.1f", len(small), len(large), float64(len(large))/float64(len(small)), ratio)
	if ratio > 4 {
		t.Errorf("time x%.1f for input x%.2f: the name pass is not linear in the input", ratio, float64(len(large))/float64(len(small)))
	}
}

// R2-4. The re-scan that --fix and export run (ScanKnown) is not "names x
// lines" as the PR states: inPath (privpath.go:449) runs two regexes over the
// WHOLE line for every occurrence of a name, so one line with n occurrences
// costs n x line length. Pre-existing in Scan; this PR makes it the gate of
// every --fix and export. 4x the input, expected ~4x, measured ~16x.
func TestReview562R2RescanIsNotQuadraticInALine(t *testing.T) {
	build := func(n int) string {
		return "/Users/alicia/x\n" + strings.Repeat("alicia ", n) + "\n"
	}
	// 8000 occurrences (a 56 KB line) took ~100 s per ScanKnown at load 60.
	//
	// Round 5 (O4): this was timed, and the stable sorts of the hits (n log^2 n)
	// put the ratio at ~5.8 of a limit of 8, so a loaded host flipped it. The cost
	// is counted in ALLOCATIONS now, which are exact under load: linear is x4,
	// quadratic would be x16.
	small, large := build(500), build(2000)
	as := testing.AllocsPerRun(3, func() { ScanKnown(small, []string{"alicia"}) })
	al := testing.AllocsPerRun(3, func() { ScanKnown(large, []string{"alicia"}) })
	ratio := al / as
	t.Logf("input x4, allocations x%.1f", ratio)
	if ratio > 6 {
		t.Errorf("allocations x%.1f for input x4: the re-scan is superlinear in the length of a line", ratio)
	}
}
