package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeTemp(t *testing.T, body string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(p, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
	return p
}

func fastPoll(t *testing.T) {
	t.Helper()
	pe, at := pollEvery, activeTimeout
	pollEvery, activeTimeout = time.Millisecond, 5*time.Second
	t.Cleanup(func() { pollEvery, activeTimeout = pe, at })
}

func TestConsoleOutputCannotDriveTheTerminalOrTheRunner(t *testing.T) {
	f := newFake(t)
	// Not f.console: the fake quotes it as Go does, and \x1b is no JSON.
	text, err := json.Marshal(map[string]string{"output": "a\x1b[2Jb\u202ec\n::error::boom\n  \t::add-mask::x\nx ##[error]y\r\ndone\rover"})
	if err != nil {
		t.Fatal(err)
	}
	f.override = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/compute/v2.1/servers/s1/action" {
			return false
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(text)
		return true
	}
	out, err := run(cloudArg, "server", "console", "--server=vm")
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"\x1b", "\u202e", "##[", "\r"} {
		if strings.Contains(out, bad) {
			t.Errorf("%q came through: %q", bad, out)
		}
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "::") {
			t.Errorf("a runner command came through: %q", line)
		}
	}
	for _, want := range []string{`a\u001b[2Jb\u202ec`, `\u003a:error::boom`, `\u0009::add-mask::x`, `#\u0023[error]y`, `done\u000dover`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %q", want, out)
		}
	}
}

