package main

import (
	"net/http"
	"strings"
	"testing"
)

const taggedList = `{"servers":[{"id":"s1","name":"vm","status":"ACTIVE","tags":["zeta","offload"]},{"id":"s2","name":"vm2","status":"ACTIVE","tags":["offload","zeta"]}]}`

// tagFake records what the listing and the tag calls ask of Nova.
type tagFake struct {
	queries, anys, versions []string
	writes                  []string // "METHOD escaped-path version"
}

func newTagFake(t *testing.T, list string, status int) (*fakeCloud, *tagFake) {
	t.Helper()
	f := newFake(t)
	rec := &tagFake{}
	f.override = func(w http.ResponseWriter, r *http.Request) bool {
		v := r.Header.Get("X-OpenStack-Nova-API-Version")
		switch {
		case r.Method == "GET" && r.URL.Path == "/compute/v2.1/servers/detail":
			f.mu.Lock()
			rec.queries = append(rec.queries, r.URL.Query().Get("tags"))
			rec.versions = append(rec.versions, v)
			rec.anys = append(rec.anys, r.URL.Query().Get("tags-any"))
			f.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(list))
			return true
		case strings.Contains(r.URL.Path, "/tags/"):
			f.mu.Lock()
			rec.writes = append(rec.writes, r.Method+" "+r.URL.EscapedPath()+" "+v)
			f.mu.Unlock()
			w.WriteHeader(status)
			return true
		}
		return false
	}
	return f, rec
}

func TestServerListTagFilter(t *testing.T) {
	_, rec := newTagFake(t, taggedList, 0)
	out, err := run(cloudArg, "server", "list", "--tag", "offload", "--tag=zeta")
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.queries) != 1 || rec.queries[0] != "offload,zeta" || rec.anys[0] != "" || rec.versions[0] != "2.26" {
		t.Fatalf("queries=%q anys=%q versions=%q", rec.queries, rec.anys, rec.versions)
	}
	for _, want := range []string{"project: demo (p1)", "server vm id=s1", "server vm2 id=s2", "tags=offload,zeta\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	for _, not := range []string{"network ", "flavor ", "image ", "keypair k ", "secgroup default"} {
		if strings.Contains(out, "\n"+not) {
			t.Errorf("a server listing shows %q:\n%s", not, out)
		}
	}
}

// --any asks Nova for tags-any, never tags, and keeps a server carrying only
// one of the asked tags.
func TestServerListTagFilterAny(t *testing.T) {
	_, rec := newTagFake(t, `{"servers":[{"id":"s1","name":"vm","tags":["offload"]},{"id":"s2","name":"vm2","tags":["other","zeta"]}]}`, 0)
	out, err := run(cloudArg, "server", "list", "--any", "--tag", "offload", "--tag=zeta")
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.anys) != 1 || rec.anys[0] != "offload,zeta" || rec.queries[0] != "" || rec.versions[0] != "2.26" {
		t.Fatalf("anys=%q tags=%q versions=%q", rec.anys, rec.queries, rec.versions)
	}
	if !strings.Contains(out, "server vm id=s1") || !strings.Contains(out, "server vm2 id=s2") {
		t.Errorf("missing a server:\n%s", out)
	}
}

func TestServerListAnyNeedsTag(t *testing.T) {
	_, rec := newTagFake(t, taggedList, 0)
	out, err := run(cloudArg, "server", "list", "--any")
	if err == nil || !strings.Contains(err.Error(), "--any needs at least one --tag") {
		t.Fatalf("err=%v out=%s", err, out)
	}
	if len(rec.versions) != 0 {
		t.Errorf("the cloud was asked: %q", rec.versions)
	}
}

