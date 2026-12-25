package main

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func init() { shelvePoll = 10 * time.Millisecond }

const (
	getServer = "GET /compute/v2.1/servers/s1"
	getQuota  = "GET /compute/v2.1/os-quota-sets/p1/detail"
)

// The short --timeout makes a mutant that waits without --wait fail fast.
var (
	shelveArgs   = []string{cloudArg, "server", "shelve", "--server-id=s1", "--server-name=vm", "--timeout=300ms"}
	unshelveArgs = []string{cloudArg, "server", "unshelve", "--server-id=s1", "--server-name=vm", "--timeout=300ms"}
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
		f.srvStatus = tc.st
		out, err := run(tc.args...)
		if err != nil || len(actions(f)) != 0 {
			t.Fatalf("%s: %v %v", tc.verb, err, actions(f))
		}
		for _, want := range []string{tc.plan, "dry run: nothing sent"} {
			if !strings.Contains(out, want) {
				t.Errorf("%s: missing %q:\n%s", tc.verb, want, out)
			}
		}
		if f.callCount("POST /compute/v2.1/servers/s1/action") != 0 {
			t.Errorf("%s: a POST was made", tc.verb)
		}
	}
}

func TestShelveSendsOneShelveWithoutWait(t *testing.T) {
	for _, st := range []string{"ACTIVE", "SHUTOFF", "PAUSED", "SUSPENDED"} {
		f := newFake(t)
		f.srvStatus = st
		out, err := run(with(shelveArgs, "--confirm")...)
		a := actions(f)
		if err != nil || len(a) != 1 || !strings.Contains(a[0], `"shelve":`) {
			t.Fatalf("%s: %v %v", st, err, a)
		}
		if strings.Contains(out, "shelved:") || !strings.Contains(out, "cores not measured") {
			t.Errorf("waited without --wait:\n%s", out)
		}
		if f.callCount(getServer) != 1 || f.callCount(getQuota) != 0 {
			t.Errorf("polled or read the quota without --wait: %v", f.callsSnapshot())
		}
	}
}

