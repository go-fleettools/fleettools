package main

import (
	"strings"
	"testing"
	"time"
)

func init() { shelvePoll = 10 * time.Millisecond }

// The short --timeout makes a mutant that waits without --wait fail fast.
var (
	shelveArgs   = []string{cloudArg, "shelve", "--server-id=s1", "--server-name=vm", "--timeout=300ms"}
	unshelveArgs = []string{cloudArg, "unshelve", "--server-id=s1", "--server-name=vm", "--timeout=300ms"}
)

func with(base []string, extra ...string) []string {
	return append(append([]string{}, base...), extra...)
}

func TestShelveDryRunSendsNothing(t *testing.T) {
	for _, tc := range []struct {
		verb string
		args []string
		st   string
		plan string
	}{
		{"shelve", shelveArgs, "ACTIVE", "plan: shelve server vm id=s1 status=ACTIVE offload=false"},
		{"unshelve", unshelveArgs, "SHELVED", "plan: unshelve server vm id=s1 status=SHELVED"},
	} {
		f := newFake(t)
		f.serversBody = srvWith(tc.st, "f1")
		out, err := run(tc.args...)
		if err != nil || len(actions(f)) != 0 {
			t.Fatalf("%s: %v %v", tc.verb, err, actions(f))
		}
		for _, want := range []string{tc.plan, "dry run: nothing sent"} {
			if !strings.Contains(out, want) {
				t.Errorf("%s: missing %q:\n%s", tc.verb, want, out)
			}
		}
		if f.calls["POST /compute/v2.1/servers/s1/action"] != 0 {
			t.Errorf("%s: a POST was made", tc.verb)
		}
	}
}

func TestShelveSendsOneShelveWithoutWait(t *testing.T) {
	for _, st := range []string{"ACTIVE", "SHUTOFF"} {
		f := newFake(t)
		f.serversBody = srvWith(st, "f1")
		out, err := run(with(shelveArgs, "--confirm")...)
		a := actions(f)
		if err != nil || len(a) != 1 || !strings.Contains(a[0], `"shelve":`) {
			t.Fatalf("%s: %v %v", st, err, a)
		}
		if strings.Contains(out, "shelved:") || !strings.Contains(out, "state not read") {
			t.Errorf("waited without --wait:\n%s", out)
		}
		if f.calls["GET /compute/v2.1/servers/s1"] != 0 {
			t.Errorf("polled without --wait")
		}
	}
}

func TestShelveWaitSaysCoresHeldWhenOnlyShelved(t *testing.T) {
	f := newFake(t)
	f.serversBody = srvWith("ACTIVE", "f1")
	f.statusSeq = []string{"ACTIVE", "SHELVING", "SHELVED"}
	out, err := run(with(shelveArgs, "--confirm", "--wait", "--timeout=2s")...)
	if err != nil || len(actions(f)) != 1 {
		t.Fatalf("%v\n%s %v", err, out, actions(f))
	}
	if !strings.Contains(out, "vm is SHELVED:") || !strings.Contains(out, "STILL held") {
		t.Errorf("state or cores not said:\n%s", out)
	}
}

func TestShelveWaitOffloadedByNovaReleasesCores(t *testing.T) {
	f := newFake(t)
	f.serversBody = srvWith("ACTIVE", "f1")
	f.shelveTo = "SHELVED_OFFLOADED"
	out, err := run(with(shelveArgs, "--confirm", "--wait", "--timeout=2s")...)
	if err != nil || len(actions(f)) != 1 {
		t.Fatalf("%v\n%s %v", err, out, actions(f))
	}
	if !strings.Contains(out, "vm is SHELVED_OFFLOADED:") || !strings.Contains(out, "cores are released") {
		t.Errorf("state or cores not said:\n%s", out)
	}
}

func TestShelveOffloadCallsShelveOffloadOnce(t *testing.T) {
	f := newFake(t)
	f.serversBody = srvWith("ACTIVE", "f1")
	f.statusSeq = []string{"SHELVING", "SHELVED"}
	out, err := run(with(shelveArgs, "--confirm", "--offload", "--timeout=2s")...)
	a := actions(f)
	if err != nil || len(a) != 2 || !strings.Contains(a[0], `"shelve":`) || !strings.Contains(a[1], `"shelveOffload":`) {
		t.Fatalf("%v\n%s %v", err, out, a)
	}
	if !strings.Contains(out, "vm is SHELVED_OFFLOADED:") || !strings.Contains(out, "cores are released") {
		t.Errorf("state or cores not said:\n%s", out)
	}
}