// In OR mode a listed server carrying none of the tags still fails the listing,
// even after one that matches.
func TestServerListAnyFilterIgnoredByCloud(t *testing.T) {
	for name, list := range map[string]string{
		"other tags": `{"servers":[{"id":"s0","name":"vm0","tags":["zeta"]},{"id":"s1","name":"vm","tags":["other","Offload"]}]}`,
		"no tags":    `{"servers":[{"id":"s1","name":"vm"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			newTagFake(t, list, 0)
			out, err := run(cloudArg, "server", "list", "--any", "--tag=offload", "--tag=zeta")
			if err == nil || !strings.Contains(err.Error(), "without any of the tags") {
				t.Fatalf("err=%v out=%s", err, out)
			}
			if strings.Contains(out, "server vm") {
				t.Fatalf("printed a server: %s", out)
			}
		})
	}
}

// newPagedTagFake serves the listing in two pages. The next link repeats the
// first request's query plus a marker, as Nova's does.
func newPagedTagFake(t *testing.T, page1, page2 string) *tagFake {
	t.Helper()
	f, rec := newTagFake(t, "", 0)
	f.override = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != "GET" || r.URL.Path != "/compute/v2.1/servers/detail" {
			return false
		}
		q := r.URL.Query()
		f.mu.Lock()
		rec.queries = append(rec.queries, q.Get("tags"))
		rec.anys = append(rec.anys, q.Get("tags-any"))
		rec.versions = append(rec.versions, r.Header.Get("X-OpenStack-Nova-API-Version"))
		f.mu.Unlock()
		body := `{"servers":` + page2 + `}`
		switch q.Get("marker") {
		case "":
			q.Set("marker", "m1")
			body = `{"servers":` + page1 + `,"servers_links":[{"rel":"next","href":"` + f.srv.URL + r.URL.Path + "?" + q.Encode() + `"}]}`
		case "m1":
		default:
			body = `{"servers":[]}`
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
		return true
	}
	return rec
}

// Every page of an --any listing is asked with tags-any at 2.26 and listed, and
// a later page is held to the same check as the first.
func TestServerListAnyTwoPages(t *testing.T) {
	const page1 = `[{"id":"s1","name":"vm","tags":["offload"]}]`
	for name, c := range map[string]struct {
		page2, err string
	}{
		"both pages match":      {page2: `[{"id":"s2","name":"vm2","tags":["zeta"]}]`},
		"page 2 carries no tag": {page2: `[{"id":"s2","name":"vm2","tags":["other"]}]`, err: "without any of the tags"},
	} {
		t.Run(name, func(t *testing.T) {
			rec := newPagedTagFake(t, page1, c.page2)
			out, err := run(cloudArg, "server", "list", "--any", "--tag=offload", "--tag=zeta")
			if len(rec.anys) != 2 {
				t.Fatalf("%d requests, want 2: err=%v", len(rec.anys), err)
			}
			for i := range rec.anys {
				if rec.anys[i] != "offload,zeta" || rec.queries[i] != "" || rec.versions[i] != "2.26" {
					t.Errorf("request %d: anys=%q tags=%q versions=%q", i+1, rec.anys, rec.queries, rec.versions)
				}
			}
			if c.err == "" {
				if err != nil || !strings.Contains(out, "server vm id=s1") || !strings.Contains(out, "server vm2 id=s2") {
					t.Errorf("err=%v out=%s", err, out)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.err) || !strings.Contains(err.Error(), `id="s2"`) {
				t.Errorf("err=%v out=%s", err, out)
			}
			if strings.Contains(out, "server vm") {
				t.Errorf("printed a server: %s", out)
			}
		})
	}
}

func TestServerList(t *testing.T) {
	_, rec := newTagFake(t, taggedList, 0)
	out, err := run(cloudArg, "server", "list")
	if err != nil || !strings.Contains(out, "server vm2 id=s2") || rec.queries[0] != "" {
		t.Fatalf("err=%v queries=%q out=%s", err, rec.queries, out)
	}
	if _, err := run("server", "list"); err == nil || !strings.Contains(err.Error(), "--cloud is required") {
		t.Errorf("no cloud: %v", err)
	}
	if _, err := run(cloudArg, "server", "list", "x"); err == nil {
		t.Error("an argument was accepted")
	}
	f := newFake(t)
	f.fail["GET /compute/v2.1/servers/detail"] = 0
	if out, err := run(cloudArg, "server", "list"); err == nil || strings.Contains(out, "project:") {
		t.Errorf("listing error: err=%v out=%s", err, out)
	}
	f.denyAuth = true
	if _, err := run(cloudArg, "server", "list"); err == nil || !strings.Contains(err.Error(), "authenticate") {
		t.Errorf("auth err=%v", err)
	}
}

// Nothing the cloud sends may start a line of the listing or reach the terminal.
func TestServerListCleansEveryField(t *testing.T) {
	const x = `x\nserver forged id=f\u001b`
	newTagFake(t, `{"servers":[{"id":"`+x+`","name":"`+x+`","status":"`+x+`","key_name":"`+x+`",`+
		`"security_groups":[{"name":"`+x+`"}],"addresses":{"`+x+`":[{"addr":"`+x+`"}]},"tags":["`+x+`"]},`+
		`{"id":"s2","name":"old"}]}`, 0)
	out, err := run(cloudArg, "server", "list")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "\nserver forged") || strings.Contains(out, "\x1b") || strings.Count(out, "\n") != 3 {
		t.Errorf("forged or raw output:\n%q", out)
	}
	if !strings.Contains(out, "server old id=s2") || !strings.Contains(out, "tags=\n") {
		t.Errorf("plain server:\n%q", out)
	}
}

// A cloud that ignores the filter must not have its whole list read as matches.
func TestServerListTagFilterIgnoredByCloud(t *testing.T) {
	for name, list := range map[string]string{
		"other tags": `{"servers":[{"id":"s1","name":"vm","tags":["offload"]}]}`,
		"no tags":    `{"servers":[{"id":"s1","name":"vm"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			newTagFake(t, list, 0)
			out, err := run(cloudArg, "server", "list", "--tag=offload", "--tag=zeta")
			if err == nil || !strings.Contains(err.Error(), "did not apply the filter") {
				t.Fatalf("err=%v out=%s", err, out)
			}
			if strings.Contains(out, "server vm") {
				t.Fatalf("printed a server: %s", out)
			}
		})
	}
}

func TestTagRefusals(t *testing.T) {
	long := strings.Repeat("é", 61)
	bad := []string{"", ".", "..", "a/b", "a,b", "a\nb", "\xff", long}
	for _, tag := range bad {
		f, rec := newTagFake(t, taggedList, 204)
		for _, args := range [][]string{
			{cloudArg, "server", "list", "--tag=" + tag},
			{cloudArg, "server", "tag", "remove", "--id=s1", "--server=vm", "--tag=" + tag, "--confirm"},
		} {
			if _, err := run(args...); err == nil || !strings.Contains(err.Error(), "--tag") {
				t.Errorf("%q: err=%v", args, err)
			}
		}
		if len(rec.writes)+len(rec.queries)+f.callCount("POST /v3/auth/tokens") != 0 {
			t.Errorf("tag %q reached the cloud", tag)
		}
	}
	if err := validateTag(strings.Repeat("é", 60)); err != nil {
		t.Errorf("60 characters refused: %v", err)
	}
}

func TestTagTargetRefusals(t *testing.T) {
	for name, c := range map[string]struct {
		args []string
		want string
	}{
		"no cloud":   {[]string{"server", "tag", "add", "--id=s1", "--server=vm", "--tag=t"}, "--cloud is required"},
		"no id":      {[]string{cloudArg, "server", "tag", "add", "--server=vm", "--tag=t"}, "are required"},
		"no name":    {[]string{cloudArg, "server", "tag", "add", "--id=s1", "--tag=t"}, "are required"},
		"wildcard":   {[]string{cloudArg, "server", "tag", "add", "--id=s1", "--server=v*", "--tag=t"}, "no wildcard"},
		"odd id":     {[]string{cloudArg, "server", "tag", "add", "--id=s1/..", "--server=vm", "--tag=t"}, "a server id holds"},
		"unknown id": {[]string{cloudArg, "server", "tag", "add", "--id=s9", "--server=vm", "--tag=t", "--confirm"}, "no server has id"},
		"wrong name": {[]string{cloudArg, "server", "tag", "add", "--id=s2", "--server=vm", "--tag=t", "--confirm"}, "refusing"},
		"argument":   {[]string{cloudArg, "server", "tag", "add", "x"}, "unknown command"},
	} {
		t.Run(name, func(t *testing.T) {
			_, rec := newTagFake(t, taggedList, 201)
			_, err := run(c.args...)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err=%v", err)
			}
			if len(rec.writes) != 0 {
				t.Fatalf("wrote %q", rec.writes)
			}
		})
	}
}

