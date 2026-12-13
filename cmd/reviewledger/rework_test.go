// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	rl "github.com/go-fleettools/fleettools/internal/reviewledger"
	"github.com/go-hamadryad/hamadryad/cobra"
)

const reviewText = "Verdict: approve\nhead " + head + "\n"

// recordReview posts a review as the subagent "rev-1" so that the gate has a
// signed record for url.
func recordReview(t *testing.T, ff fakeFetch) {
	t.Helper()
	setup(t, ff)
	bf := writeBody(t, reviewText)
	_, e := run(t, payload(t, postPayload(bf, "rev-1", "reviewer", url+"\n")), "--hook")
	if !strings.Contains(e, "recorded") {
		t.Fatalf("not recorded: %s", e)
	}
}

func gate(t *testing.T, command string) string {
	t.Helper()
	out, _ := run(t, payload(t, map[string]any{
		"hook_event_name": "PreToolUse", "tool_name": "Bash", "agent_id": "",
		"tool_input": map[string]string{"command": command},
	}), "--hook")
	return out
}

// Fix 1: the record is bound to the pull request actually being merged.
func TestReviewOfAnotherPullRequestIsRefused(t *testing.T) {
	recordReview(t, fakeFetch{author: "bot", head: head, body: []byte(reviewText)})
	for name, c := range map[string]struct{ command, want string }{
		"other number":         {"ghmerge o/r 8 --review " + url, "merges o/r#8"},
		"other repository":     {"ghmerge x/r 7 --review " + url, "merges x/r#7"},
		"release, other":       {"ghrelease o/r 8 v1.0.0 --review " + url, "merges o/r#8"},
		"repository unnamed":   {"ghmerge 7 --review " + url, "owner/repo"},
		"flag before":          {"ghmerge --wait 5m o/r 9 --review " + url, "merges o/r#9"},
		"two invocations":      {"ghmerge o/r 7 --review " + url + " && ghmerge o/r 8 --review " + url, "more than one"},
		"unknown flag":         {"ghmerge --frobnicate o/r 7 --review " + url, "frobnicate"},
		"quoted value, spaced": {`ghmerge --issues-waiver "see o/r 7" o/r 8 --review ` + url, "does not close"},
		"quoted value, equals": {`ghmerge --issues-waiver="see o/r 7" o/r 8 --review ` + url, "does not close"},
	} {
		out := gate(t, c.command)
		if !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, c.want) {
			t.Errorf("%s: want deny %q, got %q", name, c.want, out)
		}
	}
	// Controls: the pull request the review is for passes, whatever the flags.
	for name, command := range map[string]string{
		"merge":          "ghmerge o/r 7 --review " + url,
		"release":        "ghrelease o/r 7 v1.0.0 --review " + url,
		"flag first":     "ghmerge --wait 5m o/r 7 --review " + url,
		"bool flag":      "ghmerge --squash=false o/r 7 --review " + url,
		"equals form":    "ghmerge --review=" + url + " o/r 7",
		"repo upper":     "ghmerge O/R 7 --review " + url,
		"quoted":         `ghmerge "o/r" 7 --review ` + url,
		"then something": "ghmerge o/r 7 --review " + url + " && echo 8",
	} {
		if out := gate(t, command); out != "" {
			t.Errorf("%s: denied %s", name, out)
		}
	}
}

// A payload that parses but names no known event, holding a gated command,
// refuses; one holding nothing gated (or a known harmless event) is ignored.
func TestUnknownEventRefusesAGatedCommand(t *testing.T) {
	recordReview(t, fakeFetch{author: "bot", head: head, body: []byte(reviewText)})
	cmdline := map[string]string{"command": "ghmerge o/r 8 --review " + url}
	for name, ev := range map[string]any{"missing": nil, "misspelt": "preToolUse", "empty": ""} {
		m := map[string]any{"tool_name": "Bash", "tool_input": cmdline}
		if ev != nil {
			m["hook_event_name"] = ev
		}
		out, e := run(t, payload(t, m), "--hook")
		if !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, "unknown hook event") {
			t.Errorf("%s: want deny, got %q", name, out)
		}
		if !strings.Contains(e, "NOT judged") {
			t.Errorf("%s: stderr %q", name, e)
		}
	}
	for name, in := range map[string]string{
		"null": "null", "empty object": "{}",
		"ungated": `{"hook_event_name":"Other","tool_name":"Bash","tool_input":{"command":"ls"}}`,
	} {
		out, e := run(t, in, "--hook")
		if out != "" || e != "" {
			t.Errorf("%s: out %q err %q", name, out, e)
		}
	}
}