func TestShelveWaitSaysCoresNotReleasedWhenTheyDoNotDrop(t *testing.T) {
	f := newFake(t)
	f.statusSeq = []string{"ACTIVE", "SHELVING", "SHELVED"}
	f.coresSeq = []int{8, 8}
	out, err := run(with(shelveArgs, "--confirm", "--wait", "--timeout=2s")...)
	if err != nil || len(actions(f)) != 1 {
		t.Fatalf("%v\n%s %v", err, out, actions(f))
	}
	for _, want := range []string{"vm is SHELVED:", "project cores in use 8 -> 8", "NOT released", "(--offload frees the compute host)"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
}

func TestShelveWaitOffloadedByNovaReportsTheDrop(t *testing.T) {
	f := newFake(t)
	f.shelveTo = "SHELVED_OFFLOADED"
	f.coresSeq = []int{8, 2}
	out, err := run(with(shelveArgs, "--confirm", "--wait", "--timeout=2s")...)
	if err != nil || len(actions(f)) != 1 {
		t.Fatalf("%v\n%s %v", err, out, actions(f))
	}
	if !strings.Contains(out, "vm is SHELVED_OFFLOADED:") || !strings.Contains(out, "cores in use 8 -> 2: the quota is released") || strings.Contains(out, "NOT") || strings.Contains(out, "frees the compute host") {
		t.Errorf("state or cores not said:\n%s", out)
	}
}

func TestShelveWaitSaysNotMeasuredWhenTheQuotaIsUnreadable(t *testing.T) {
	f := newFake(t)
	f.shelveTo = "SHELVED_OFFLOADED"
	f.fail[getQuota] = 0
	out, err := run(with(shelveArgs, "--confirm", "--wait", "--timeout=2s")...)
	if err != nil || !strings.Contains(out, "vm is SHELVED_OFFLOADED:") || !strings.Contains(out, "not measured") || strings.Contains(out, "released") {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestCoresVerdict(t *testing.T) {
	boom := errors.New("boom")
	for _, tc := range []struct {
		name          string
		before, after int
		bErr, aErr    error
		want, not     string
	}{
		{"dropped", 8, 2, nil, nil, "8 -> 2: the quota is released", "NOT"},
		{"one less", 4, 3, nil, nil, "4 -> 3: the quota is released", "NOT"},
		{"equal", 4, 4, nil, nil, "4 -> 4: the quota is NOT released", "is released"},
		{"rose", 2, 8, nil, nil, "2 -> 8: the quota is NOT released", "is released"},
		{"before unread", 4, 2, boom, nil, "not measured", "released:"},
		{"after unread", 4, 2, nil, boom, "not measured", "released:"},
		{"both unread", 4, 2, boom, boom, "not measured", "released:"},
	} {
		got := coresVerdict(tc.before, tc.after, tc.bErr, tc.aErr)
		if !strings.Contains(got, tc.want) || strings.Contains(got, tc.not) {
			t.Errorf("%s: %q", tc.name, got)
		}
	}
}

func TestShelveOffloadCallsShelveOffloadOnce(t *testing.T) {
	f := newFake(t)
	f.statusSeq = []string{"ACTIVE", "SHELVING", "SHELVED"}
	f.coresSeq = []int{8, 2}
	out, err := run(with(shelveArgs, "--confirm", "--offload", "--timeout=2s")...)
	a := actions(f)
	if err != nil || len(a) != 2 || !strings.Contains(a[0], `"shelve":`) || !strings.Contains(a[1], `"shelveOffload":`) {
		t.Fatalf("%v\n%s %v", err, out, a)
	}
	if !strings.Contains(out, "vm is SHELVED_OFFLOADED:") || !strings.Contains(out, "8 -> 2") {
		t.Errorf("state or cores not said:\n%s", out)
	}
}

func TestShelveOffloadSkippedWhenNovaAlreadyOffloaded(t *testing.T) {
	f := newFake(t)
	f.shelveTo = "SHELVED_OFFLOADED"
	out, err := run(with(shelveArgs, "--confirm", "--offload", "--timeout=2s")...)
	if err != nil || len(actions(f)) != 1 || !strings.Contains(out, "vm is SHELVED_OFFLOADED:") {
		t.Fatalf("%v\n%s %v", err, out, actions(f))
	}
}

// A status is final only once Nova's task is over: SHELVED while the task is
// still shelving_offloading is not the end.
func TestShelveWaitsForTheTaskToEnd(t *testing.T) {
	f := newFake(t)
	f.statusSeq = []string{"ACTIVE", "SHELVED", "SHELVED_OFFLOADED"}
	f.taskSeq = []string{"", "shelving_offloading", ""}
	out, err := run(with(shelveArgs, "--confirm", "--wait", "--timeout=2s")...)
	if err != nil || !strings.Contains(out, "vm is SHELVED_OFFLOADED:") || f.callCount(getServer) != 3 {
		t.Fatalf("%v\n%s %d", err, out, f.callCount(getServer))
	}
}

func TestShelveOffloadConflictKeepsPolling(t *testing.T) {
	f := newFake(t)
	f.offload409 = true
	out, err := run(with(shelveArgs, "--confirm", "--offload", "--timeout=2s")...)
	if err != nil || len(actions(f)) != 2 || !strings.Contains(out, "409") || !strings.Contains(out, "vm is SHELVED_OFFLOADED:") {
		t.Fatalf("%v\n%s %v", err, out, actions(f))
	}
}

func TestShelveOffloadsAServerAlreadyShelved(t *testing.T) {
	f := newFake(t)
	f.srvStatus = statusShelved
	out, err := run(with(shelveArgs, "--confirm", "--offload", "--timeout=2s")...)
	a := actions(f)
	if err != nil || len(a) != 1 || !strings.Contains(a[0], `"shelveOffload":`) || !strings.Contains(out, "vm is SHELVED_OFFLOADED:") {
		t.Fatalf("%v\n%s %v", err, out, a)
	}
}

func TestShelveOfAShelvedServerWithoutOffloadIsANoOp(t *testing.T) {
	f := newFake(t)
	f.srvStatus = statusShelved
	out, err := run(with(shelveArgs, "--confirm", "--wait")...)
	if err != nil || len(actions(f)) != 0 || !strings.Contains(out, "vm is already SHELVED") || !strings.Contains(out, "--offload") {
		t.Fatalf("%v\n%s %v", err, out, actions(f))
	}
	if f.callCount(getServer) != 1 || f.callCount(getQuota) != 0 {
		t.Errorf("read more than the server: %v", f.callsSnapshot())
	}
}

func TestShelveOfAnOffloadedServerIsANoOp(t *testing.T) {
	for _, extra := range [][]string{nil, {"--offload", "--wait"}} {
		f := newFake(t)
		f.srvStatus = statusOffloaded
		out, err := run(with(shelveArgs, append([]string{"--confirm"}, extra...)...)...)
		if err != nil || len(actions(f)) != 0 || !strings.Contains(out, "vm is already SHELVED_OFFLOADED") {
			t.Fatalf("%v: %v\n%s %v", extra, err, out, actions(f))
		}
		if f.callCount(getServer) != 1 || f.callCount(getQuota) != 0 {
			t.Errorf("read more than the server: %v", f.callsSnapshot())
		}
	}
}

func TestShelveWaitTimesOutNonzero(t *testing.T) {
	f := newFake(t)
	f.shelveTo = "SHELVING"
	_, err := run(with(shelveArgs, "--confirm", "--wait", "--timeout=300ms")...)
	if err == nil || !strings.Contains(err.Error(), "timeout after 300ms") || !strings.Contains(err.Error(), `"SHELVING"`) {
		t.Fatalf("err = %v", err)
	}
}

func TestShelveOffloadWaitTimesOutNonzero(t *testing.T) {
	f := newFake(t)
	f.offloadTo = "SHELVED"
	_, err := run(with(shelveArgs, "--confirm", "--offload", "--timeout=300ms")...)
	if err == nil || !strings.Contains(err.Error(), "timeout after 300ms") || !strings.Contains(err.Error(), "SHELVED_OFFLOADED") {
		t.Fatalf("err = %v", err)
	}
}

func TestShelveOffloadFailureSaysTheServerStaysShelved(t *testing.T) {
	f := newFake(t)
	f.failNth["POST /compute/v2.1/servers/s1/action"] = 2
	_, err := run(with(shelveArgs, "--confirm", "--offload", "--timeout=2s")...)
	if err == nil || !strings.Contains(err.Error(), "shelve-offload vm") || !strings.Contains(err.Error(), "stays SHELVED") || strings.Contains(err.Error(), "but got 409") {
		t.Fatalf("err = %v", err)
	}
}

func TestShelveErrorStatusEndsAtOnce(t *testing.T) {
	f := newFake(t)
	f.shelveTo = "ERROR"
	f.taskSeq = []string{"", "shelving"}
	_, err := run(with(shelveArgs, "--confirm", "--wait", "--timeout=2s")...)
	if err == nil || !strings.Contains(err.Error(), "status ERROR") {
		t.Fatalf("err = %v", err)
	}
}

func TestUnshelveWaitsUntilActive(t *testing.T) {
	for _, st := range []string{"SHELVED", "SHELVED_OFFLOADED"} {
		f := newFake(t)
		f.statusSeq = []string{st, "UNSHELVING", "ACTIVE"}
		out, err := run(with(unshelveArgs, "--confirm", "--wait", "--timeout=2s")...)
		a := actions(f)
		if err != nil || len(a) != 1 || !strings.Contains(a[0], `"unshelve":`) || !strings.Contains(out, "unshelved: vm is ACTIVE") {
			t.Fatalf("%s: %v\n%s %v", st, err, out, a)
		}
	}
}

// The status may still read SHELVED while Nova's unshelving task runs: that is
// not a failure, only a SHELVED status with no task left is.
func TestUnshelveToleratesTheOldStatusWhileTheTaskRuns(t *testing.T) {
	for _, st := range []string{"SHELVED", "SHELVED_OFFLOADED"} {
		f := newFake(t)
		f.statusSeq = []string{st, st, "ACTIVE"}
		f.taskSeq = []string{"", "unshelving", ""}
		out, err := run(with(unshelveArgs, "--confirm", "--wait", "--timeout=2s")...)
		if err != nil || !strings.Contains(out, "unshelved: vm is ACTIVE") || f.callCount(getServer) != 3 {
			t.Fatalf("%s: %v\n%s %d", st, err, out, f.callCount(getServer))
		}
	}
}

func TestUnshelveBackToShelvedFailsAtOnce(t *testing.T) {
	for _, st := range []string{"SHELVED", "SHELVED_OFFLOADED"} {
		f := newFake(t)
		f.srvStatus = st
		f.unshelveTo = st
		_, err := run(with(unshelveArgs, "--confirm", "--wait", "--timeout=2s")...)
		if err == nil || !strings.Contains(err.Error(), "back to "+st) || strings.Contains(err.Error(), "timeout") {
			t.Fatalf("%s: err = %v", st, err)
		}
	}
}

func TestUnshelveErrorStatusFails(t *testing.T) {
	f := newFake(t)
	f.srvStatus = statusShelved
	f.unshelveTo = "ERROR"
	_, err := run(with(unshelveArgs, "--confirm", "--wait", "--timeout=2s")...)
	if err == nil || !strings.Contains(err.Error(), "status ERROR") {
		t.Fatalf("err = %v", err)
	}
}

func TestUnshelveWithoutWaitDoesNotPoll(t *testing.T) {
	f := newFake(t)
	f.srvStatus = statusShelved
	out, err := run(with(unshelveArgs, "--confirm")...)
	if err != nil || len(actions(f)) != 1 || strings.Contains(out, "unshelved:") || f.callCount(getServer) != 1 {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestUnshelveWaitTimesOutNonzero(t *testing.T) {
	f := newFake(t)
	f.srvStatus = statusShelved
	f.unshelveTo = "UNSHELVING"
	_, err := run(with(unshelveArgs, "--confirm", "--wait", "--timeout=300ms")...)
	if err == nil || !strings.Contains(err.Error(), "timeout after 300ms") || !strings.Contains(err.Error(), "ACTIVE") {
		t.Fatalf("err = %v", err)
	}
}

func TestUnshelve403SaysItIsARefusal(t *testing.T) {
	f := newFake(t)
	f.srvStatus = statusOffloaded
	f.unshelveQuota = true
	_, err := run(with(unshelveArgs, "--confirm")...)
	if err == nil || !strings.Contains(err.Error(), "403") || !strings.Contains(err.Error(), "often the project's quota") || !strings.Contains(err.Error(), "stays SHELVED_OFFLOADED") {
		t.Fatalf("err = %v", err)
	}
}

func TestShelveRefusals(t *testing.T) {
	const shelveBad = "only an ACTIVE, SHUTOFF, PAUSED or SUSPENDED server is shelved"
	for _, verb := range []string{"shelve", "unshelve"} {
		okState, badState := "ACTIVE", "ERROR"
		badWant := shelveBad
		if verb == "unshelve" {
			okState, badState = "SHELVED", "ACTIVE"
			badWant = "only a SHELVED or SHELVED_OFFLOADED server is unshelved"
		}
		base := []string{cloudArg, "server", verb, "--server-id=s1", "--server-name=vm", "--timeout=300ms"}
		cases := []struct {
			name string
			args []string
			mod  func(*fakeCloud)
			want string
		}{
			{"no cloud", []string{"server", verb, "--server-id=s1", "--server-name=vm"}, nil, "--cloud is required"},
			{"no id", []string{cloudArg, "server", verb, "--server-name=vm"}, nil, "--server-id and --server-name are required"},
			{"no name", []string{cloudArg, "server", verb, "--server-id=s1"}, nil, "--server-id and --server-name are required"},
			{"wildcard id", []string{cloudArg, "server", verb, "--server-id=s*", "--server-name=vm"}, nil, "no wildcard"},
			{"path id", []string{cloudArg, "server", verb, "--server-id=s1/action", "--server-name=vm", "--confirm"}, nil, "only letters, digits"},
			{"wildcard name", []string{cloudArg, "server", verb, "--server-id=s1", "--server-name=v?", "--confirm"}, nil, "no wildcard"},
			{"bad timeout", with(base, "--timeout=0s"), nil, "--timeout must be positive"},
			{"unknown id", []string{cloudArg, "server", verb, "--server-id=zz", "--server-name=vm", "--confirm"}, nil, `no server has id "zz"`},
			{"name mismatch", []string{cloudArg, "server", verb, "--server-id=s1", "--server-name=other", "--confirm"}, nil, `is named "vm", not "other": refusing`},
			{"wrong state", with(base, "--confirm"), func(f *fakeCloud) { f.srvStatus = badState }, "server vm is " + badState + ": " + badWant},
			{"read failure", base, func(f *fakeCloud) { f.fail[getServer] = 0 }, "500"},
			{"action failure", with(base, "--confirm"), func(f *fakeCloud) { f.fail["POST /compute/v2.1/servers/s1/action"] = 0 }, verb + " vm"},
			{"wait failure", with(base, "--confirm", "--wait"), func(f *fakeCloud) { f.fail[getServer] = 1 }, "last read error"},
			{"auth", base, func(f *fakeCloud) { f.denyAuth = true }, "authenticate"},
		}
		for _, c := range cases {
			t.Run(verb+"/"+c.name, func(t *testing.T) {
				f := newFake(t)
				f.srvStatus = okState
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
	for _, st := range []string{"ERROR", "BUILD", "RESCUE"} {
		f := newFake(t)
		f.srvStatus = st
		_, err := run(with(shelveArgs, "--confirm")...)
		if err == nil || !strings.Contains(err.Error(), "is "+st+":") || len(actions(f)) != 0 {
			t.Errorf("%s: err = %v %v", st, err, actions(f))
		}
	}
	for _, st := range []string{"ACTIVE", "SHUTOFF", "ERROR"} {
		f := newFake(t)
		f.srvStatus = st
		_, err := run(with(unshelveArgs, "--confirm")...)
		if err == nil || !strings.Contains(err.Error(), "is "+st+":") || len(actions(f)) != 0 {
			t.Errorf("%s: err = %v %v", st, err, actions(f))
		}
	}
}
