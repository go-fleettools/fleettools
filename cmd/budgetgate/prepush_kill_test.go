package main

import (
	"errors"
	"strings"
	"testing"
	"testing/iotest"
)

// A read error on the pushed refs is an error, not an empty push.
func TestPrePushParseReadError(t *testing.T) {
	us, err := parsePrePush(iotest.ErrReader(errors.New("pipe broke")))
	if err == nil || !strings.Contains(err.Error(), "could not read the pushed refs") || len(us) != 0 {
		t.Fatalf("%v %v", us, err)
	}
}

// The waiver word is judged like every other word: a shell metacharacter in
// the reason makes the command not simple.
func TestSimpleWordsSkipWordMustBePlain(t *testing.T) {
	for _, c := range []string{
		"BUDGETGATE_SKIP=a$b gitpush",
		"BUDGETGATE_SKIP=a`b` gitpush",
		"BUDGETGATE_SKIP=a;b gitpush",
	} {
		if w, ok := simpleWords(c); ok {
			t.Errorf("%q read as simple: %v", c, w)
		}
	}
	if w, ok := simpleWords("BUDGETGATE_SKIP=fix gitpush origin main"); !ok || len(w) != 4 {
		t.Errorf("plain waiver: %v %v", w, ok)
	}
}