func TestTagWrites(t *testing.T) {
	for name, c := range map[string]struct {
		verb, tag, out, write string
		confirm               bool
		status                int
	}{
		"add dry run":    {"add", "new", "plan: add tag \"new\" to server vm id=s1 status=ACTIVE tags=offload,zeta\ndry run", "", false, 201},
		"remove dry run": {"remove", "zeta", "plan: remove tag \"zeta\" from server vm", "", false, 204},
		"add":            {"add", "a b?#%2e", `tag added: "a b?#%2e" to server vm id=s1`, "PUT /compute/v2.1/servers/s1/tags/a%20b%3F%23%252e 2.26", true, 201},
		"remove":         {"remove", "zeta", `tag removed: "zeta" from server vm id=s1`, "DELETE /compute/v2.1/servers/s1/tags/zeta 2.26", true, 204},
		"add present":    {"add", "zeta", "nothing to do: server vm id=s1 tags=offload,zeta\n", "", true, 204},
		"remove absent":  {"remove", "new", "nothing to do: server vm id=s1", "", true, 204},
	} {
		t.Run(name, func(t *testing.T) {
			_, rec := newTagFake(t, taggedList, c.status)
			args := []string{cloudArg, "server", "tag", c.verb, "--id=s1", "--server=vm", "--tag=" + c.tag}
			if c.confirm {
				args = append(args, "--confirm")
			}
			out, err := run(args...)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out, c.out) {
				t.Errorf("missing %q in:\n%s", c.out, out)
			}
			if got := strings.Join(rec.writes, ";"); got != c.write {
				t.Errorf("writes %q, want %q", got, c.write)
			}
		})
	}
}

