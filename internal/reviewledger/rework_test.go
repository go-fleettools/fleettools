// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package reviewledger

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Fix 5c: a URL printed twice, not next to itself, is one URL.
func TestCommentURLsDedupAll(t *testing.T) {
	a := "https://github.com/o/r/pull/7#issuecomment-1"
	b := "https://github.com/o/r/pull/7#issuecomment-2"
	for in, want := range map[string][]string{
		a + " " + b + " " + a:           {a, b},
		a + " " + a:                     {a},
		b + " " + a + " " + b + " " + a: {b, a},
		"none":                          nil,
	} {
		if got := CommentURLs(in); !slices.Equal(got, want) {
			t.Errorf("%q: got %v want %v", in, got, want)
		}
	}
}

// Fix 5a: a ledger past the bound is refused, not read short.
func TestLedgerOverTheBoundIsRefused(t *testing.T) {
	p := filepath.Join(t.TempDir(), "ledger.jsonl")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxLedger); err != nil {
		t.Fatal(err)
	}
	if _, bad, err := (Ledger{Path: p}).Read(); err != nil || bad != 1 {
		t.Fatalf("at the bound: bad=%d err=%v", bad, err)
	}
	if err := f.Truncate(maxLedger + 1); err != nil {
		t.Fatal(err)
	}
	f.Close()
	recs, _, err := Ledger{Path: p}.Read()
	if err == nil || !strings.Contains(err.Error(), "over") || recs != nil {
		t.Fatalf("over the bound: recs=%v err=%v", recs, err)
	}
}