// Fix 2a: a payload the hook cannot read refuses and names the cause.
func TestUnreadablePayloadRefuses(t *testing.T) {
	setup(t, fakeFetch{})
	pre := func(pad string) string {
		return payload(t, map[string]any{
			"session_id": "s", "hook_event_name": "PreToolUse", "tool_name": "Bash",
			"tool_input": map[string]string{"command": "ghmerge o/r 7 --review " + url + " # " + pad},
		})
	}
	post := payload(t, map[string]any{
		"session_id": "s", "hook_event_name": "PostToolUse", "tool_name": "Bash",
		"tool_input":    map[string]string{"command": "ls"},
		"tool_response": map[string]string{"stdout": strings.Repeat("x", rl.MaxHook)},
	})
	cases := []struct {
		name, in string
		deny     bool
		want     string
	}{
		{"oversize pre", pre(strings.Repeat("x", rl.MaxHook)), true, "over the bound"},
		{"not json", "not json", true, "payload unreadable"},
		{"empty", "", true, "payload unreadable"},
		// A PostToolUse payload gates nothing: the missing record refuses the merge.
		{"oversize post", post, false, "over the bound"},
	}
	for _, c := range cases {
		out, e := run(t, c.in, "--hook")
		denied := strings.Contains(out, `"permissionDecision":"deny"`)
		if denied != c.deny || !strings.Contains(e+out, c.want) || !strings.Contains(e, "NOT judged") {
			t.Errorf("%s: denied=%v out=%q err=%q", c.name, denied, out, e)
		}
	}
	// At the bound exactly, the payload is read and judged.
	if out, _ := run(t, pre(""), "--hook"); !strings.Contains(out, "no signed record") {
		t.Errorf("readable payload not judged: %q", out)
	}
}

// Fix 2b: a hook run that exits non-zero refuses and names its status.
func TestFailedHookRunRefuses(t *testing.T) {
	old := drive
	t.Cleanup(func() { drive = old })
	drive = func(*cobra.Command, []string, io.Writer, io.Writer) int { return 3 }
	var out, errw bytes.Buffer
	entry([]string{"--hook"}, &out, &errw, func() { t.Fatal("plain path taken") })
	if !strings.Contains(out.String(), `"permissionDecision":"deny"`) || !strings.Contains(out.String(), "status 3") {
		t.Fatalf("out=%q", out.String())
	}
	if !strings.Contains(errw.String(), "NOT judged") {
		t.Fatalf("err=%q", errw.String())
	}
	out.Reset()
	drive = func(*cobra.Command, []string, io.Writer, io.Writer) int { return 0 }
	entry([]string{"--hook"}, &out, &errw, func() {})
	if out.Len() != 0 {
		t.Fatalf("clean run wrote %q", out.String())
	}
}

// Fix 3: a comment by another login still needs a signed record.
func TestAnotherLoginNeedsARecord(t *testing.T) {
	setup(t, fakeFetch{author: "alice", head: head, body: []byte("LGTM")})
	if out := gate(t, "ghmerge o/r 7 --review "+url); !strings.Contains(out, "no signed record") {
		t.Fatalf("got %q", out)
	}
}

// Fix 4a: the record holds the hash of the comment as GitHub stores it.
func TestRecordHashesTheStoredBody(t *testing.T) {
	stored := reviewText + "\n\nprivate path waived: reason\n"
	setup(t, fakeFetch{author: "bot", head: head, body: []byte(stored)})
	bf := writeBody(t, reviewText)
	_, e := run(t, payload(t, postPayload(bf, "rev-1", "reviewer", url+"\n")), "--hook")
	if !strings.Contains(e, "recorded") {
		t.Fatalf("not recorded: %s", e)
	}
	if out := gate(t, "ghmerge o/r 7 --review "+url); out != "" {
		t.Fatalf("honest review denied: %s", out)
	}
	lp, _ := rl.LedgerPath()
	recs, _, err := rl.Ledger{Path: lp}.Read()
	if err != nil || len(recs) != 1 || recs[0].BodySHA256 != rl.BodyHash([]byte(stored)) {
		t.Fatalf("%v %+v", err, recs)
	}
}

