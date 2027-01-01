package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gophercloud/gophercloud/v2/openstack/blockstorage/v3/snapshots"
	"github.com/gophercloud/gophercloud/v2/pagination"
)

const snapPath = "/volume/v3/p1/snapshots"

// fakeSnap serves one snapshot, sn1; a DELETE removes it unless stuck.
type fakeSnap struct {
	body    string
	gone    bool
	stuck   bool
	refuse  int    // the status a DELETE is refused with
	after   string // the body once a DELETE was accepted (default: body)
	deletes []string
}

func withSnap(t *testing.T, body string) (*fakeCloud, *fakeSnap) {
	t.Helper()
	fastDelete(t)
	f := newFake(t)
	s := &fakeSnap{body: body}
	f.override = func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasPrefix(r.URL.Path, snapPath+"/") {
			return false
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if _, failing := f.fail[r.Method+" "+r.URL.Path]; failing {
			w.WriteHeader(http.StatusBadRequest)
			return true
		}
		switch {
		case r.URL.Path != snapPath+"/sn1" || s.gone:
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodDelete:
			s.deletes = append(s.deletes, r.URL.Path)
			if s.refuse != 0 {
				w.WriteHeader(s.refuse)
				return true
			}
			s.gone = !s.stuck
			if s.after != "" {
				s.body = s.after
			}
			w.WriteHeader(http.StatusAccepted)
		default:
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, s.body)
		}
		return true
	}
	return f, s
}

func snapJSON(id, name, status string) string {
	return fmt.Sprintf(`{"id":%q,"name":%q,"status":%q,"size":80,"volume_id":"v1","created_at":"2026-12-27T19:39:44.000000"}`, id, name, status)
}

func oneSnap(id, name, status string) string {
	return `{"snapshot":` + snapJSON(id, name, status) + `}`
}

// inProject names the project a oneSnap answer belongs to.
func inProject(body, project string) string {
	return strings.Replace(body, `{"id":`, fmt.Sprintf(`{"os-extended-snapshot-attributes:project_id":%q,"id":`, project), 1)
}

// runFor is run with a time limit: a deletion that never sees the snapshot gone
// fails its test instead of waiting for snapshotDeleteTimeout.
func runFor(d time.Duration, args ...string) (string, error) {
	cmd := RootCmd()
	var out strings.Builder
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(args)
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	err := cmd.ExecuteContext(ctx)
	return out.String(), err
}

func TestSnapshotDeleteInOurProject(t *testing.T) {
	_, s := withSnap(t, inProject(oneSnap("sn1", "golden", "available"), "p1"))
	out, err := runFor(20*time.Second, cloudArg, "snapshot", "delete", "--id=sn1", "--name=golden", "--confirm")
	if err != nil || !s.gone || !strings.Contains(out, "snapshot deleted: ") {
		t.Fatalf("%v\n%s", err, out)
	}
}

// A project name cannot forge an output line.
func TestSnapshotDeleteCleansTheProjectName(t *testing.T) {
	f, s := withSnap(t, oneSnap("sn1", "golden", "available"))
	inner := f.override
	f.override = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == "POST" && r.URL.Path == "/v3/auth/tokens" {
			w.Header().Set("X-Subject-Token", "tok")
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, strings.Replace(f.token(), `"name":"demo"`, `"name":"demo\nsnapshot deleted: \u001b[2J"`, 1))
			return true
		}
		return inner(w, r)
	}
	out, err := run(cloudArg, "snapshot", "delete", "--id=sn1", "--name=golden")
	if err != nil || !strings.Contains(out, "project: demo") || strings.Contains(out, "\nsnapshot deleted") || strings.Contains(out, "\x1b") || len(s.deletes) != 0 {
		t.Fatalf("%v\n%q", err, out)
	}
}

