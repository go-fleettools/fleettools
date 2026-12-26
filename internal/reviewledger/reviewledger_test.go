// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package reviewledger

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	url   = "https://github.com/o/r/pull/7#issuecomment-99"
	head  = "0123456789abcdef0123456789abcdef01234567"
	head2 = "fedcba9876543210fedcba9876543210fedcba98"
)

var key = bytes.Repeat([]byte{7}, 32)

func body() []byte { return []byte("Verdict: approve\nHead " + head + "\n") }

func rec(mod func(*Record)) Record {
	r := Record{V: Version, URL: url, Repo: "o/r", Number: 7, Heads: []string{head},
		SessionID: "s1", AgentID: "agent-rev", AgentType: "reviewer",
		Time: "2026-12-12T12:00:00Z", BodySHA256: BodyHash(body())}
	if mod != nil {
		mod(&r)
	}
	return Sign(key, r)
}

func facts(mod func(*Facts)) Facts {
	f := Facts{Repo: "o/r", Number: 7, PRHead: head, CommentBody: body()}
	if mod != nil {
		mod(&f)
	}
	return f
}

func TestVerify(t *testing.T) {
	cases := []struct {
		name   string
		r      Record
		f      Facts
		caller string
		key    []byte
		want   string // "" = pass
	}{
		{"independent reviewer", rec(nil), facts(nil), "agent-impl", key, ""},
		{"independent security", rec(func(r *Record) { r.AgentType = "security" }), facts(nil), "", key, ""},
		{"edited body", rec(nil), facts(func(f *Facts) { f.CommentBody = append(body(), '!') }), "agent-impl", key, "body changed"},
		{"different head SHA", rec(nil), facts(func(f *Facts) { f.PRHead = head2 }), "agent-impl", key, "not the head"},
		{"short head", rec(nil), facts(func(f *Facts) { f.PRHead = head[:7] }), "agent-impl", key, "not the head"},
		{"caller is the poster", rec(nil), facts(nil), "agent-rev", key, "NOT independent"},
		{"main session poster", rec(func(r *Record) { r.AgentID = "" }), facts(nil), "", key, "main session"},
		{"wrong type", rec(func(r *Record) { r.AgentType = "implementer" }), facts(nil), "x", key, "agent_type"},
		{"empty type", rec(func(r *Record) { r.AgentType = "" }), facts(nil), "x", key, "agent_type"},
		{"foreign key", rec(nil), facts(nil), "x", bytes.Repeat([]byte{8}, 32), "signature"},
		{"empty key", rec(nil), facts(nil), "x", nil, "signature"},
		{"other PR", rec(nil), facts(func(f *Facts) { f.Number = 8 }), "x", key, "another pull request"},
		{"tampered type", func() Record { r := rec(nil); r.AgentType = "reviewer"; r.AgentID = "evil"; return r }(), facts(nil), "x", key, "signature"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := Verify(c.key, []Record{c.r}, url, c.f, Caller{AgentID: c.caller})
			if c.want == "" {
				if err != nil {
					t.Fatalf("want pass, got %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("want %q, got %v", c.want, err)
			}
		})
	}
}

func TestVerifyNoRecord(t *testing.T) {
	if err := Verify(key, nil, url, facts(nil), Caller{}); !errors.Is(err, ErrNoRecord) {
		t.Fatalf("got %v", err)
	}
	other := rec(func(r *Record) { r.URL = "https://github.com/o/r/pull/7#issuecomment-1" })
	if err := Verify(key, []Record{other}, url, facts(nil), Caller{}); !errors.Is(err, ErrNoRecord) {
		t.Fatalf("a record for another comment must not answer: %v", err)
	}
}

// A fresh record after an edit passes again; the stale one alone does not.
func TestVerifyFreshRecordAfterEdit(t *testing.T) {
	edited := append(body(), []byte("more\n")...)
	old := rec(nil)
	fresh := rec(func(r *Record) { r.BodySHA256 = BodyHash(edited) })
	f := facts(func(f *Facts) { f.CommentBody = edited })
	if Verify(key, []Record{old}, url, f, Caller{AgentID: "c"}) == nil {
		t.Fatal("stale record accepted")
	}
	if err := Verify(key, []Record{old, fresh}, url, f, Caller{AgentID: "c"}); err != nil {
		t.Fatal(err)
	}
}

func TestParseRecordRefuses(t *testing.T) {
	good, _ := rec(nil).Line()
	if _, err := ParseRecord(good); err != nil {
		t.Fatal(err)
	}
	bad := map[string]string{
		"unknown field": strings.Replace(string(good), `"v":1`, `"v":1,"x":2`, 1),
		"version":       strings.Replace(string(good), `"v":1`, `"v":2`, 1),
		"trailing":      string(good) + `{}`,
		"short sha":     strings.Replace(string(good), head, head[:39], 1),
		"upper sha":     strings.Replace(string(good), head, strings.ToUpper(head), 1),
		"url":           strings.Replace(string(good), "github.com", "evil.example", 1),
		"huge":          strings.Repeat("x", MaxLine+1),
		"empty":         "",
		"control":       strings.Replace(string(good), "agent-rev", `a\u0001b`, 1),
	}
	for n, l := range bad {
		if _, err := ParseRecord([]byte(l)); err == nil {
			t.Errorf("%s: accepted", n)
		}
	}
}

func TestLedgerRoundTripAndMode(t *testing.T) {
	p := filepath.Join(t.TempDir(), "d", "ledger.jsonl")
	l := Ledger{Path: p}
	if err := l.Append(rec(nil)); err != nil {
		t.Fatal(err)
	}
	if err := l.Append(rec(func(r *Record) { r.AgentID = "second" })); err != nil {
		t.Fatal(err)
	}
	f, _ := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString("not json\n" + strings.Repeat("y", MaxLine*3) + "\n")
	f.Close()
	recs, bad, err := l.Read()
	if err != nil || len(recs) != 2 || bad != 2 {
		t.Fatalf("recs=%d bad=%d err=%v", len(recs), bad, err)
	}
	st, _ := os.Stat(p)
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", st.Mode())
	}
	if _, _, err := (Ledger{Path: filepath.Join(t.TempDir(), "none")}).Read(); err != nil {
		t.Fatal("a missing ledger is empty, not an error")
	}
}