// A comment that is not the body ghissue was given is not recorded, and an
// unreadable comment is not recorded either.
func TestRecordNeedsTheStoredBodyToMatch(t *testing.T) {
	for name, ff := range map[string]fakeFetch{
		"another text":      {author: "bot", head: head, body: []byte("Verdict: approve\nother\nhead " + head + "\n")},
		"unreadable":        {commentErr: io.ErrUnexpectedEOF},
		"no verdict":        {author: "bot", head: head, body: []byte("hello " + head)},
		"stored over bound": {author: "bot", head: head, body: append([]byte(reviewText), bytes.Repeat([]byte("x"), maxBody)...)},
	} {
		setup(t, ff)
		bf := writeBody(t, reviewText)
		_, e := run(t, payload(t, postPayload(bf, "rev-1", "reviewer", url+"\n")), "--hook")
		if !strings.Contains(e, "NOT recorded") || ledgerExists(t) {
			t.Errorf("%s: %q", name, e)
		}
	}
}

// The cause is named: an unreadable comment and an unavailable fetcher are
// reported as such, not as a mismatching body.
func TestRecordNamesWhyTheCommentWasNotRead(t *testing.T) {
	setup(t, fakeFetch{commentErr: io.ErrUnexpectedEOF})
	bf := writeBody(t, reviewText)
	_, e := run(t, payload(t, postPayload(bf, "rev-1", "reviewer", url+"\n")), "--hook")
	if !strings.Contains(e, "unreadable after posting") || ledgerExists(t) {
		t.Errorf("comment error: %q", e)
	}
	newFetcher = func() (Fetcher, error) {
		return fakeFetch{author: "bot", head: head, body: []byte(reviewText)}, errors.New("no token")
	}
	_, e = run(t, payload(t, postPayload(bf, "rev-1", "reviewer", url+"\n")), "--hook")
	if !strings.Contains(e, "unreadable after posting: no token") || ledgerExists(t) {
		t.Errorf("fetcher error: %q", e)
	}
}

// Fix 4b: a relative --body-file is read from the payload's cwd.
func TestRelativeBodyFileUsesPayloadCwd(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "rev.md"), []byte(reviewText), 0o600); err != nil {
		t.Fatal(err)
	}
	post := func(cwd string) map[string]any {
		m := postPayload("rev.md", "rev-1", "reviewer", url+"\n")
		if cwd != "" {
			m["cwd"] = cwd
		}
		return m
	}
	setup(t, fakeFetch{author: "bot", head: head, body: []byte(reviewText)})
	_, e := run(t, payload(t, post(dir)), "--hook")
	if !strings.Contains(e, "recorded") || strings.Contains(e, "NOT") {
		t.Fatalf("relative path with cwd: %q", e)
	}
	// Without a cwd the path cannot be placed: the cause is named, not guessed.
	setup(t, fakeFetch{author: "bot", head: head, body: []byte(reviewText)})
	_, e = run(t, payload(t, post("")), "--hook")
	if !strings.Contains(e, "NOT recorded") || !strings.Contains(e, "cwd") || ledgerExists(t) {
		t.Fatalf("relative path without cwd: %q", e)
	}
	// A cwd that is itself relative is no better.
	setup(t, fakeFetch{author: "bot", head: head, body: []byte(reviewText)})
	_, e = run(t, payload(t, post("rel/dir")), "--hook")
	if !strings.Contains(e, "NOT recorded") || ledgerExists(t) {
		t.Fatalf("relative cwd: %q", e)
	}
}

// Fix 5b: ledger lines that cannot be read are surfaced, on a refusal and on
// a pass alike.
func TestUnreadableLedgerLinesAreSurfaced(t *testing.T) {
	recordReview(t, fakeFetch{author: "bot", head: head, body: []byte(reviewText)})
	lp, _ := rl.LedgerPath()
	f, err := os.OpenFile(lp, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("garbage\n{\"v\":2}\n")
	f.Close()

	command := payload(t, map[string]any{
		"hook_event_name": "PreToolUse", "tool_name": "Bash", "agent_id": "",
		"tool_input": map[string]string{"command": "ghmerge o/r 7 --review " + url},
	})
	out, e := run(t, command, "--hook")
	if out != "" || !strings.Contains(e, "2 ledger line(s) unreadable") {
		t.Fatalf("pass: out=%q err=%q", out, e)
	}
	newFetcher = func() (Fetcher, error) {
		return fakeFetch{author: "bot", head: head, body: []byte("changed")}, nil
	}
	out, e = run(t, command, "--hook")
	if !strings.Contains(out, "body changed") || !strings.Contains(out, "2 ledger line(s) unreadable") || !strings.Contains(e, "2 ledger line(s)") {
		t.Fatalf("refusal: out=%q err=%q", out, e)
	}
}