func TestShelveOffloadSkippedWhenNovaAlreadyOffloaded(t *testing.T) {
	f := newFake(t)
	f.serversBody = srvWith("ACTIVE", "f1")
	f.shelveTo = "SHELVED_OFFLOADED"
	out, err := run(with(shelveArgs, "--confirm", "--offload", "--timeout=2s")...)
	if err != nil || len(actions(f)) != 1 || !strings.Contains(out, "vm is SHELVED_OFFLOADED:") {
		t.Fatalf("%v\n%s %v", err, out, actions(f))
	}
}

func TestShelveWaitTimesOutNonzero(t *testing.T) {
	f := newFake(t)
	f.serversBody = srvWith("ACTIVE", "f1")
	f.shelveTo = "SHELVING"
	_, err := run(with(shelveArgs, "--confirm", "--wait", "--timeout=300ms")...)
	if err == nil || !strings.Contains(err.Error(), "timeout after 300ms") || !strings.Contains(err.Error(), `"SHELVING"`) {
		t.Fatalf("err = %v", err)
	}
}

func TestShelveOffloadWaitTimesOutNonzero(t *testing.T) {
	f := newFake(t)
	f.serversBody = srvWith("ACTIVE", "f1")
	f.offloadTo = "SHELVED"
	_, err := run(with(shelveArgs, "--confirm", "--offload", "--timeout=300ms")...)
	if err == nil || !strings.Contains(err.Error(), "timeout after 300ms") || !strings.Contains(err.Error(), "SHELVED_OFFLOADED") {
		t.Fatalf("err = %v", err)
	}
}

func TestShelveOffloadFailureNamesHeldCores(t *testing.T) {
	f := newFake(t)
	f.serversBody = srvWith("ACTIVE", "f1")
	f.failNth["POST /compute/v2.1/servers/s1/action"] = 2
	_, err := run(with(shelveArgs, "--confirm", "--offload", "--timeout=2s")...)
	if err == nil || !strings.Contains(err.Error(), "shelve-offload vm") || !strings.Contains(err.Error(), "STILL held") {
		t.Fatalf("err = %v", err)
	}
}

func TestShelveErrorStatusEndsAtOnce(t *testing.T) {
	f := newFake(t)
	f.serversBody = srvWith("ACTIVE", "f1")
	f.shelveTo = "ERROR"
	_, err := run(with(shelveArgs, "--confirm", "--wait", "--timeout=2s")...)
	if err == nil || !strings.Contains(err.Error(), "status ERROR") {
		t.Fatalf("err = %v", err)
	}
}

func TestUnshelveWaitsUntilActive(t *testing.T) {
	for _, st := range []string{"SHELVED", "SHELVED_OFFLOADED"} {
		f := newFake(t)
		f.serversBody = srvWith(st, "f1")
		f.statusSeq = []string{st, "UNSHELVING", "ACTIVE"}
		out, err := run(with(unshelveArgs, "--confirm", "--wait", "--timeout=2s")...)
		a := actions(f)
		if err != nil || len(a) != 1 || !strings.Contains(a[0], `"unshelve":`) || !strings.Contains(out, "unshelved: vm is ACTIVE") {
			t.Fatalf("%s: %v\n%s %v", st, err, out, a)
		}
	}
}