func TestSnapshotDeleteDryRunThenConfirm(t *testing.T) {
	for _, status := range []string{"available", "error"} {
		_, s := withSnap(t, oneSnap("sn1", "golden", status))
		args := []string{cloudArg, "snapshot", "delete", "--id=sn1", "--name=golden"}
		out, err := run(args...)
		if err != nil || len(s.deletes) != 0 || !strings.Contains(out, "dry run: nothing deleted") ||
			!strings.Contains(out, "id=sn1") || !strings.Contains(out, "size=80GiB status="+status) {
			t.Fatalf("dry run: %v %v\n%s", err, s.deletes, out)
		}
		out, err = runFor(20*time.Second, append(args, "--confirm")...)
		if err != nil || strings.Join(s.deletes, "|") != snapPath+"/sn1" || !s.gone || !strings.Contains(out, "snapshot deleted: ") {
			t.Fatalf("confirm: %v %v\n%s", err, s.deletes, out)
		}
	}
}

func TestSnapshotDeleteRefusals(t *testing.T) {
	ok := oneSnap("sn1", "golden", "available")
	for _, tc := range []struct {
		name, body, want string
		code             int
		args             []string
	}{
		{"no cloud", ok, "--cloud is required", 1, []string{"snapshot", "delete", "--id=sn1", "--name=golden"}},
		{"no name", ok, "--name", 1, []string{cloudArg, "snapshot", "delete", "--id=sn1"}},
		{"no id", ok, "--id", 1, []string{cloudArg, "snapshot", "delete", "--name=golden"}},
		{"wildcard", ok, "wildcard", 1, []string{cloudArg, "snapshot", "delete", "--id=sn1", "--name=gold*"}},
		{"wrong name", ok, `is named "golden", not "other"`, 1, []string{cloudArg, "snapshot", "delete", "--id=sn1", "--name=other"}},
		{"absent", ok, "not found", exitNotFound, []string{cloudArg, "snapshot", "delete", "--id=sn2", "--name=golden"}},
		{"other id answered", oneSnap("sn9", "golden", "available"), `the answer is for snapshot "sn9"`, 1, []string{cloudArg, "snapshot", "delete", "--id=sn1", "--name=golden"}},
		{"empty answer", `{}`, "the answer holds no snapshot: nothing is deleted", 1, []string{cloudArg, "snapshot", "delete", "--id=sn1", "--name=golden"}},
		{"null snapshot", `{"snapshot":null}`, "the answer holds no snapshot: nothing is deleted", 1, []string{cloudArg, "snapshot", "delete", "--id=sn1", "--name=golden"}},
		{"a listing", `{"snapshots":[` + snapJSON("sn1", "golden", "available") + `]}`, "the answer holds no snapshot: nothing is deleted", 1, []string{cloudArg, "snapshot", "delete", "--id=sn1", "--name=golden"}},
		{"other project", inProject(ok, "p9"), `belongs to project "p9", not "p1"`, 1, []string{cloudArg, "snapshot", "delete", "--id=sn1", "--name=golden"}},
		{"busy", oneSnap("sn1", "golden", "creating"), `is in status "creating"`, 1, []string{cloudArg, "snapshot", "delete", "--id=sn1", "--name=golden"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, s := withSnap(t, tc.body)
			out, err := run(append(tc.args, "--confirm")...)
			if err == nil || !strings.Contains(err.Error(), tc.want) || exitCodeOf(err) != tc.code || len(s.deletes) != 0 {
				t.Fatalf("%v (exit %d) deletes %v\n%s", err, exitCodeOf(err), s.deletes, out)
			}
		})
	}
}

func TestSnapshotRejectsWhatIsNotAnID(t *testing.T) {
	for _, id := range []string{"../sn1", "sn1/x", "sn1#x", "s 1", "sn1\n", ".", "%2e"} {
		f, s := withSnap(t, oneSnap("sn1", "golden", "available"))
		for _, args := range [][]string{
			{cloudArg, "snapshot", "delete", "--id=" + id, "--name=golden", "--confirm"},
			{cloudArg, "snapshot", "show", id},
		} {
			_, err := run(args...)
			if err == nil || !strings.Contains(err.Error(), "is not an id") || len(s.deletes) != 0 {
				t.Errorf("%q: %v", args, err)
			}
		}
		if calls := f.callsSnapshot(); len(calls) != 0 {
			t.Errorf("%q: requests were sent: %v", id, calls)
		}
	}
}

