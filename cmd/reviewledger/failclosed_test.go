// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"bytes"
	"strings"
	"testing"

	rl "github.com/go-fleettools/fleettools/internal/reviewledger"
	"github.com/go-hamadryad/hamadryad/cobra"
)

// #587: the shell, not whitespace, decides what the words of a command are. A
// spelling the shell reads as the gated tool is judged as the gated tool.
func TestShellSpellingsOfTheGatedToolAreJudged(t *testing.T) {
	recordReview(t, fakeFetch{author: "bot", head: head, body: []byte(reviewText)})
	for name, c := range map[string]struct{ command, want string }{
		"quote inside the program":  {`gh''merge o/r 8 --review ` + url, "merges o/r#8"},
		"escape inside the program": {`ghm\erge o/r 8 --review ` + url, "merges o/r#8"},
		"quote inside the flag":     {`ghmerge o/r 8 --re"view" ` + url, "merges o/r#8"},
		"quote opens inside a word": {`ghmerge --issues-waiver x"y o/r 7 z" o/r 8 --review ` + url, "merges o/r#8"},
		"whole flag=value quoted":   {`ghmerge "--issues-waiver=see o/r 7" o/r 8 --review ` + url, "merges o/r#8"},
		"adjacent quoted pieces":    {`ghmerge --issues-waiver 'see'" o/r 7" o/r 8 --review ` + url, "merges o/r#8"},
		"escaped quotes inside":     {`ghmerge --issues-waiver "a \" o/r 7 \" b" o/r 8 --review ` + url, "merges o/r#8"},
		"ANSI-C value":              {`ghmerge --issues-waiver $'a o/r 7' o/r 8 --review ` + url, "ANSI-C"},
		"wrapper env":               {`env X=1 ghmerge o/r 8 --review ` + url, "merges o/r#8"},
		"wrapper brief":             {`brief -n 5 -- ghmerge o/r 8 --review ` + url, "merges o/r#8"},
		"sh -c":                     {`bash -c 'ghmerge o/r 8 --review ` + url + `'`, "merges o/r#8"},
		"eval":                      {`eval "ghmerge o/r 8 --review ` + url + `"`, "merges o/r#8"},
		"subshell":                  {`(ghmerge o/r 8 --review ` + url + `)`, "merges o/r#8"},
		"group":                     {`{ ghmerge o/r 8 --review ` + url + `; }`, "merges o/r#8"},
		"after ||":                  {`false || ghmerge o/r 8 --review ` + url, "merges o/r#8"},
		"in a pipeline":             {`echo x | ghmerge o/r 8 --review ` + url, "merges o/r#8"},
		"in if":                     {`if true; then ghmerge o/r 8 --review ` + url + `; fi`, "merges o/r#8"},
		"in a substitution":         {`echo $(ghmerge o/r 8 --review ` + url + `)`, "merges o/r#8"},
		"after an echo of the name": {`echo ghmerge o/r 7; ghmerge o/r 8 --review ` + url, "merges o/r#8"},
		"parameter in program":      {`$P o/r 7 --review ` + url, "parameter expansion"},
		"parameter as number":       {`ghmerge o/r $N --review ` + url, "parameter expansion"},
		"parameter in review":       {`ghmerge o/r 7 --review "$U"`, "parameter expansion"},
		"parameter as flags":        {`ghmerge o/r 7 $F`, "parameter expansion"},
		"command substitution":      {`ghmerge o/r $(echo 7) --review ` + url, "command substitution"},
		"backquote":                 {"ghmerge o/r `echo 7` --review " + url, "command substitution"},
		"process substitution":      {`ghmerge o/r 7 --review ` + url + ` <(echo)`, "process substitution"},
		"glob in program":           {`./ghm*rge o/r 7 --review ` + url, "glob"},
		"glob in repository":        {`ghmerge o/* 7 --review ` + url, "glob"},
		"does not parse":            {`ghmerge o/r 7 --review ` + url + ` )(`, "does not parse"},
	} {
		out := gate(t, c.command)
		if !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, c.want) {
			t.Errorf("%s: want deny %q, got %q", name, c.want, out)
		}
	}
	// Controls: the same shapes naming the reviewed pull request pass.
	for name, command := range map[string]string{
		"quoted value, other numbers": `ghmerge --issues-waiver "see o/r 8" o/r 7 --review ` + url,
		"escaped repository":          `ghmerge o\/r 7 --review ` + url,
		"echo of a merge, then ours":  `echo ghmerge o/r 8; ghmerge o/r 7 --review ` + url,
		"wrapper":                     `env X=1 ghmerge o/r 7 --review ` + url,
		"sh -c":                       `sh -c "ghmerge o/r 7 --review ` + url + `"`,
		"unrelated dynamic command":   `echo $HOME $(date) > out.txt`,
	} {
		if out := gate(t, command); out != "" {
			t.Errorf("%s: denied %s", name, out)
		}
	}
}