func TestHasVerdictLine(t *testing.T) {
	for in, want := range map[string]bool{
		"Verdict: approve":      true,
		"intro\n**Verdict:** x": true,
		"  > Verdict: block":    true,
		"text Verdict: approve": false,
		"verdict: approve":      false,
		"":                      false,
		"## Verdict: changes":   true,
	} {
		if got := HasVerdictLine([]byte(in)); got != want {
			t.Errorf("%q: got %v", in, got)
		}
	}
}

func TestHeadSHAs(t *testing.T) {
	long := strings.Repeat("a", 64)
	got := HeadSHAs([]byte(head + " " + head + " " + head2 + " " + long + " " + head[:39]))
	if len(got) != 2 || got[0] != head || got[1] != head2 {
		t.Fatalf("got %v", got)
	}
}

func TestParseCommentURL(t *testing.T) {
	if r, n, id, ok := ParseCommentURL(url); !ok || r != "o/r" || n != 7 || id != "99" {
		t.Fatal(r, n, id, ok)
	}
	for _, u := range []string{"", url + "x", "http://github.com/o/r/pull/7#issuecomment-99", "https://github.com/o/r/pull/0#issuecomment-1", "https://github.com/o/r/pull/7"} {
		if _, _, _, ok := ParseCommentURL(u); ok {
			t.Errorf("accepted %q", u)
		}
	}
}