func TestSnapshotDeleteFailures(t *testing.T) {
	args := []string{cloudArg, "snapshot", "delete", "--id=sn1", "--name=golden", "--confirm"}

	f, s := withSnap(t, oneSnap("sn1", "golden", "available"))
	f.fail["GET "+snapPath+"/sn1"] = 0
	if _, err := run(args...); err == nil || !strings.Contains(err.Error(), "read snapshot sn1") || exitCodeOf(err) != 1 || len(s.deletes) != 0 {
		t.Errorf("unreadable: %v", err)
	}

	// bounded, so that a wait which should not happen fails here and not at
	// the timeout of the whole suite
	bounded := func() (string, error) { return runFor(2*time.Second, args...) }

	_, s = withSnap(t, oneSnap("sn1", "golden", "available"))
	s.refuse = http.StatusBadRequest
	if out, err := bounded(); err == nil || !strings.Contains(err.Error(), "delete snapshot sn1") || exitCodeOf(err) != 1 || strings.Contains(out, "snapshot deleted") {
		t.Errorf("refused: %v\n%s", err, out)
	}

	// gone between the read and the DELETE: not there, and not deleted by us
	_, s = withSnap(t, oneSnap("sn1", "golden", "available"))
	s.refuse = http.StatusNotFound
	if out, err := bounded(); err == nil || !strings.Contains(err.Error(), "disappeared before it was deleted") || exitCodeOf(err) != exitNotFound || strings.Contains(out, "snapshot deleted") {
		t.Errorf("disappeared: %v\n%s", err, out)
	}

	// Cinder fails the deletion: said at once, not waited on
	_, s = withSnap(t, oneSnap("sn1", "golden", "available"))
	s.stuck, s.after = true, oneSnap("sn1", "golden", "error_deleting")
	if out, err := bounded(); err == nil || !strings.Contains(err.Error(), "the DELETE was accepted, but") || !strings.Contains(err.Error(), "error_deleting") || strings.Contains(out, "snapshot deleted") {
		t.Errorf("error_deleting: %v\n%s", err, out)
	}

	// an answer without a snapshot is neither gone nor a crash
	_, s = withSnap(t, oneSnap("sn1", "golden", "available"))
	s.stuck, s.after = true, `{}`
	if out, err := bounded(); err == nil || !strings.Contains(err.Error(), "still there") || strings.Contains(out, "snapshot deleted") {
		t.Errorf("empty answer while waiting: %v\n%s", err, out)
	}

	// accepted but never gone: the cancelled wait must not read as a success
	_, s = withSnap(t, oneSnap("sn1", "golden", "available"))
	s.stuck = true
	if out, err := bounded(); err == nil || !strings.Contains(err.Error(), "the DELETE was accepted, but") || len(s.deletes) != 1 || strings.Contains(out, "snapshot deleted") {
		t.Errorf("stuck: %v %v\n%s", err, s.deletes, out)
	}
}

