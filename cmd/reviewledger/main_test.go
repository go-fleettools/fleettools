// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	rl "github.com/go-fleettools/fleettools/internal/reviewledger"
)

const (
	url  = "https://github.com/o/r/pull/7#issuecomment-99"
	head = "0123456789abcdef0123456789abcdef01234567"
)

type fakeKeys struct{ key []byte }

func (f fakeKeys) Key(bool) ([]byte, error) {
	if f.key == nil {
		return nil, errors.New("no key")
	}
	return f.key, nil
}

type fakeFetch struct {
	viewer, author, head string
	body                 []byte
	err                  error // all three, unless a more specific one is set
	viewerErr, headErr   error
	commentErr           error
}

func first(a, b error) error {
	if a != nil {
		return a
	}
	return b
}

func (f fakeFetch) Viewer() (string, error) { return f.viewer, first(f.viewerErr, f.err) }
func (f fakeFetch) Comment(string, string) (string, []byte, error) {
	return f.author, f.body, first(f.commentErr, f.err)
}
func (f fakeFetch) PRHead(string, int) (string, error) { return f.head, first(f.headErr, f.err) }

func setup(t *testing.T, ff fakeFetch) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	newKeys = func() rl.KeyStore { return fakeKeys{key: bytes.Repeat([]byte{3}, 32)} }
	newFetcher = func() (Fetcher, error) { return ff, nil }
	now = func() time.Time { return time.Unix(1_800_000_000, 0) }
}

func run(t *testing.T, in string, args ...string) (out, errOut string) {
	t.Helper()
	stdin = strings.NewReader(in)
	var o, e bytes.Buffer
	c := RootCmd()
	c.SetOut(&o)
	c.SetErr(&e)
	c.SetArgs(args)
	if err := c.Execute(); err != nil {
		e.WriteString(err.Error())
	}
	return o.String(), e.String()
}

func payload(t *testing.T, m map[string]any) string {
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func postPayload(bodyFile, agentID, agentType, stdout string) map[string]any {
	return map[string]any{
		"hook_event_name": "PostToolUse", "tool_name": "Bash", "session_id": "s1",
		"agent_id": agentID, "agent_type": agentType,
		"tool_input":    map[string]string{"command": "ghissue o/r 7 comment --body-file " + bodyFile},
		"tool_response": map[string]string{"stdout": stdout},
	}
}

func prePayload(agentID, review string) map[string]any {
	return map[string]any{
		"hook_event_name": "PreToolUse", "tool_name": "Bash", "agent_id": agentID,
		"tool_input": map[string]string{"command": "ghmerge o/r 7 --review " + review},
	}
}

func writeBody(t *testing.T, s string) string {
	p := filepath.Join(t.TempDir(), "b.md")
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// The whole path: a reviewer subagent posts, the main session merges.
func TestRecordThenGate(t *testing.T) {
	text := "Verdict: approve\nhead " + head + "\n"
	ff := fakeFetch{viewer: "bot", author: "bot", head: head, body: []byte(text)}
	setup(t, ff)
	bf := writeBody(t, text)

	_, e := run(t, payload(t, postPayload(bf, "rev-1", "reviewer", "posted "+url+"\n")), "--hook")
	if !strings.Contains(e, "recorded") {
		t.Fatalf("not recorded: %s", e)
	}
	lp, _ := rl.LedgerPath()
	if st, err := os.Stat(lp); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatal(err, st)
	}

	cases := []struct {
		name  string
		agent string
		ff    fakeFetch
		deny  string
	}{
		{"main session merges", "", ff, ""},
		{"other agent merges", "impl-1", ff, ""},
		{"poster merges itself", "rev-1", ff, "NOT independent"},
		{"edited comment", "", fakeFetch{viewer: "bot", author: "bot", head: head, body: []byte(text + "x")}, "body changed"},
		{"new head", "", fakeFetch{viewer: "bot", author: "bot", head: strings.Repeat("a", 40), body: []byte(text)}, "not the head"},
		{"human login passes", "rev-1", fakeFetch{viewer: "bot", author: "alice", head: head, body: []byte("LGTM")}, ""},
		{"fetch error fails closed", "", fakeFetch{err: errors.New("net")}, "NOT judged"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			newFetcher = func() (Fetcher, error) { return c.ff, nil }
			out, _ := run(t, payload(t, prePayload(c.agent, url)), "--hook")
			if c.deny == "" {
				if out != "" {
					t.Fatalf("denied: %s", out)
				}
				return
			}
			if !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, c.deny) {
				t.Fatalf("want deny %q, got %q", c.deny, out)
			}
		})
	}
}

func TestAgentPostedWithoutRecordFailsClosed(t *testing.T) {
	ff := fakeFetch{viewer: "bot", author: "bot", head: head, body: []byte("Verdict: approve")}
	setup(t, ff)
	out, _ := run(t, payload(t, prePayload("impl", url)), "--hook")
	if !strings.Contains(out, "no signed record") {
		t.Fatal(out)
	}
}

func TestRecordSkips(t *testing.T) {
	setup(t, fakeFetch{})
	lp, _ := rl.LedgerPath()
	for name, c := range map[string]struct{ body, stdout, want string }{
		"no verdict":  {"hello " + head, url, ""},
		"no url":      {"Verdict: ok " + head, "done", "NOT recorded"},
		"two urls":    {"Verdict: ok " + head, url + " " + strings.Replace(url, "99", "98", 1), "NOT recorded"},
		"no head sha": {"Verdict: ok abc1234", url, "no full 40-hex"},
	} {
		_, e := run(t, payload(t, postPayload(writeBody(t, c.body), "r", "reviewer", c.stdout)), "--hook")
		if c.want != "" && !strings.Contains(e, c.want) || c.want == "" && strings.Contains(e, "recorded") {
			t.Errorf("%s: stderr %q", name, e)
		}
		if _, err := os.Stat(lp); err == nil {
			t.Errorf("%s: ledger written", name)
		}
	}
}

func TestCaptureStoresRawBytes(t *testing.T) {
	setup(t, fakeFetch{})
	raw := `{"hook_event_name":"PreToolUse","agent_id":"a1","agent_type":"reviewer","tool_name":"Read"}`
	_, e := run(t, raw, "--capture")
	dir, _ := rl.CaptureDir()
	ents, err := os.ReadDir(dir)
	if err != nil || len(ents) != 1 {
		t.Fatalf("%v %v %s", ents, err, e)
	}
	got, _ := os.ReadFile(filepath.Join(dir, ents[0].Name()))
	if string(got) != raw {
		t.Fatal("not raw")
	}
	out, _ := run(t, "", "--inspect", filepath.Join(dir, ents[0].Name()))
	if !strings.Contains(out, "agent_id") || !strings.Contains(out, "a1") || !strings.Contains(out, "<absent>") {
		t.Fatal(out)
	}
	// An unparseable payload is still captured, and --hook says it did not judge.
	_, e = run(t, "not json", "--hook", "--capture")
	if !strings.Contains(e, "NOT judged") {
		t.Fatal(e)
	}
}

func TestNothingToDo(t *testing.T) {
	setup(t, fakeFetch{})
	if _, e := run(t, ""); !strings.Contains(e, "nothing to do") {
		t.Fatal(e)
	}
	if _, e := run(t, "", "--inspect"); !strings.Contains(e, "captured file") {
		t.Fatal(e)
	}
}

func TestHookMode(t *testing.T) {
	for in, want := range map[string]bool{"--hook": true, "--hook=false": false, "--hook=yes": true, "--capture": false} {
		if hookMode([]string{in}) != want {
			t.Errorf("%s", in)
		}
	}
}
