package main

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// secretValue stands for the credential: no output and no error may hold it,
// its start, or its length.
const secretValue = "U0VDUkVULXZhbHVl+/=-_x9"

const fillTemplate = "#cloud-config\ncontent = \"@ENCODED_JIT_CONFIG@\"\n"

func noKeyArgs(extra ...string) []string {
	return append([]string{cloudArg, "server", "create", "--name=vm", "--network=private-network",
		"--ssh-from=192.168.1.94/32"}, extra...)
}

func posixModes(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("windows reports no private mode, so a value file is always refused there")
	}
}

func assertNoSecret(t *testing.T, texts ...string) {
	t.Helper()
	for _, s := range texts {
		for _, bad := range []string{secretValue[:6], base64.StdEncoding.EncodeToString([]byte(secretValue))[:8]} {
			if strings.Contains(s, bad) {
				t.Errorf("value disclosed:\n%s", s)
			}
		}
	}
}

func TestCreateNoKeySendsNoKeyName(t *testing.T) {
	f := newFake(t)
	out, err := run(noKeyArgs("--no-key")...)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if req := serverRequest(t, f); strings.Contains(req, "key_name") {
		t.Errorf("key_name sent: %s", req)
	}
	for _, c := range f.created {
		if strings.Contains(c, "os-keypairs") {
			t.Errorf("a keypair was imported: %s", c)
		}
	}
	if !strings.Contains(out, "keypair=none") {
		t.Errorf("output lacks keypair=none:\n%s", out)
	}
}

func TestCreateWithKeypairSendsItAndSaysNoNone(t *testing.T) {
	f := newFake(t)
	out, err := run(noKeyArgs("--keypair=k")...)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if req := serverRequest(t, f); !strings.Contains(req, `"key_name":"k"`) {
		t.Errorf("key_name missing: %s", req)
	}
	if strings.Contains(out, "keypair=none") || strings.Contains(out, "user-data-fill") {
		t.Errorf("unasked lines:\n%s", out)
	}
}

func TestCreateKeyChoiceIsExactlyOne(t *testing.T) {
	f := newFake(t)
	const three = "exactly one of --pubkey-file, --keypair and --no-key"
	for _, c := range []struct {
		args []string
		want string
	}{
		{nil, three},
		{[]string{"--no-key", "--keypair=k"}, three},
		{[]string{"--no-key", "--pubkey-file=x"}, three},
		{[]string{"--keypair=k", "--pubkey-file=x"}, "exactly one of --pubkey-file and --keypair is required"},
		{[]string{"--no-key", "--keypair=k", "--pubkey-file=x"}, three},
	} {
		_, err := run(noKeyArgs(c.args...)...)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: %v", c.args, err)
		}
	}
	if len(f.created) != 0 {
		t.Errorf("written: %v", f.created)
	}
}

func TestCreateUserDataFill(t *testing.T) {
	posixModes(t)
	f := newFake(t)
	tmpl := writeTemp(t, fillTemplate, 0o600)
	val := writeTemp(t, secretValue+"\n", 0o600)
	args := noKeyArgs("--no-key", "--user-data-file="+tmpl, "--user-data-fill=ENCODED_JIT_CONFIG="+val)
	// The value must reach no temporary file, log line or environment variable.
	scratch := t.TempDir()
	t.Setenv("TMPDIR", scratch)
	var logged bytes.Buffer
	prevLog := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(prevLog) })

	dry, err := run(append(args, "--dry-run")...)
	if err != nil {
		t.Fatalf("%v\n%s", err, dry)
	}
	if len(f.created) != 0 {
		t.Fatalf("dry run wrote: %v", f.created)
	}
	out, err := run(args...)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	want := strings.Replace(fillTemplate, "@ENCODED_JIT_CONFIG@", secretValue, 1)
	if req := serverRequest(t, f); !strings.Contains(req, `"`+base64.StdEncoding.EncodeToString([]byte(want))+`"`) {
		t.Errorf("filled user_data not sent: %s", req)
	}
	for _, o := range []string{dry, out} {
		assertNoSecret(t, o)
		// The size is the template's, whatever the value's.
		for _, line := range []string{"plan: user-data-fill=ENCODED_JIT_CONFIG\n", fmt.Sprintf("bytes=%d ", len(fillTemplate))} {
			if !strings.Contains(o, line) {
				t.Errorf("missing %q in:\n%s", line, o)
			}
		}
	}
	if got, err := os.ReadFile(tmpl); err != nil || string(got) != fillTemplate {
		t.Errorf("the template file changed: %q %v", got, err)
	}
	assertNoSecret(t, logged.String(), strings.Join(os.Environ(), "\n"), strings.Join(os.Args, "\n"))
	if left, err := os.ReadDir(scratch); err != nil || len(left) != 0 {
		t.Errorf("temporary files: %v %v", left, err)
	}
}

