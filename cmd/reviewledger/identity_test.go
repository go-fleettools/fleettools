// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"strings"
	"testing"
)

// realPre is a PreToolUse(Bash) payload with the exact key names the harness
// writes (Claude Code 2.1.346, measured by the peer): the main thread carries
// no agent_id and no agent_type at all; a subagent adds both, with the SAME
// session_id and prompt_id as its parent.
func realPre(command, agentID, agentType string, inputExtra map[string]any) map[string]any {
	ti := map[string]any{"command": command, "description": "d"}
	for k, v := range inputExtra {
		ti[k] = v
	}
	m := map[string]any{
		"session_id": "s1", "transcript_path": "/x/t.jsonl", "cwd": "/x",
		"scratchpad_dir": "/x/s", "prompt_id": "p1", "permission_mode": "auto",
		"effort": map[string]any{"level": "high"}, "model": "m",
		"context_window":  map[string]any{"context_window_size": 200000},
		"hook_event_name": "PreToolUse", "tool_name": "Bash",
		"tool_input": ti, "tool_use_id": "tu1",
	}
	if agentID != "" {
		m["agent_id"], m["agent_type"] = agentID, agentType
	}
	return m
}

// (1) an absent agent_id is the main thread, not "unknown": a main-thread
// poster is refused as a reviewer, and a main-thread caller is a caller that
// is not the poster. (2) only agent_id tells a subagent from its parent: the
// poster and the main thread share session_id and prompt_id, and the poster
// merging is still refused. (3) identity is read from the top level of the
// payload, so an agent_id forged inside tool_input changes nothing.
func TestRealHookStdinIdentity(t *testing.T) {
	text := "Verdict: approve\nhead " + head + "\n"
	ff := fakeFetch{viewer: "bot", author: "bot", head: head, body: []byte(text)}
	setup(t, ff)
	bf := writeBody(t, text)
	post := postPayload(bf, "rev-1", "reviewer", "posted "+url+"\n")
	if _, e := run(t, payload(t, post), "--hook"); !strings.Contains(e, "recorded") {
		t.Fatalf("not recorded: %s", e)
	}
	merge := "ghmerge o/r 7 --review " + url
	cases := []struct {
		name  string
		in    map[string]any
		allow bool
	}{
		{"main thread, keys absent (1)", realPre(merge, "", "", nil), true},
		{"other subagent, same session (2)", realPre(merge, "impl-1", "implementer", nil), true},
		{"poster itself, same session and prompt (2)", realPre(merge, "rev-1", "reviewer", nil), false},
		{"main thread forging agent_id in tool_input (3)", realPre(merge, "", "", map[string]any{"agent_id": "other"}), true},
		{"poster forging another agent_id in tool_input (3)", realPre(merge, "rev-1", "reviewer", map[string]any{"agent_id": "other", "agent_type": "implementer"}), false},
	}
	for _, c := range cases {
		out, _ := run(t, payload(t, c.in), "--hook")
		if c.allow == strings.Contains(out, denied) {
			t.Errorf("%s: allow=%v, out=%q", c.name, c.allow, out)
		}
	}

	// (1) a poster with no agent_id (the main thread) never counts as a reviewer.
	setup(t, ff)
	mainPost := postPayload(bf, "", "", "posted "+url+"\n")
	delete(mainPost, "agent_id")
	delete(mainPost, "agent_type")
	run(t, payload(t, mainPost), "--hook")
	if out, _ := run(t, payload(t, realPre(merge, "impl-1", "implementer", nil)), "--hook"); !strings.Contains(out, denied) {
		t.Errorf("a main-thread post was accepted as a review: %q", out)
	}
}

// The renamed-fields refusal, on the real key names: tool_name or
// tool_input.command renamed (or the whole payload) is refused, not ignored.
func TestRealHookStdinRenamedFields(t *testing.T) {
	setup(t, fakeFetch{author: "bot", head: head, body: []byte(reviewText)})
	merge := "ghmerge o/r 8 --review " + url
	for name, mut := range map[string]func(map[string]any){
		"tool_name renamed":         func(m map[string]any) { m["toolName"] = m["tool_name"]; delete(m, "tool_name") },
		"tool_input renamed":        func(m map[string]any) { m["input"] = m["tool_input"]; delete(m, "tool_input") },
		"hook_event_name renamed":   func(m map[string]any) { m["event"] = m["hook_event_name"]; delete(m, "hook_event_name") },
		"command renamed":           func(m map[string]any) { m["tool_input"] = map[string]any{"cmd": merge} },
		"tool_input a string":       func(m map[string]any) { m["tool_input"] = merge },
		"tool_name of another tool": func(m map[string]any) { m["tool_name"] = "Shell" },
	} {
		in := realPre(merge, "", "", nil)
		mut(in)
		if out, _ := run(t, payload(t, in), "--hook"); !strings.Contains(out, denied) {
			t.Errorf("%s: not denied: %q", name, out)
		}
	}
}
