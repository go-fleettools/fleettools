package main

import "testing"

// A record cut short must be refused by the parser itself: real git never prints
// one, so only a direct call reaches the odd count.
func TestRawTokensPairUp(t *testing.T) {
	for _, c := range []struct {
		name   string
		list   string
		tokens int
		paired bool
	}{
		{"empty", "", 0, true},
		{"one record", ":100644 100644 a b M\x00x.go\x00", 2, true},
		{"two records", ":100644 100644 a b M\x00x.go\x00:100644 100644 a b M\x00y.go\x00", 4, true},
		{"a path without its metadata", "x.go\x00", 1, false},
		{"a metadata token without its path", ":100644 100644 a b M\x00x.go\x00:100644 100644 a b M\x00", 3, false},
	} {
		toks, ok := rawTokens(c.list)
		if len(toks) != c.tokens || ok != c.paired {
			t.Errorf("%s: got %d tokens, paired %v; want %d, %v", c.name, len(toks), ok, c.tokens, c.paired)
		}
	}
}

// A list of records that does not pair up is touched, even when every complete
// record in it is harmless: the dangling token is a record cut short.
func TestRecordsTouchRefusesAnOddList(t *testing.T) {
	dir := newClone(t, false)
	head := git(t, dir, "rev-parse", "HEAD")
	harmless := ":100644 100644 a b M\x00notes.md\x00"
	if recordsTouch(dir, head, harmless) {
		t.Fatal("a complete record of a prose file: want false")
	}
	if !recordsTouch(dir, head, harmless+":100644 100644 a b M\x00") {
		t.Error("a harmless record then a metadata token with no path: want true")
	}
	if !recordsTouch(dir, head, harmless+"stray\x00") {
		t.Error("a harmless record then a lone path: want true")
	}
}

// mayIncludeDocs answers yes on a match, yes on every failure of the search, and no
// only when the search ran and found nothing.
func TestMayIncludeDocsOnEveryPath(t *testing.T) {
	dir := newClone(t, false)
	write(t, dir, "a.go", "package a\n\nvar X = 1\n")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "plain")
	plain := git(t, dir, "rev-parse", "HEAD")
	write(t, dir, "a.go", "package a\n\n/*\n#include <stdio.h>\n*/\nimport \"C\"\n")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "cgo")
	cgo := git(t, dir, "rev-parse", "HEAD")

	if mayIncludeDocs(dir, plain) {
		t.Error("a tree with no #include and no #cgo: want false (git grep exit 1)")
	}
	if !mayIncludeDocs(dir, cgo) {
		t.Error("a tree with an #include: want true (a match, err == nil)")
	}
	if !mayIncludeDocs(dir, "0123456789012345678901234567890123456789") {
		t.Error("a revision git cannot search: want true (a failure other than exit 1)")
	}
	if !mayIncludeDocs(t.TempDir(), "HEAD") {
		t.Error("a directory that is no repository: want true")
	}
}
