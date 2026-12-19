// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// FuzzJudge: the matcher takes whatever a model wrote. It must never panic, and
// what it returns must hold together: a refusal names a non-empty paragraph
// that is the last one of the text, and a waiver line with a reason always
// clears the reply. The corpus under testdata/fuzz is committed.
func FuzzJudge(f *testing.F) {
	for _, s := range positives {
		f.Add(s)
	}
	for _, s := range negatives {
		f.Add(s)
	}
	f.Add("issue, not PR: raison\n\nShall I file an issue?")
	f.Add("\xff\xfe open \xc3 an issue")
	f.Fuzz(func(t *testing.T, s string) {
		p, ok := judge(s)
		if !ok {
			if p != "" {
				t.Fatalf("no refusal but a paragraph %q", p)
			}
		} else {
			if strings.TrimSpace(p) == "" || strings.Contains(p, "\n\n") {
				t.Fatalf("refusal with paragraph %q", p)
			}
			if _, off := offer(p); !off {
				t.Fatalf("refused a paragraph that holds no offer: %q", p)
			}
		}
		// a waiver with a reason clears any reply, offer or not
		if _, refused := judge("issue, not PR: raison\n\n" + s); refused && utf8.ValidString(s) && !strings.Contains(s, "```") {
			// the waiver line is at the start of the judged tail unless the tail cut it
			if len(s) < maxJudged-100 {
				t.Fatalf("waiver ignored before %q", s)
			}
		}
	})
}