func TestCreateUserDataFillRefusals(t *testing.T) {
	posixModes(t)
	f := newFake(t)
	calls := 0
	f.override = func(http.ResponseWriter, *http.Request) bool { calls++; return false }

	tmpl := writeTemp(t, fillTemplate, 0o600)
	twice := writeTemp(t, fillTemplate+"@ENCODED_JIT_CONFIG@", 0o600)
	good := writeTemp(t, secretValue, 0o600)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(good, link); err != nil {
		t.Fatal(err)
	}
	group, other := writeTemp(t, secretValue, 0o600), writeTemp(t, secretValue, 0o600)
	unreadable := writeTemp(t, secretValue, 0o600)
	for p, m := range map[string]os.FileMode{group: 0o640, other: 0o604, unreadable: 0o000} {
		if err := os.Chmod(p, m); err != nil {
			t.Fatal(err)
		}
	}
	const private = "want a regular file, not a symlink"
	const alphabet = "base64 characters only"
	fill := func(p string) string { return "ENCODED_JIT_CONFIG=" + p }
	cases := []struct{ template, spec, want string }{
		{tmpl, "ENCODED_JIT_CONFIG", "want NAME=FILE"},
		{tmpl, "A.B=" + good, "want NAME=FILE"},
		{tmpl, "=" + good, "want NAME=FILE"},
		{tmpl, "OTHER=" + good, "exactly once, not 0 times"},
		{twice, fill(good), "exactly once, not 2 times"},
		{writeTemp(t, fillTemplate+"@OTHER_ONE@", 0o600), fill(good), "@OTHER_ONE@ is left unfilled"},
		{tmpl, fill(filepath.Join(t.TempDir(), secretValue[:6])), "no such file"},
		{tmpl, fill(link), private},
		{tmpl, fill(t.TempDir()), private},
		{tmpl, fill(group), private},
		{tmpl, fill(other), private},
		{tmpl, fill(writeTemp(t, "", 0o600)), alphabet},
		{tmpl, fill(writeTemp(t, "\n", 0o600)), alphabet},
		{tmpl, fill(writeTemp(t, secretValue+"\n\n", 0o600)), alphabet},
		{tmpl, fill(writeTemp(t, secretValue+`"`, 0o600)), alphabet},
		{tmpl, fill(writeTemp(t, secretValue+"\r\n", 0o600)), alphabet},
		{tmpl, fill(writeTemp(t, secretValue+"@", 0o600)), alphabet},
		{tmpl, fill(writeTemp(t, secretValue+strings.Repeat("a", maxUserData), 0o600)), "exceeds 49149 bytes"},
	}
	if os.Geteuid() != 0 {
		cases = append(cases, struct{ template, spec, want string }{tmpl, fill(unreadable), "permission denied"})
	}
	for _, c := range cases {
		out, err := run(noKeyArgs("--no-key", "--user-data-file="+c.template, "--user-data-fill="+c.spec)...)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: want %q, got %v", c.spec, c.want, err)
			continue
		}
		assertNoSecret(t, out, err.Error())
	}
	_, err := run(noKeyArgs("--no-key", "--user-data-fill="+fill(good))...)
	if err == nil || !strings.Contains(err.Error(), "needs --user-data-file") {
		t.Errorf("fill without a file: %v", err)
	}
	if calls != 0 {
		t.Errorf("%d cloud calls before a refusal", calls)
	}
}

// A template whose @ signs touch a placeholder used to have the value matched
// as a left-over placeholder, and printed. The template holds no placeholder
// but @JIT@ itself, so each is filled, and no stream and no error holds the
// value.
func TestFillNeverPrintsTheValueBesideAtSigns(t *testing.T) {
	posixModes(t)
	// Letters, digits and _ only: what the placeholder pattern would match.
	const value = "TOPsecret_Value_0123456789"
	val := writeTemp(t, value, 0o600)
	for _, template := range []string{"@@JIT@@", "@@JIT@tail@", "@head_@JIT@@"} {
		f := newFake(t)
		tmpl := writeTemp(t, template, 0o600)
		for _, extra := range [][]string{{"--dry-run"}, nil} {
			args := noKeyArgs(append([]string{"--no-key", "--user-data-file=" + tmpl, "--user-data-fill=JIT=" + val}, extra...)...)
			cmd := RootCmd()
			var stdout, stderr bytes.Buffer
			cmd.SetOut(&stdout)
			cmd.SetErr(&stderr)
			cmd.SetArgs(args)
			err := cmd.Execute()
			said := stdout.String() + stderr.String()
			if err != nil {
				said += err.Error()
			}
			if strings.Contains(said, value[:8]) {
				t.Errorf("%s %v: value disclosed:\n%s", template, extra, said)
			}
			if err != nil {
				t.Errorf("%s %v: %v", template, extra, err)
			}
		}
		sent := base64.StdEncoding.EncodeToString([]byte(strings.Replace(template, "@JIT@", value, 1)))
		if req := serverRequest(t, f); !strings.Contains(req, `"`+sent+`"`) {
			t.Errorf("%s: not filled: %s", template, req)
		}
	}
}