// #588: a payload that does not say which tool ran what is refused (PreToolUse
// or any unknown event) or reported (PostToolUse), never passed in silence.
func TestPayloadWithoutToolOrCommandFailsClosed(t *testing.T) {
	setup(t, fakeFetch{})
	cmdline := map[string]string{"command": "ghmerge o/r 8 --review " + url}
	for name, c := range map[string]struct {
		in   map[string]any
		want string
	}{
		"no tool_name":      {map[string]any{"hook_event_name": "PreToolUse", "tool_input": cmdline}, "tool_name"},
		"renamed tool_name": {map[string]any{"hook_event_name": "PreToolUse", "toolName": "Bash", "tool_input": cmdline}, "tool_name"},
		"lower-case bash":   {map[string]any{"hook_event_name": "PreToolUse", "tool_name": "bash", "tool_input": cmdline}, "bash"},
		"another name":      {map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Shell", "tool_input": cmdline}, "Shell"},
		"no command":        {map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Bash", "tool_input": map[string]string{}}, "tool_input.command"},
		"renamed command":   {map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Bash", "tool_input": map[string]string{"cmd": "ls"}}, "tool_input.command"},
		"no tool_input":     {map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Bash"}, "tool_input.command"},
		"empty object":      {map[string]any{}, "tool_name"},
		"unknown event":     {map[string]any{"hook_event_name": "Other", "tool_input": cmdline}, "tool_name"},
		"no event":          {map[string]any{"tool_input": cmdline}, "tool_name"},
	} {
		out, e := run(t, payload(t, c.in), "--hook")
		if !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, c.want) || !strings.Contains(e, "NOT judged") {
			t.Errorf("%s: want deny naming %q, got out %q err %q", name, c.want, out, e)
		}
	}
	if out, e := run(t, "null", "--hook"); !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(e, "NOT judged") {
		t.Errorf("null: out %q err %q", out, e)
	}
	// PostToolUse gates nothing: it says so on stderr and writes no decision.
	for name, in := range map[string]map[string]any{
		"post, no tool_name": {"hook_event_name": "PostToolUse", "tool_input": cmdline},
		"post, no command":   {"hook_event_name": "PostToolUse", "tool_name": "Bash"},
		"post, lower-case":   {"hook_event_name": "PostToolUse", "tool_name": "bash", "tool_input": cmdline},
	} {
		out, e := run(t, payload(t, in), "--hook")
		if out != "" || !strings.Contains(e, "NOT judged") {
			t.Errorf("%s: out %q err %q", name, out, e)
		}
	}
	// Another tool with no command is not a Bash call: silent.
	for name, in := range map[string]map[string]any{
		"Read pre":  {"hook_event_name": "PreToolUse", "tool_name": "Read", "tool_input": map[string]string{"file_path": "/x"}},
		"Read post": {"hook_event_name": "PostToolUse", "tool_name": "Read"},
	} {
		if out, e := run(t, payload(t, in), "--hook"); out != "" || e != "" {
			t.Errorf("%s: out %q err %q", name, out, e)
		}
	}
}

// An unknown event with a Bash command whose gated words the shell would
// compute is refused: the command cannot be judged, whatever the event.
func TestUnknownEventWithADynamicGatedCommandIsRefused(t *testing.T) {
	setup(t, fakeFetch{})
	in := map[string]any{"hook_event_name": "Other", "tool_name": "Bash", "tool_input": map[string]string{"command": `ghmerge "$R" 8 --review ` + url}}
	out, e := run(t, payload(t, in), "--hook")
	if !strings.Contains(out, `"permissionDecision":"deny"`) || !strings.Contains(out, "parameter expansion") || !strings.Contains(e, "NOT judged") {
		t.Errorf("out %q err %q", out, e)
	}
}

// A ghissue comment whose --body-file the shell would compute is not recorded,
// and says so.
func TestPostWithADynamicBodyFileSaysItRecordedNothing(t *testing.T) {
	setup(t, fakeFetch{})
	out, e := run(t, hookJSON(t, "Bash", `ghissue o/r 7 comment --body-file "$F"`, url), "--hook")
	if out != "" || !strings.Contains(e, "NOT recorded") || ledgerExists(t) {
		t.Errorf("out %q err %q", out, e)
	}
}

// pre and post themselves judge only Bash: another tool is returned from
// before its command is read, even when main would not have sent it here.
func TestPreAndPostIgnoreAnotherTool(t *testing.T) {
	setup(t, fakeFetch{})
	var in rl.HookInput
	in.ToolName = "Read"
	in.ToolInput.Command = "ghmerge o/r 8 --review " + url
	var o, e bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&o)
	cmd.SetErr(&e)
	if err := pre(cmd, in); err != nil || o.Len() != 0 {
		t.Errorf("pre: %v %q", err, o.String())
	}
	in.ToolInput.Command = `ghissue o/r 7 comment --body-file "$F"`
	if err := post(cmd, in); err != nil || e.Len() != 0 {
		t.Errorf("post: %v %q", err, e.String())
	}
}
