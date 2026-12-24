package main

import "testing"

// The run script exits 70 when it fails before the test reported a status: that
// is the documented "internal" status, not "no status received".
func TestRunScriptFailureIsStatus70(t *testing.T) {
	e := newEnv(t, behaviour{runStatus: 70, noMarker: true})

	code, err, _, _ := runEnv(t, e)
	wantFail(t, code, err, ExSoftware, "run script failed")
}

// A test that itself exits 70 and recorded it is the test's own status.
func TestTestExitingWith70IsItsOwn(t *testing.T) {
	e := newEnv(t, behaviour{runStatus: 70})

	code, err, _, errs := runEnv(t, e)
	if err != nil || code != 70 {
		t.Fatalf("code %d err %v", code, err)
	}

	if errs == "" {
		t.Fatal("the TEST status 70 is not named on stderr")
	}
}