func TestTagFailures(t *testing.T) {
	for _, verb := range []string{"add", "remove"} {
		tag := map[string]string{"add": "new", "remove": "zeta"}[verb]
		_, _ = newTagFake(t, taggedList, 409)
		out, err := run(cloudArg, "server", "tag", verb, "--id=s1", "--server=vm", "--tag="+tag, "--confirm")
		if err == nil || !strings.Contains(err.Error(), verb+" tag on vm") || strings.Contains(out, "tag added") || strings.Contains(out, "tag removed") {
			t.Errorf("%s: err=%v out=%s", verb, err, out)
		}
		f := newFake(t)
		f.fail["GET /compute/v2.1/servers/detail"] = 0
		// A failed listing is an unread answer, never "there is no such server".
		if _, err := run(cloudArg, "server", "tag", verb, "--id=s1", "--server=vm", "--tag="+tag); err == nil || strings.Contains(err.Error(), "no server has id") {
			t.Errorf("%s: listing error swallowed: %v", verb, err)
		}
		f.denyAuth = true
		if _, err := run(cloudArg, "server", "tag", verb, "--id=s1", "--server=vm", "--tag="+tag); err == nil || !strings.Contains(err.Error(), "authenticate") {
			t.Errorf("%s: auth err=%v", verb, err)
		}
	}
	for _, args := range [][]string{{cloudArg, "server", "tag"}} {
		out, err := run(args...)
		if err != nil || !strings.Contains(out, "Available Commands") {
			t.Errorf("%q: err=%v out=%s", args, err, out)
		}
	}
}