func TestUnshelveWithoutWaitDoesNotPoll(t *testing.T) {
	f := newFake(t)
	f.serversBody = srvWith("SHELVED", "f1")
	out, err := run(with(unshelveArgs, "--confirm")...)
	if err != nil || len(actions(f)) != 1 || strings.Contains(out, "unshelved:") || f.calls["GET /compute/v2.1/servers/s1"] != 0 {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestUnshelveWaitTimesOutNonzero(t *testing.T) {
	f := newFake(t)
	f.serversBody = srvWith("SHELVED", "f1")
	f.unshelveTo = "UNSHELVING"
	_, err := run(with(unshelveArgs, "--confirm", "--wait", "--timeout=300ms")...)
	if err == nil || !strings.Contains(err.Error(), "timeout after 300ms") || !strings.Contains(err.Error(), "ACTIVE") {
		t.Fatalf("err = %v", err)
	}
}

func TestUnshelveQuotaSaysSo(t *testing.T) {
	f := newFake(t)
	f.serversBody = srvWith("SHELVED_OFFLOADED", "f1")
	f.unshelveQuota = true
	_, err := run(with(unshelveArgs, "--confirm")...)
	if err == nil || !strings.Contains(err.Error(), "403") || !strings.Contains(err.Error(), "cores quota has no room") || !strings.Contains(err.Error(), "stays SHELVED_OFFLOADED") {
		t.Fatalf("err = %v", err)
	}
}

func TestShelveRefusals(t *testing.T) {
	for _, verb := range []string{"shelve", "unshelve"} {
		okState, badState := "ACTIVE", "SHELVED"
		badWant := "only an ACTIVE or SHUTOFF server is shelved"
		if verb == "unshelve" {
			okState, badState = "SHELVED", "ACTIVE"
			badWant = "only a SHELVED or SHELVED_OFFLOADED server is unshelved"
		}
		base := []string{cloudArg, verb, "--server-id=s1", "--server-name=vm", "--timeout=300ms"}
		cases := []struct {
			name string
			args []string
			mod  func(*fakeCloud)
			want string
		}{
			{"no cloud", []string{verb, "--server-id=s1", "--server-name=vm"}, nil, "--cloud is required"},
			{"no id", []string{cloudArg, verb, "--server-name=vm"}, nil, "--server-id and --server-name are required"},
			{"no name", []string{cloudArg, verb, "--server-id=s1"}, nil, "--server-id and --server-name are required"},
			{"wildcard", []string{cloudArg, verb, "--server-id=s*", "--server-name=vm"}, nil, "no wildcard"},
			{"wildcard name", []string{cloudArg, verb, "--server-id=s1", "--server-name=v?"}, nil, "no wildcard"},
			{"bad timeout", with(base, "--timeout=0s"), nil, "--timeout must be positive"},
			{"unknown id", []string{cloudArg, verb, "--server-id=zz", "--server-name=vm", "--confirm"}, nil, `no server has id "zz"`},
			{"name mismatch", []string{cloudArg, verb, "--server-id=s1", "--server-name=other", "--confirm"}, nil, `is named "vm", not "other": refusing`},
			{"wrong state", with(base, "--confirm"), func(f *fakeCloud) { f.serversBody = srvWith(badState, "f1") }, "server vm is " + badState + ": " + badWant},
			{"list failure", base, func(f *fakeCloud) { f.fail["GET /compute/v2.1/servers/detail"] = 0 }, "500"},
			{"action failure", with(base, "--confirm"), func(f *fakeCloud) { f.fail["POST /compute/v2.1/servers/s1/action"] = 0 }, verb + " vm"},
			{"wait failure", with(base, "--confirm", "--wait"), func(f *fakeCloud) { f.fail["GET /compute/v2.1/servers/s1"] = 0 }, "last read error"},
			{"auth", base, func(f *fakeCloud) { f.denyAuth = true }, "authenticate"},
		}
		for _, c := range cases {
			t.Run(verb+"/"+c.name, func(t *testing.T) {
				f := newFake(t)
				f.serversBody = srvWith(okState, "f1")
				if c.mod != nil {
					c.mod(f)
				}
				_, err := run(c.args...)
				if err == nil || !strings.Contains(err.Error(), c.want) {
					t.Fatalf("err = %v, want %q", err, c.want)
				}
				if c.name != "action failure" && c.name != "wait failure" && len(actions(f)) != 0 {
					t.Errorf("an action was sent: %v", actions(f))
				}
			})
		}
	}
}

func TestShelveRefusalNamesEveryOtherState(t *testing.T) {
	for _, st := range []string{"ERROR", "SHELVED", "SHELVED_OFFLOADED", "BUILD", "PAUSED"} {
		f := newFake(t)
		f.serversBody = srvWith(st, "f1")
		_, err := run(with(shelveArgs, "--confirm")...)
		if err == nil || !strings.Contains(err.Error(), "is "+st+":") || len(actions(f)) != 0 {
			t.Errorf("%s: err = %v %v", st, err, actions(f))
		}
	}
	for _, st := range []string{"ACTIVE", "SHUTOFF", "ERROR"} {
		f := newFake(t)
		f.serversBody = srvWith(st, "f1")
		_, err := run(with(unshelveArgs, "--confirm")...)
		if err == nil || !strings.Contains(err.Error(), "is "+st+":") || len(actions(f)) != 0 {
			t.Errorf("%s: err = %v %v", st, err, actions(f))
		}
	}
}