func TestSnapshotShow(t *testing.T) {
	f, s := withSnap(t, oneSnap("sn1", "gold en", "available"))
	out, err := run(cloudArg, "snapshot", "show", "sn1")
	if want := "snapshot=sn1 status=available size=80GiB volume=v1 created_at=\"2026-12-27T19:39:44Z\" name=\"gold en\"\n"; err != nil || out != want {
		t.Fatalf("%v\n%s", err, out)
	}
	out, err = run(cloudArg, "snapshot", "show", "sn1", "--json")
	var r snapshotRow
	if err != nil || json.Unmarshal([]byte(out), &r) != nil || r.ID != "sn1" || r.VolumeID != "v1" || r.SizeGiB != 80 {
		t.Fatalf("%v %+v\n%s", err, r, out)
	}
	if _, err := run("snapshot", "show", "sn1"); err == nil || !strings.Contains(err.Error(), "--cloud is required") {
		t.Errorf("no cloud: %v", err)
	}
	if _, err := run(cloudArg, "snapshot", "show", "sn2"); exitCodeOf(err) != exitNotFound {
		t.Errorf("absent: %v", err)
	}
	for _, c := range []struct{ body, want string }{
		{oneSnap("sn9", "x", "available"), `the answer is for snapshot "sn9"`},
		{oneSnap("", "x", "available"), "a snapshot without an id in the answer"},
		{`{}`, "the answer holds no snapshot"},
		{`{"snapshot":null}`, "the answer holds no snapshot"},
		{`{"snapshots":[]}`, "the answer holds no snapshot"},
	} {
		f.mu.Lock()
		s.body = c.body
		f.mu.Unlock()
		if out, err := run(cloudArg, "snapshot", "show", "sn1"); err == nil || exitCodeOf(err) != exitUnread ||
			!strings.Contains(err.Error(), c.want) || strings.Contains(out, "snapshot=") {
			t.Errorf("%s: %v\n%s", c.body, err, out)
		}
	}
	f.fail["GET "+snapPath+"/sn1"] = 0
	if _, err := run(cloudArg, "snapshot", "show", "sn1"); err == nil || exitCodeOf(err) != exitUnread {
		t.Errorf("unreadable: %v", err)
	}
}

func TestSnapshotList(t *testing.T) {
	f := newFake(t)
	out, err := run(cloudArg, "snapshot", "list")
	if err != nil || out != "0 snapshots\n" {
		t.Fatalf("empty: %v\n%s", err, out)
	}
	out, err = run(cloudArg, "snapshot", "list", "--json")
	if err != nil || !strings.Contains(out, `"count": 0`) || !strings.Contains(out, `"snapshots": []`) {
		t.Fatalf("empty json: %v\n%s", err, out)
	}
	f.snapsBody = `{"snapshots":[` + snapJSON("sn1", "a\nsnapshot=forged", "available") + `,` + snapJSON("sn2", "b", "error") + `]}`
	out, err = run(cloudArg, "snapshot", "list")
	if err != nil || strings.Count(out, "\n") != 3 || !strings.Contains(out, "snapshot=sn2 status=error size=80GiB volume=v1 ") || !strings.HasSuffix(out, "2 snapshots\n") {
		t.Fatalf("two: %v\n%s", err, out)
	}
	if _, err := run("snapshot", "list"); err == nil || !strings.Contains(err.Error(), "--cloud is required") {
		t.Errorf("no cloud: %v", err)
	}
}

func TestSnapshotListUnread(t *testing.T) {
	check := func(what string) {
		t.Helper()
		out, err := run(cloudArg, "snapshot", "list")
		if err == nil || exitCodeOf(err) != exitUnread || !strings.Contains(err.Error(), "UNREAD") || strings.Contains(out, "snapshot=") || strings.Contains(out, " snapshots\n") {
			t.Errorf("%s: %v\n%s", what, err, out)
		}
	}
	f := newFake(t)
	f.snapsBody = `{"snapshots":[` + snapJSON("sn1", "a", "available") + `,` + snapJSON("sn1", "a", "available") + `]}`
	check("twice")
	f.snapsBody = `{"snapshots":[` + snapJSON("", "a", "available") + `]}`
	check("no id")

	f.snapsBody = `{"snapshots":[` + snapJSON("sn1", "a", "available") + `]}`
	old := extractSnapshots
	extractSnapshots = func(pagination.Page) ([]snapshots.Snapshot, error) { return nil, errors.New("bad page") }
	check("decode")
	extractSnapshots = old

	f.fail["GET "+snapPath] = 0
	check("HTTP error")
}

func TestSnapshotSignInFailure(t *testing.T) {
	f := newFake(t)
	f.fail["POST /v3/auth/tokens"] = 0
	for args, code := range map[string]int{"list": exitUnread, "show sn1": exitUnread, "delete --id=sn1 --name=a": 1} {
		_, err := run(append([]string{cloudArg, "snapshot"}, strings.Fields(args)...)...)
		if err == nil || exitCodeOf(err) != code {
			t.Errorf("%s: %v (exit %d)", args, err, exitCodeOf(err))
		}
	}
}