func TestConsoleAsksForTheLinesGiven(t *testing.T) {
	f := newFake(t)
	var asked string
	f.override = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/compute/v2.1/servers/s1/action" {
			return false
		}
		b, _ := io.ReadAll(r.Body)
		asked = string(b)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"output":"x"}`))
		return true
	}
	if _, err := run(cloudArg, "server", "console", "--server=vm", "--lines=37"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(asked, `"length":37`) {
		t.Errorf("request = %s", asked)
	}
}

// createdMetadata is the metadata of the server request, "{}" when it has none.
func createdMetadata(t *testing.T, f *fakeCloud) string {
	t.Helper()
	_, body, _ := strings.Cut(strings.TrimPrefix(serverRequest(t, f), "POST "), " ")
	var req struct {
		Server struct {
			Metadata json.RawMessage `json:"metadata"`
		} `json:"server"`
	}
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	if req.Server.Metadata == nil {
		return "{}"
	}
	return string(req.Server.Metadata)
}

func TestDeleteWithGroupRemovesOnlyTheGroupCreateMade(t *testing.T) {
	cases := []struct {
		name, group, id, want string
		create                []string
		deleted               bool
	}{
		{"made by osvm", "vm-ssh", "g2", "security group deleted: vm-ssh", optArgs(), true},
		{"made by hand", "mine", "g7", "plan: keep security group mine (not recorded as made by osvm for this server)",
			[]string{cloudArg, "server", "create", "--name=vm", "--network=private-network", "--keypair=k", "--security-group=mine"}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fastDelete(t)
			f := newFake(t)
			f.groupsByName = map[string]string{c.group: `{"security_groups":[{"id":"` + c.id + `","name":"` + c.group + `"}]}`}
			if c.deleted {
				f.groupsByName = nil // create must not find it yet
			}
			out, err := run(c.create...)
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if !c.deleted && strings.Contains(out, "ssh-from=") {
				t.Errorf("an empty ssh-from is printed:\n%s", out)
			}
			meta := createdMetadata(t, f)
			f.groupsByName = map[string]string{c.group: `{"security_groups":[{"id":"` + c.id + `","name":"` + c.group + `"}]}`}
			f.serversBody = `{"servers":[{"id":"s1","name":"vm","status":"ACTIVE","metadata":` + meta + `,"security_groups":[{"name":"` + c.group + `"}]}]}`
			f.track, f.created = true, nil
			out, err = run(withArgs("--with-group", "--confirm")...)
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if !strings.Contains(out, c.want) {
				t.Errorf("missing %q in:\n%s", c.want, out)
			}
			got := strings.Join(f.deletes(), "|")
			if strings.Contains(got, "security-groups/"+c.id) != c.deleted {
				t.Errorf("metadata %s, deletes = %s", meta, got)
			}
		})
	}
}

func TestExtraNetworkIsTheOneNamed(t *testing.T) {
	answer := func(body string) func(http.ResponseWriter, *http.Request) bool {
		return func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != "/network/v2.0/networks" || r.URL.Query().Get("name") != "second" {
				return false
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(body))
			return true
		}
	}
	f := newFake(t)
	f.override = answer(`{"networks":[{"id":"n2","name":"second"}]}`)
	if out, err := run(optArgs("--extra-network=second")...); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if req := serverRequest(t, f); !strings.Contains(req, `"uuid":"n1"`) || !strings.Contains(req, `"uuid":"n2"`) {
		t.Errorf("want n1 and n2: %s", req)
	}
	f = newFake(t)
	f.override = answer(`{"networks":[{"id":"n2","name":"second"},{"id":"n3","name":"second"}]}`)
	_, err := run(optArgs("--extra-network=second")...)
	if err == nil || !strings.Contains(err.Error(), `network "second"`) {
		t.Errorf("an ambiguous name: %v", err)
	}
	if len(f.created) != 0 {
		t.Errorf("wrote: %v", f.created)
	}
}

// The literal bound: Nova takes 65535 bytes of base64, and 49149 bytes encode to
// 65532.
func TestUserDataBound(t *testing.T) {
	newFake(t)
	for n, ok := range map[int]bool{49149: true, 49150: false} {
		_, err := run(optArgs("--user-data-file="+writeTemp(t, strings.Repeat("a", n), 0o600), "--dry-run")...)
		if (err == nil) != ok {
			t.Errorf("%d bytes: %v", n, err)
		}
	}
}

func TestUserDataThatLooksEncodedReachesTheGuestUnchanged(t *testing.T) {
	f := newFake(t)
	body := base64.StdEncoding.EncodeToString([]byte("#!/bin/sh\ntrue\n"))
	if out, err := run(optArgs("--user-data-file=" + writeTemp(t, body, 0o600))...); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	want := `"user_data":"` + base64.StdEncoding.EncodeToString([]byte(body)) + `"`
	if req := serverRequest(t, f); !strings.Contains(req, want) {
		t.Errorf("request lacks %s: %s", want, req)
	}
}

func TestImageUploadFileMustBeANonEmptyRegularFile(t *testing.T) {
	f := newFake(t)
	paths := []string{writeTemp(t, "", 0o600), t.TempDir(), os.DevNull}
	for _, p := range paths {
		_, err := run(cloudArg, "image", "upload", "--file="+p, "--name=n")
		if err == nil || !strings.Contains(err.Error(), "not a non-empty regular file") {
			t.Errorf("%s: %v", p, err)
		}
	}
	if os.Getuid() > 0 {
		// the open error itself, not what reading a file that never opened says
		_, err := run(cloudArg, "image", "upload", "--file="+writeTemp(t, "x", 0), "--name=n")
		if !errors.Is(err, fs.ErrPermission) {
			t.Errorf("unreadable file: %v", err)
		}
	}
	if f.callCount("POST /v3/auth/tokens") != 0 {
		t.Error("reached the cloud")
	}
	_, err := run(cloudArg, "image", "upload", "--file=f", "--sums-url=https://h/s", "--name=n")
	if err == nil || !strings.Contains(err.Error(), "excludes") {
		t.Errorf("--file with --sums-url: %v", err)
	}
}

// The path may name other bytes by the time of the upload; those hashed are
// what must arrive, or the image goes.
func TestImageUploadOfOtherBytesThanHashedDeletesTheImage(t *testing.T) {
	f := newFake(t)
	base := publisher(t, sha(imgBody)+"  img.qcow2\n", 200)
	other := writeTemp(t, "other bytes", 0o600)
	old := openImage
	openImage = func(string) (*os.File, error) { return os.Open(other) }
	t.Cleanup(func() { openImage = old })
	out, err := run(imgArgs(base, t.TempDir())...)
	if err == nil || !strings.Contains(err.Error(), "changed after it was hashed") || !strings.Contains(err.Error(), "was deleted") {
		t.Fatalf("%v\n%s", err, out)
	}
	if d := f.deletes(); len(d) != 1 || d[0] != "DELETE /image/v2/images/img1" {
		t.Errorf("deletes = %v", d)
	}
}

// gophercloud sends the body again after a new token; the hash must start over.
func TestImageUploadSurvivesAResendAfterA401(t *testing.T) {
	f := newFake(t)
	fastPoll(t)
	refused := false
	f.override = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodPut || refused {
			return false
		}
		refused = true
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusUnauthorized)
		return true
	}
	out, err := run(cloudArg, "image", "upload", "--file="+writeTemp(t, imgBody, 0o600), "--name=n")
	if err != nil || !refused {
		t.Fatalf("refused=%v %v\n%s", refused, err, out)
	}
	if all := strings.Join(f.created, "\n"); !strings.Contains(all, imgBody) {
		t.Errorf("the body did not arrive: %s", all)
	}
}

func TestImageUploadRemovesOnlyAnImageThatCannotBeUsed(t *testing.T) {
	cases := []struct {
		name, fail, state, want string
		deletes                 int
	}{
		{"upload fails", "PUT /image/v2/images/img1/file", "", "img1, created by this run, was deleted", 1},
		{"killed", "", "killed", "img1, created by this run, was deleted", 1},
		{"deleted", "", "deleted", "ended deleted", 0},
		{"status unread", "GET /image/v2/images/img1", "", "image status", 0},
		{"create fails", "POST /image/v2/images", "", "500", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFake(t)
			fastPoll(t)
			if c.fail != "" {
				f.fail[c.fail] = 0
			}
			if c.state != "" {
				f.imgStates = []string{c.state}
			}
			out, err := run(cloudArg, "image", "upload", "--file="+writeTemp(t, imgBody, 0o600), "--name=n")
			if err == nil || !strings.Contains(out+err.Error(), c.want) {
				t.Fatalf("err = %v, want %q\n%s", err, c.want, out)
			}
			if d := f.deletes(); len(d) != c.deletes {
				t.Errorf("deletes = %v", d)
			}
		})
	}
	f := newFake(t)
	f.fail["PUT /image/v2/images/img1/file"] = 0
	f.fail["DELETE /image/v2/images/img1"] = 0
	_, err := run(cloudArg, "image", "upload", "--file="+writeTemp(t, imgBody, 0o600), "--name=n")
	if err == nil || !strings.Contains(err.Error(), "was not deleted") {
		t.Errorf("a failed cleanup: %v", err)
	}
}
