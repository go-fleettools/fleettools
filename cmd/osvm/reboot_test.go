package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/servers"
)

func init() { rebootPoll = 10 * time.Millisecond }

// The short --timeout makes a mutant that waits without --wait fail fast
// instead of waiting the default ten minutes.
var rebootArgs = []string{cloudArg, "server", "reboot", "--id=s1", "--server=vm", "--timeout=300ms"}

func TestRebootDryRunSendsNothing(t *testing.T) {
	f := newFake(t)
	f.serversBody = srvWith("ACTIVE", "f1")
	out, err := run(rebootArgs...)
	if err != nil || len(actions(f)) != 0 {
		t.Fatalf("%v %v", err, actions(f))
	}
	for _, want := range []string{"plan: SOFT reboot server vm id=s1 status=ACTIVE", "dry run: nothing sent"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
}

func TestRebootSoftByDefaultHardOnRequest(t *testing.T) {
	for _, tc := range []struct {
		extra, want string
	}{{"", `"type":"SOFT"`}, {"--hard", `"type":"HARD"`}} {
		f := newFake(t)
		f.serversBody = srvWith("ACTIVE", "f1")
		args := append([]string{}, rebootArgs...)
		args = append(args, "--confirm")
		if tc.extra != "" {
			args = append(args, tc.extra)
		}
		out, err := run(args...)
		a := actions(f)
		if err != nil || len(a) != 1 || !strings.Contains(a[0], `"reboot"`) || !strings.Contains(a[0], tc.want) {
			t.Fatalf("%q: %v %v", tc.extra, err, a)
		}
		if strings.Contains(out, "rebooted:") {
			t.Errorf("waited without --wait:\n%s", out)
		}
	}
}

func TestRebootWaitPollsUntilActive(t *testing.T) {
	f := newFake(t)
	f.serversBody = srvWith("ACTIVE", "f1")
	out, err := run(append(rebootArgs, "--confirm", "--wait", "--timeout=2s")...)
	if err != nil || !strings.Contains(out, "rebooted: vm is ACTIVE") {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestRebootWaitTimesOutNonzero(t *testing.T) {
	f := newFake(t)
	f.serversBody = srvWith("ACTIVE", "f1")
	f.rebootStuck = true
	_, err := run(append(rebootArgs, "--confirm", "--wait", "--timeout=300ms")...)
	if err == nil || !strings.Contains(err.Error(), "timeout after 300ms") || !strings.Contains(err.Error(), "REBOOT") {
		t.Fatalf("err = %v", err)
	}
}

func TestRebootWaitErrorStatusEndsAtOnce(t *testing.T) {
	f := newFake(t)
	f.serversBody = srvWith("ACTIVE", "f1")
	f.srvStatus = "ERROR"
	_, err := run(append(rebootArgs, "--confirm", "--wait", "--timeout=2s")...)
	if err == nil || !strings.Contains(err.Error(), "status ERROR") {
		t.Fatalf("err = %v", err)
	}
}

func TestRebootRefusals(t *testing.T) {
	cases := []struct {
		name string
		args []string
		mod  func(*fakeCloud)
		want string
	}{
		{"no cloud", []string{"server", "reboot", "--id=s1", "--server=vm"}, nil, "--cloud is required"},
		{"no id", []string{cloudArg, "server", "reboot", "--server=vm"}, nil, "--id and --server are required"},
		{"no server", []string{cloudArg, "server", "reboot", "--id=s1"}, nil, "--id and --server are required"},
		{"wildcard", []string{cloudArg, "server", "reboot", "--id=s*", "--server=vm"}, nil, "no wildcard"},
		{"bad timeout", append(append([]string{}, rebootArgs...), "--timeout=0s"), nil, "--timeout must be positive"},
		{"unknown id", []string{cloudArg, "server", "reboot", "--id=zz", "--server=vm", "--confirm"}, nil, `no server has id "zz"`},
		{"name mismatch", []string{cloudArg, "server", "reboot", "--id=s1", "--server=other", "--confirm"}, nil, `is named "vm", not "other": refusing`},
		{"list failure", rebootArgs, func(f *fakeCloud) { f.fail["GET /compute/v2.1/servers/detail"] = 0 }, "500"},
		{"reboot failure", append(append([]string{}, rebootArgs...), "--confirm"), func(f *fakeCloud) { f.fail["POST /compute/v2.1/servers/s1/action"] = 0 }, "reboot vm"},
		{"wait failure", append(append([]string{}, rebootArgs...), "--confirm", "--wait", "--timeout=300ms"), func(f *fakeCloud) { f.fail["GET /compute/v2.1/servers/s1"] = 0 }, "last read error"},
		{"shutoff", rebootArgs, func(f *fakeCloud) { f.serversBody = srvWith("SHUTOFF", "f1") }, "only an ACTIVE server is rebooted"},
		{"auth", rebootArgs, func(f *fakeCloud) { f.denyAuth = true }, "authenticate"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFake(t)
			f.serversBody = srvWith("ACTIVE", "f1")
			if c.mod != nil {
				c.mod(f)
			}
			_, err := run(c.args...)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
			if c.name == "name mismatch" && len(actions(f)) != 0 {
				t.Errorf("sent an action: %v", actions(f))
			}
		})
	}
}

func waitArgs(extra ...string) []string {
	return append(append([]string{}, rebootArgs...), append([]string{"--confirm", "--wait", "--timeout=2s"}, extra...)...)
}

// A server that is not ACTIVE is refused unless --allow-status names its
// status: a HARD reboot of a stopped server would power it on.
func TestRebootStatusPrecondition(t *testing.T) {
	for _, st := range []string{"SHUTOFF", "VERIFY_RESIZE", "SHELVED_OFFLOADED", "ERROR"} {
		f := newFake(t)
		f.serversBody = srvWith(st, "f1")
		_, err := run(append(append([]string{}, rebootArgs...), "--hard", "--confirm")...)
		if err == nil || !strings.Contains(err.Error(), "--allow-status "+st) || len(actions(f)) != 0 {
			t.Errorf("status %s: err=%v actions=%v", st, err, actions(f))
		}
	}
	f := newFake(t)
	f.serversBody = srvWith("SHUTOFF", "f1")
	if _, err := run(append(append([]string{}, rebootArgs...), "--hard", "--confirm", "--allow-status=error,shutoff")...); err != nil || len(actions(f)) != 1 {
		t.Errorf("allowed status: %v %v", err, actions(f))
	}
	f = newFake(t)
	f.serversBody = srvWith("SHUTOFF", "f1")
	if _, err := run(append(append([]string{}, rebootArgs...), "--confirm", "--allow-status=ERROR")...); err == nil || len(actions(f)) != 0 {
		t.Errorf("another status allowed: %v %v", err, actions(f))
	}
}

// The wait needs a witness: a reboot that never shows in the status counts only
// when its own instance action says Success; an Error event fails it.
func TestRebootWaitNeedsAWitness(t *testing.T) {
	f := newFake(t)
	f.serversBody = srvWith("ACTIVE", "f1")
	f.rebootHidden = true
	out, err := run(waitArgs("--timeout=300ms")...)
	if err == nil || !strings.Contains(err.Error(), "timeout after 300ms") || strings.Contains(out, "rebooted:") {
		t.Fatalf("no witness: %v\n%s", err, out)
	}
	f = newFake(t)
	f.serversBody = srvWith("ACTIVE", "f1")
	f.rebootHidden = true
	f.actionResult = "Success"
	out, err = run(waitArgs()...)
	if err != nil || !strings.Contains(out, "rebooted: vm is ACTIVE") || !strings.Contains(out, "request=req-reboot1") {
		t.Fatalf("action success: %v\n%s", err, out)
	}
	f = newFake(t)
	f.serversBody = srvWith("ACTIVE", "f1")
	f.rebootHidden = true
	f.actionResult = "Error"
	out, err = run(waitArgs()...)
	if err == nil || !strings.Contains(err.Error(), "failed") || strings.Contains(out, "rebooted:") {
		t.Fatalf("action error: %v\n%s", err, out)
	}
}

// One transient 500 on a status read does not end the wait.
func TestRebootWaitSurvivesATransientReadFailure(t *testing.T) {
	f := newFake(t)
	f.serversBody = srvWith("ACTIVE", "f1")
	f.failNth["GET /compute/v2.1/servers/s1"] = 1
	out, err := run(waitArgs()...)
	if err != nil || !strings.Contains(out, "rebooted:") {
		t.Fatalf("%v\n%s", err, out)
	}
}

// A --timeout below the poll interval still reads once, at once.
func TestRebootTimeoutBelowPollIntervalStillReads(t *testing.T) {
	old := rebootPoll
	rebootPoll = 2 * time.Second
	defer func() { rebootPoll = old }()
	f := newFake(t)
	f.serversBody = srvWith("ACTIVE", "f1")
	f.rebootHidden = true
	f.actionResult = "Success"
	out, err := run(waitArgs("--timeout=500ms")...)
	if err != nil || !strings.Contains(out, "rebooted:") || f.calls["GET /compute/v2.1/servers/s1"] != 1 {
		t.Fatalf("%v reads=%d\n%s", err, f.calls["GET /compute/v2.1/servers/s1"], out)
	}
}

// A cancelled context is reported as cancelled, not as a timeout.
func TestRebootWaitCancelledIsNotATimeout(t *testing.T) {
	newFake(t)
	c, err := connect(context.Background(), "test")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out bytes.Buffer
	err = waitRebooted(ctx, c, servers.Server{ID: "s1", Name: "vm"}, "", time.Minute, &out)
	if err == nil || !strings.Contains(err.Error(), "cancelled") || strings.Contains(err.Error(), "timeout") {
		t.Fatalf("err = %v", err)
	}
}

// An action whose event has not finished is no witness, and without a request id
// the instance action is not read at all.
func TestRebootWaitUnfinishedActionAndMissingRequestID(t *testing.T) {
	f := newFake(t)
	f.serversBody = srvWith("ACTIVE", "f1")
	f.rebootHidden = true
	f.actionResult = "Pending"
	out, err := run(waitArgs("--timeout=300ms")...)
	if err == nil || !strings.Contains(err.Error(), "timeout after") || strings.Contains(out, "rebooted:") {
		t.Fatalf("unfinished event: %v\n%s", err, out)
	}
	f = newFake(t)
	f.serversBody = srvWith("ACTIVE", "f1")
	f.rebootHidden = true
	f.actionResult = "Success"
	f.noRequestID = true
	out, err = run(waitArgs("--timeout=300ms")...)
	reads := 0
	for k, n := range f.calls {
		if strings.Contains(k, "os-instance-actions") {
			reads += n
		}
	}
	if err == nil || reads != 0 || strings.Contains(out, "rebooted:") {
		t.Fatalf("no request id: %v, %d action reads\n%s", err, reads, out)
	}
}
