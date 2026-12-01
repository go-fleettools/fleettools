package main

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"testing"
)

// callHook runs hookMode and splits its ONE JSON object back into the two
// channels older tests were written against: the decision stays in out, the
// systemMessage (the notices, which are no longer on stderr) goes to errOut.
// TestHookNoticesTravelAsASystemMessage asserts the real channel.
func callHook(out, errOut io.Writer, in io.Reader) int {
	var raw bytes.Buffer
	code := hookMode(&raw, errOut, in)
	if raw.Len() == 0 {
		return code
	}
	var o map[string]json.RawMessage
	if err := json.Unmarshal(raw.Bytes(), &o); err != nil {
		out.Write(raw.Bytes())
		return code
	}
	if m, ok := o["systemMessage"]; ok {
		var s string
		json.Unmarshal(m, &s)
		io.WriteString(errOut, s+"\n")
		delete(o, "systemMessage")
	}
	if len(o) > 0 {
		b, _ := json.Marshal(o)
		out.Write(append(b, '\n'))
	}
	return code
}

func TestHookNoticesTravelAsASystemMessage(t *testing.T) {
	bad := repoWith(t, map[string]string{"a/a.go": "package a\n\nfunc (\n"})
	norepo := t.TempDir()
	type msg struct {
		H   map[string]string `json:"hookSpecificOutput"`
		Msg string            `json:"systemMessage"`
	}
	run := func(cwd, cmd string) (msg, string) {
		var o, e bytes.Buffer
		if code := hookMode(&o, &e, strings.NewReader(hookJSON(t, cwd, cmd))); code != 0 {
			t.Fatalf("%q: exit %d", cmd, code)
		}
		var m msg
		if o.Len() > 0 {
			if err := json.Unmarshal(o.Bytes(), &m); err != nil {
				t.Fatalf("%q: stdout %q is not one JSON object: %v", cmd, o.String(), err)
			}
		}
		return m, e.String()
	}
	// a notice with no decision
	m, e := run(norepo, "gitpush")
	if m.H != nil || !strings.Contains(m.Msg, "NOT JUDGED") || e != "" {
		t.Errorf("not a repository: %+v stderr %q", m, e)
	}
	// a waiver: stamped, with its reason, in the systemMessage
	m, e = run(bad, "BUDGETGATE_SKIP=ship-it gitpush origin HEAD")
	if m.H != nil || !strings.Contains(m.Msg, `WAIVED by BUDGETGATE_SKIP="ship-it"`) || e != "" {
		t.Errorf("waiver: %+v stderr %q", m, e)
	}
	// a waiver without a reason: refused, and the notice says why
	for _, c := range []string{"BUDGETGATE_SKIP=1 gitpush origin HEAD", "BUDGETGATE_SKIP= gitpush origin HEAD"} {
		m, e = run(bad, c)
		if m.H["permissionDecision"] != "deny" || !strings.Contains(m.Msg, "needs a reason") || e != "" {
			t.Errorf("%q: %+v stderr %q", c, m, e)
		}
		// the refusal names the override LAST, with the reason requirement
		r := m.H["permissionDecisionReason"]
		i := strings.Index(r, skipEnv)
		if i < 0 || strings.Contains(r[i+len(skipEnv):], "NOT JUDGED") || !strings.Contains(r[i:], "<reason>") || !strings.HasSuffix(r, "stamped in the notice).") {
			t.Errorf("%q: the refusal does not close on the override: %q", c, r)
		}
	}
}