func TestCommandParsing(t *testing.T) {
	if p, ok, err := GhissueBodyFile(`cd x && ghissue o/r 7 comment --body-file /a/b.md`); err != nil || !ok || p != "/a/b.md" {
		t.Fatal(p, ok, err)
	}
	if p, ok, err := GhissueBodyFile(`~/.local/bin/ghissue o/r 7 comment --body-file="/a b"`); err != nil || !ok || p != "/a b" {
		t.Fatalf("a quoted path is resolved by the parser: %q %v %v", p, ok, err)
	}
	if _, ok, _ := GhissueBodyFile(`ghmerge --body-file x`); ok {
		t.Fatal("not ghissue")
	}
	if _, _, err := GhissueBodyFile(`ghissue o/r 7 comment --body-file "$F"`); err == nil {
		t.Fatal("a dynamic body file must be refused")
	}
	u, g, err := ReviewURLs(`ghmerge o/r 7 --review ` + url)
	if err != nil || !g || len(u) != 1 || u[0] != url {
		t.Fatal(u, g, err)
	}
	if u, g, err := ReviewURLs(`sh -c "ghmerge o/r 7 --review ` + url + `"`); err != nil || !g || len(u) != 1 {
		t.Fatal(u, g, err)
	}
	if u, _, _ := ReviewURLs(`echo ghmerge`); len(u) != 0 {
		t.Fatal(u)
	}
	if u, g, err := ReviewURLs(`ghrelease --review=` + url + ` v1`); err != nil || !g || len(u) != 1 {
		t.Fatal(u, g, err)
	}
	if _, _, err := ReviewURLs(`ghmerge o/r 7 --review "$U"`); err == nil {
		t.Fatal("a dynamic review URL must be refused")
	}
}

func TestCaptureAndFields(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cap")
	raw := []byte(`{"hook_event_name":"PreToolUse","session_id":"s","agent_id":"a1","agent_type":"reviewer","tool_name":"Bash"}`)
	p, err := Capture(dir, raw, time.Unix(1, 0))
	if err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(p)
	if st.Mode().Perm() != 0o600 {
		t.Fatal(st.Mode())
	}
	got, _ := os.ReadFile(p)
	if !bytes.Equal(got, raw) {
		t.Fatal("capture is not the raw bytes")
	}
	m, err := Fields(got)
	if err != nil || m["agent_id"] != "a1" || m["transcript_path"] != "<absent>" {
		t.Fatal(m, err)
	}
	if _, err := Capture(filepath.Join(dir, ".git", "x"), raw, time.Unix(2, 0)); err == nil {
		t.Fatal("capture inside .git accepted")
	}
}

func TestKeychain(t *testing.T) {
	var calls []string
	var stdins []string
	stored := ""
	k := Keychain{Exe: "/bin/hook", Run: func(stdin string, args ...string) (string, int, error) {
		calls = append(calls, args[0])
		stdins = append(stdins, stdin)
		if args[0] == "find-generic-password" {
			if stored == "" {
				return "", notFound, nil
			}
			return stored + "\n", 0, nil
		}
		f := strings.Fields(stdin)
		stored = f[6]
		return "", 0, nil
	}}
	if _, err := k.Key(false); err == nil {
		t.Fatal("read without create must fail when absent")
	}
	key1, err := k.Key(true)
	if err != nil || len(key1) != 32 {
		t.Fatal(err)
	}
	for _, c := range calls {
		if strings.Contains(c, stored) {
			t.Fatal("secret in argv")
		}
	}
	if !strings.Contains(stdins[len(stdins)-1], "-T /bin/hook") {
		t.Fatal("ACL not requested")
	}
	key2, err := k.Key(false)
	if err != nil || !bytes.Equal(key1, key2) {
		t.Fatal(err)
	}
	if _, err := (Keychain{Run: func(string, ...string) (string, int, error) { return "", notFound, nil }}).Key(true); err == nil {
		t.Fatal("empty Exe accepted")
	}
}

func FuzzParseRecord(f *testing.F) {
	good, _ := rec(nil).Line()
	f.Add(good)
	f.Add([]byte(`{}`))
	f.Add([]byte(`{"v":1,"heads":[]}`))
	f.Fuzz(func(t *testing.T, b []byte) {
		r, err := ParseRecord(b)
		if err != nil {
			return
		}
		line, err := r.Line()
		if err != nil {
			t.Fatal(err)
		}
		r2, err := ParseRecord(line)
		if err != nil || r2.URL != r.URL || r2.MAC != r.MAC || len(r2.Heads) != len(r.Heads) {
			t.Fatalf("not idempotent: %v", err)
		}
	})
}

func FuzzHasVerdictLine(f *testing.F) {
	f.Add([]byte("Verdict: ok"))
	f.Add([]byte("\n\n  **Verdict:"))
	f.Fuzz(func(t *testing.T, b []byte) {
		got := HasVerdictLine(b)
		if got && !bytes.Contains(b, []byte("Verdict:")) {
			t.Fatal("true without the word")
		}
		HeadSHAs(b)
	})
}
