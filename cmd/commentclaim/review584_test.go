package main

import (
	"runtime"
	"strings"
	"testing"
)

// Review of PR #584, witness 1: a .gitattributes that marks a judged file as
// binary (or -diff) makes `git diff` print "Binary files ... differ" with no
// hunk, so the added claim is never seen and the push is judged clean. The
// README says a diff that could not be read is never a pass.
func TestReview584BinaryAttributeHidesTheDiff(t *testing.T) {
	r := newRepo(t)
	r.write("a.go", "package a\n")
	base := r.commit("base")
	r.write(".gitattributes", "*.go -diff\n")
	r.write("a.go", "package a\n// This always fails the build.\n")
	head := r.commit("c")
	fs, err := analyze(gitSource{r.dir, base, head})
	if err == nil && len(fs) == 0 {
		t.Fatal("a claim in a file git diffs as binary is judged clean (no finding, no error)")
	}
}

// Witness 2: "that" before "always" is a hedge for the tool, so the most
// ordinary promise of a guard is not read as a claim.
func TestReview584ThatAlwaysIsAPromise(t *testing.T) {
	for _, c := range []string{
		"The m == nil check is the guard that always refuses an unreadable hunk.",
		"This makes it impossible to push an unheld claim.",
	} {
		if _, rule := claimsOf(c); rule == "" {
			t.Errorf("no claim read in %q", c)
		}
	}
}

// Witness 3: several comments on one line are merged with `last.text += ...`,
// which copies the growing string on every segment: quadratic bytes. A
// one-line file (minified JS, generated code) under the 16 MiB bound holds
// millions of segments. Bytes allocated are exact under load.
func TestReview584OneLineOfCommentsIsQuadratic(t *testing.T) {
	alloc := func(n int) uint64 {
		src := []byte(strings.Repeat("/*x*/", n))
		var a, b runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&a)
		blocksOf("c", src)
		runtime.ReadMemStats(&b)
		return b.TotalAlloc - a.TotalAlloc
	}
	small, large := alloc(1<<12), alloc(1<<14)
	if ratio := float64(large) / float64(small); ratio > 8 {
		t.Fatalf("4x the segments allocated %.1fx the bytes (%d -> %d): quadratic", ratio, small, large)
	}
}

// Witness 4: HasTest accepts any line of any test file where the name follows
// "test", "it", "func"... and a non-word byte. A TODO that merely mentions a
// test which does not exist holds the claim.
func TestReview584HolderSatisfiedByAMention(t *testing.T) {
	r := newRepo(t)
	r.write("a.go", "package a\n")
	base := r.commit("base")
	r.write("a.go", "package a\n// This always fails the build, held by TestGhost.\n")
	r.write("a_test.go", "package a\n\n// TODO: write a test TestGhost.\n")
	head := r.commit("c")
	fs, err := analyze(gitSource{r.dir, base, head})
	if err != nil {
		t.Fatal(err)
	}
	if len(fs) == 0 {
		t.Fatal("a test that does not exist, only mentioned in a comment, holds the claim")
	}
}

// Witness 5: one Held-by trailer naming any existing test holds every claim in
// every file of the push, though the help says no marker skips a comment.
func TestReview584OneTrailerHoldsEveryClaim(t *testing.T) {
	r := newRepo(t)
	r.write("a.go", "package a\n")
	r.write("a_test.go", "package a\n\nfunc TestUnrelated(t *testing.T) {}\n")
	base := r.commit("base")
	r.write("a.go", "package a\n// This always fails the build.\n")
	r.write("b.go", "package a\n// There is no escape from this check.\n")
	head := r.commit("c\n\nHeld-by: TestUnrelated\n")
	fs, err := analyze(gitSource{r.dir, base, head})
	if err != nil {
		t.Fatal(err)
	}
	if len(fs) == 0 {
		t.Fatal("one trailer naming an unrelated test held two unrelated claims in two files")
	}
}

// Witness 6: an apostrophe earlier on a # line opens a "quote" to the end of
// the line, so the comment after it is not lexed.
func TestReview584ApostropheHidesHashComment(t *testing.T) {
	bs := blocksOf("hash", []byte("run: echo it's done # this always fails the build\n"))
	if len(bs) == 0 {
		t.Fatal("the # comment after an apostrophe is not read")
	}
}
