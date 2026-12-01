package main

import (
	"strings"
	"testing"
	"time"
)

func init() { rebootPoll = 10 * time.Millisecond }

var rebootArgs = []string{cloudArg, "reboot", "--id=s1", "--server=vm"}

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
		{"no cloud", []string{"reboot", "--id=s1", "--server=vm"}, nil, "--cloud is required"},
		{"no id", []string{cloudArg, "reboot", "--server=vm"}, nil, "--id and --server are required"},
		{"no server", []string{cloudArg, "reboot", "--id=s1"}, nil, "--id and --server are required"},
		{"wildcard", []string{cloudArg, "reboot", "--id=s*", "--server=vm"}, nil, "no wildcard"},
		{"bad timeout", append(append([]string{}, rebootArgs...), "--timeout=0s"), nil, "--timeout must be positive"},
		{"unknown id", []string{cloudArg, "reboot", "--id=zz", "--server=vm", "--confirm"}, nil, `no server has id "zz"`},
		{"name mismatch", []string{cloudArg, "reboot", "--id=s1", "--server=other", "--confirm"}, nil, `is named "vm", not "other": refusing`},
		{"list failure", rebootArgs, func(f *fakeCloud) { f.fail["GET /compute/v2.1/servers/detail"] = 0 }, "500"},
		{"reboot failure", append(append([]string{}, rebootArgs...), "--confirm"), func(f *fakeCloud) { f.fail["POST /compute/v2.1/servers/s1/action"] = 0 }, "reboot vm"},
		{"wait failure", append(append([]string{}, rebootArgs...), "--confirm", "--wait", "--timeout=2s"), func(f *fakeCloud) { f.fail["GET /compute/v2.1/servers/s1"] = 0 }, "wait for vm"},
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
