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

// A bare waiver word is not a command: no panic, nothing certain.
func TestReadPushOnlyAWaiverWord(t *testing.T) {
	defer func() {
		if p := recover(); p != nil {
			t.Fatalf("panicked: %v", p)
		}
	}()
	if _, certain, _ := readPush("BUDGETGATE_SKIP=fix", "/x"); certain {
		t.Error("a bare waiver word was read as a push")
	}
}

// Short and malformed lines are errors, asserted without a panic.
func TestPrePushParseShortLinesNoPanic(t *testing.T) {
	h := strings.Repeat("a", 40)
	for _, bad := range []string{"x\n", "x " + h + "\n", "x " + h + " y\n", "x " + h + " y z\n", "x zz y " + h + "\n"} {
		func() {
			defer func() {
				if p := recover(); p != nil {
					t.Errorf("%q panicked: %v", bad, p)
				}
			}()
			if _, err := parsePrePush(strings.NewReader(bad)); err == nil {
				t.Errorf("%q accepted", bad)
			}
		}()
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