// Every mark is replaced in one pass over the template, in its order there,
// whatever the order of the flags.
func TestFillUserDataOnePass(t *testing.T) {
	posixModes(t)
	a := writeTemp(t, "B_B", 0o600)
	b := writeTemp(t, "bbb", 0o600)
	got, err := fillUserData([]byte("x @A@ y @B@ z"), []string{"B=" + b, "A=" + a})
	if err != nil || string(got) != "x B_B y bbb z" {
		t.Errorf("%q %v", got, err)
	}
	// Filled, "@@A@@" spells @B_B@: no name is searched for in what a value made.
	if got, err := fillUserData([]byte("@@A@@"), []string{"A=" + a}); err != nil || string(got) != "@B_B@" {
		t.Errorf("%q %v", got, err)
	}
	for _, c := range []struct {
		template string
		fills    []string
	}{
		{"@A@B@", []string{"A=" + a, "B=" + b}},
		{"@A@", []string{"A=" + a, "A=" + a}},
	} {
		func() {
			// Two marks on the same bytes are refused, not sliced.
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("%s %v: panic instead of a refusal: %v", c.template, c.fills, r)
				}
			}()
			if _, err := fillUserData([]byte(c.template), c.fills); err == nil || !strings.Contains(err.Error(), "overlaps") {
				t.Errorf("%s %v: %v", c.template, c.fills, err)
			}
		}()
	}
}

// Without --user-data-fill the user data is sent as it is: what looks like a
// placeholder in it is nobody's business.
func TestFillUserDataWithoutFillsKeepsPlaceholders(t *testing.T) {
	const template = "mail=someone@example@ x=@A@"
	if got, err := fillUserData([]byte(template), nil); err != nil || string(got) != template {
		t.Errorf("%q %v", got, err)
	}
}

// A padded value typed in place of NAME=FILE reads as a NAME with no FILE: it
// is refused before the mark, which would repeat it, is looked for.
func TestFillUserDataPaddedValueIsNotEchoed(t *testing.T) {
	for _, spec := range []string{"QUJD=", "QUJD=="} {
		out, err := fillUserData([]byte("no mark"), []string{spec})
		if out != nil || err == nil || !strings.Contains(err.Error(), "want NAME=FILE") || strings.Contains(err.Error(), "QUJD") {
			t.Errorf("%s: %q %v", spec, out, err)
		}
	}
}

// The limit is on what is sent: exactly the limit passes, one more does not.
func TestFillUserDataSizeBoundary(t *testing.T) {
	posixModes(t)
	val := writeTemp(t, strings.Repeat("a", maxUserData-1), 0o600)
	if got, err := fillUserData([]byte("x@A@"), []string{"A=" + val}); err != nil || len(got) != maxUserData {
		t.Errorf("at the limit: %d %v", len(got), err)
	}
	if _, err := fillUserData([]byte("xx@A@"), []string{"A=" + val}); err == nil {
		t.Error("one byte over the limit accepted")
	}
}

func TestFillValueSwappedAndUnreadable(t *testing.T) {
	posixModes(t)
	good := writeTemp(t, secretValue, 0o600)
	other := writeTemp(t, "b3RoZXI=", 0o600)
	prev := openFill
	t.Cleanup(func() { openFill = prev })

	for _, c := range []struct {
		open func(string) (*os.File, error)
		want string
	}{
		{func(string) (*os.File, error) { return os.Open(other) }, "changed while it was being opened"},
		{func(p string) (*os.File, error) { return os.OpenFile(p, os.O_WRONLY, 0) }, "bad file descriptor"},
	} {
		openFill = c.open
		if _, err := fillValue(good); err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), good) {
			t.Errorf("want %q, got %v", c.want, err)
		}
	}
}

func TestCreateFilledRequestErrorIsWithheld(t *testing.T) {
	posixModes(t)
	tmpl := writeTemp(t, fillTemplate, 0o600)
	val := writeTemp(t, secretValue, 0o600)
	echo := func(status int, cut bool) func(http.ResponseWriter, *http.Request) bool {
		return func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method != http.MethodPost || r.URL.Path != "/compute/v2.1/servers" {
				return false
			}
			b, _ := io.ReadAll(r.Body)
			if cut {
				// An accepted status with a body that is not JSON.
				w.Header().Set("Content-Type", "application/json")
			}
			w.WriteHeader(status)
			_, _ = w.Write(append([]byte(secretValue+" "), b...))
			return true
		}
	}
	for _, c := range []struct {
		status int
		cut    bool
		want   string
	}{
		{http.StatusBadRequest, false, "server: Nova answered HTTP 400; its message is withheld"},
		{http.StatusAccepted, true, "server: the create request failed; the error is withheld"},
	} {
		f := newFake(t)
		f.override = echo(c.status, c.cut)
		out, err := run(noKeyArgs("--no-key", "--user-data-file="+tmpl, "--user-data-fill=ENCODED_JIT_CONFIG="+val)...)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("HTTP %d: %v", c.status, err)
			continue
		}
		assertNoSecret(t, out, err.Error())
	}
	// Without a filled value Nova's reason is still shown.
	f := newFake(t)
	f.override = echo(http.StatusBadRequest, false)
	if _, err := run(noKeyArgs("--no-key")...); err == nil || !strings.Contains(err.Error(), secretValue) {
		t.Errorf("Nova's message lost: %v", err)
	}
}
