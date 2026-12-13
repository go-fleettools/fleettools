package main

import (
	"strings"
	"testing"
)

// users/X/repos lists PUBLIC repositories only, even for the token holder: when
// the owner is the authenticated login the listing is user/repos?affiliation=owner.
func TestRemoteTokenHolderUserListsThroughAffiliationOwner(t *testing.T) {
	f := newFake(t)
	pub := fakeRepo{full: "bob/pub", files: map[string]string{".github/workflows/ci.yml": wfClean}}
	priv := fakeRepo{full: "bob/priv", files: map[string]string{".github/workflows/ci.yml": wfClean}}
	f.add(pub)
	f.add(priv)
	f.route("/orgs/bob/repos?type=all&per_page=100", 404, `{"message":"Not Found"}`)
	f.route("/user", 200, `{"login":"Bob"}`)
	f.route("/user/repos?affiliation=owner&per_page=100", 200, "["+pub.info()+","+priv.info()+"]")
	f.list("users", "bob", pub) // the public-only view, which must NOT be used
	code, out, errs := remoteRun(t, f, "bob")
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errs)
	}
	if !f.seen("/user/repos?affiliation=owner&per_page=100") {
		t.Fatalf("the authenticated listing was not used: %v", f.paths)
	}
	if f.seen("/users/bob/repos?per_page=100") {
		t.Fatalf("the public-only listing was used for the token holder: %v", f.paths)
	}
	mustHave(t, out, "bob/priv OK", "bob/pub OK")
	if strings.Contains(out, "PUBLIC-ONLY") {
		t.Fatalf("the token holder's listing is labelled public-only:\n%s", out)
	}
}

// An owner that is not the token holder is listed through users/X/repos, and the
// output says so, in text and in JSON.
func TestRemoteOtherUserListingIsMarkedPublicOnly(t *testing.T) {
	for _, asJSON := range []bool{false, true} {
		f := newFake(t)
		b := fakeRepo{full: "bob/mine", files: map[string]string{".github/workflows/ci.yml": wfClean}}
		f.add(b)
		f.route("/orgs/bob/repos?type=all&per_page=100", 404, `{"message":"Not Found"}`)
		f.route("/user", 200, `{"login":"alice"}`)
		f.list("users", "bob", b)
		args := []string{"bob"}
		if asJSON {
			args = []string{"--json", "bob"}
		}
		code, out, errs := remoteRun(t, f, args...)
		if code != 0 {
			t.Fatalf("json=%v: exit %d, stderr %q", asJSON, code, errs)
		}
		if f.seen("/user/repos?affiliation=owner&per_page=100") {
			t.Fatalf("json=%v: another user was listed through the token holder's endpoint", asJSON)
		}
		want := "PUBLIC-ONLY bob"
		if asJSON {
			want = `"public_only": [` + "\n    \"bob\"\n  ]"
		}
		if !strings.Contains(out, want) {
			t.Fatalf("json=%v: output does not say the listing is public-only (%q):\n%s", asJSON, want, out)
		}
	}
}

// When the login cannot be read the owner is not known to be the token holder:
// the listing is labelled public-only, never silently complete.
func TestRemoteUnreadableLoginMarksPublicOnly(t *testing.T) {
	f := newFake(t)
	b := fakeRepo{full: "bob/mine", files: map[string]string{".github/workflows/ci.yml": wfClean}}
	f.add(b)
	f.route("/orgs/bob/repos?type=all&per_page=100", 404, `{"message":"Not Found"}`)
	f.route("/user", 500, `{}`)
	f.list("users", "bob", b)
	_, out, _ := remoteRun(t, f, "bob")
	if !strings.Contains(out, "PUBLIC-ONLY bob") {
		t.Fatalf("no public-only label:\n%s", out)
	}
}

// An organisation listing is not public-only and carries no label.
func TestRemoteOrgListingHasNoPublicOnlyLabel(t *testing.T) {
	f := newFake(t)
	a := fakeRepo{full: "acme/a", files: map[string]string{".github/workflows/ci.yml": wfClean}}
	f.add(a)
	f.list("orgs", "acme", a)
	_, out, _ := remoteRun(t, f, "acme")
	if strings.Contains(out, "PUBLIC-ONLY") || f.seen("/user") {
		t.Fatalf("an organisation was treated as a user:\n%s\n%v", out, f.paths)
	}
}

// The owner-level UNREAD row is a failed listing, not a repository.
func TestRemoteOwnerUnreadRowIsNotCountedAsARepository(t *testing.T) {
	f := newFake(t)
	a := fakeRepo{full: "acme/a", files: map[string]string{".github/workflows/ci.yml": wfClean}}
	f.add(a)
	f.route("/orgs/acme/repos?type=all&per_page=100", 200, "["+a.info()+"]")
	f.routes["/orgs/acme/repos?type=all&per_page=100"] = fakeResp{200, "[" + a.info() + "]", `<` + f.srv.URL + `/orgs/acme/repos?type=all&per_page=100&page=2>; rel="next"`}
	f.route("/orgs/acme/repos?type=all&per_page=100&page=2", 404, `{"message":"Not Found"}`)
	code, out, _ := remoteRun(t, f, "acme")
	if code != 2 {
		t.Fatalf("exit %d, want 2", code)
	}
	mustHave(t, out, "UNREAD acme 404", "TOTAL acme repos=1 ok=1 findings=0 (HIGH 0, MEDIUM 0, INFO 0) skipped-archived=0 skipped-fork=0 unread=1")
}
