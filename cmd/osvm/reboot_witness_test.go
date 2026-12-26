package main

import (
	"bytes"
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/servers"
)

// atLeast251 reports whether a Nova microversion header ("2.51" or "compute 2.51")
// is 2.51 or later.
func atLeast251(h string) bool {
	h = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(h), "compute"))
	maj, min, ok := strings.Cut(h, ".")
	a, e1 := strconv.Atoi(maj)
	b, e2 := strconv.Atoi(min)
	return ok && e1 == nil && e2 == nil && (a > 2 || (a == 2 && b >= 51))
}

// Nova keeps showing ERROR while it reboots an ERROR server: the wait polls
// until the instance action succeeds and the server is ACTIVE.
func TestRebootOfAnErrorServerWaitsForTheAction(t *testing.T) {
	f := newFake(t)
	f.serversBody = srvWith("ERROR", "f1")
	f.rebootStatus = "ERROR"
	f.actionResult = "Success"
	out, err := run(waitArgs("--hard", "--allow-status=ERROR")...)
	if err != nil || !strings.Contains(out, "rebooted: vm is ACTIVE") {
		t.Fatalf("%v\n%s", err, out)
	}
	if n := f.callCount("GET /compute/v2.1/servers/s1"); n < 3 {
		t.Errorf("only %d status reads", n)
	}
}

// An ERROR server that stays ERROR after its action finished, or whose action
// failed, fails the wait; one whose action never finishes times out.
func TestRebootOfAnErrorServerFails(t *testing.T) {
	for name, tc := range map[string]struct{ result, want string }{
		"success but still ERROR": {"Success", "status ERROR after the reboot"},
		"action error":            {"Error", "failed"},
		"action unreadable":       {"", "timeout after"},
	} {
		f := newFake(t)
		f.serversBody = srvWith("ERROR", "f1")
		f.srvStatus = "ERROR"
		f.rebootHidden = true
		f.actionResult = tc.result
		_, err := run(waitArgs("--hard", "--allow-status=ERROR", "--timeout=300ms")...)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
	}
}

// A server that started away from ACTIVE (SHUTOFF) is not witnessed by its own
// status, only by the action.
func TestRebootOfAShutoffServerNeedsTheAction(t *testing.T) {
	f := newFake(t)
	f.serversBody = srvWith("SHUTOFF", "f1")
	f.srvStatus = "SHUTOFF"
	_, err := run(waitArgs("--hard", "--allow-status=SHUTOFF", "--timeout=300ms")...)
	if err == nil || !strings.Contains(err.Error(), "timeout after") {
		t.Fatalf("err = %v", err)
	}
}

// The events of an instance action need microversion 2.51: the fake answers no
// action below it, so a client that stops sending the header never gets a witness.
func TestRebootActionIsReadAtMicroversion251(t *testing.T) {
	for h, want := range map[string]bool{"2.51": true, "compute 2.51": true, "2.50": false, "": false, "3.0": true, "2.9": false} {
		if atLeast251(h) != want {
			t.Errorf("atLeast251(%q) != %v", h, want)
		}
	}
	f := newFake(t)
	f.serversBody = srvWith("ACTIVE", "f1")
	f.rebootHidden = true
	f.actionResult = "Success"
	if _, err := run(waitArgs()...); err != nil {
		t.Fatalf("with the pin: %v", err)
	}
}

// The older X-Compute-Request-Id header names the request when the other is absent.
func TestRebootRequestIDFromComputeHeader(t *testing.T) {
	f := newFake(t)
	f.serversBody = srvWith("ACTIVE", "f1")
	f.rebootHidden = true
	f.actionResult = "Success"
	f.computeReqID = true
	out, err := run(waitArgs()...)
	if err != nil || !strings.Contains(out, "request=req-reboot1") {
		t.Fatalf("%v\n%s", err, out)
	}
}

// Nova sets ACTIVE and only then finishes the event: an ERROR status read next to
// an already successful action is re-read once before the wait fails.
func TestRebootErrorReadRacingTheActionIsReread(t *testing.T) {
	f := newFake(t)
	f.serversBody = srvWith("ERROR", "f1")
	f.rebootStatus = "ERROR"
	f.actionEarly = true
	f.rebootReads = 1
	f.actionResult = "Success"
	out, err := run(waitArgs("--hard", "--allow-status=ERROR")...)
	if err != nil || !strings.Contains(out, "rebooted: vm is ACTIVE") {
		t.Fatalf("%v\n%s", err, out)
	}
}

// The re-read allowance is for an ERROR read ADJACENT to a successful action: a
// read that is not ERROR in between (REBOOT) gives the next ERROR read its own
// allowance. ERROR, REBOOT, ERROR, ACTIVE must end in success, not in a failure
// on the second ERROR.
func TestRebootErrorRereadIsResetByANonErrorRead(t *testing.T) {
	f := newFake(t)
	f.serversBody = srvWith("ERROR", "f1")
	f.rebootHidden = true
	f.actionResult = "Success"
	f.statusSeq = []string{"ERROR", "REBOOT", "ERROR", "ACTIVE"}
	out, err := run(waitArgs("--hard", "--allow-status=ERROR")...)
	if err != nil || !strings.Contains(out, "rebooted: vm is ACTIVE") {
		t.Fatalf("%v\n%s", err, out)
	}
}

// Without --wait the status of the server is never read, whatever its status.
func TestRebootWithoutWaitReadsNoStatus(t *testing.T) {
	f := newFake(t)
	f.serversBody = srvWith("SHUTOFF", "f1")
	if _, err := run(append(append([]string{}, rebootArgs...), "--hard", "--confirm", "--allow-status=SHUTOFF")...); err != nil {
		t.Fatal(err)
	}
	if n := f.callCount("GET /compute/v2.1/servers/s1"); n != 0 {
		t.Errorf("%d status reads without --wait", n)
	}
}

// A parent context that ran out of time is not reported as a cancellation.
func TestRebootWaitParentDeadlineIsNotCancelled(t *testing.T) {
	newFake(t)
	c, err := connect(context.Background(), "test")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
	defer cancel()
	<-ctx.Done()
	var out bytes.Buffer
	err = waitRebooted(ctx, c, servers.Server{ID: "s1", Name: "vm"}, "", time.Minute, &out)
	if err == nil || strings.Contains(err.Error(), "cancelled") || !strings.Contains(err.Error(), "deadline") {
		t.Fatalf("err = %v", err)
	}
}
