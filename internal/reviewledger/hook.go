// Copyright (c) the go-fleettools authors.
// SPDX-License-Identifier: BSD-3-Clause

package reviewledger

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// MaxHook bounds a hook payload read from stdin.
const MaxHook = 4 << 20

// HookInput is the part of a hook payload this tool reads. AgentID/AgentType
// are present for a subagent's tool call; whether an agent can forge them is
// what `reviewledger --capture` exists to settle.
type HookInput struct {
	SessionID      string `json:"session_id"`
	TranscriptPath string `json:"transcript_path"`
	EventName      string `json:"hook_event_name"`
	ToolName       string `json:"tool_name"`
	AgentID        string `json:"agent_id"`
	AgentType      string `json:"agent_type"`
	Cwd            string `json:"cwd"` // the harness's working directory for the call
	ToolInput      struct {
		Command string `json:"command"`
	} `json:"tool_input"`
	ToolResponse json.RawMessage `json:"tool_response"`
}

// ReadHook reads and parses one payload, bounded. raw is returned even when
// parsing fails, so a capture holds what really arrived.
func ReadHook(r io.Reader) (in HookInput, raw []byte, err error) {
	raw, err = io.ReadAll(io.LimitReader(r, MaxHook+1))
	if err != nil {
		return in, raw, err
	}
	if len(raw) > MaxHook {
		return in, raw[:MaxHook], errors.New("hook payload over the bound")
	}
	return in, raw, json.Unmarshal(raw, &in)
}

// Stdout extracts the Bash tool's stdout from tool_response, which the doc
// gives as an object with stdout/stderr; a bare string is accepted too.
func (h HookInput) Stdout() string {
	var o struct {
		Stdout string `json:"stdout"`
	}
	if json.Unmarshal(h.ToolResponse, &o) == nil && o.Stdout != "" {
		return o.Stdout
	}
	var s string
	if json.Unmarshal(h.ToolResponse, &s) == nil {
		return s
	}
	return ""
}

var anyCommentURL = regexp.MustCompile(`https://github\.com/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/(?:pull|issues)/[0-9]{1,9}#issuecomment-[0-9]{1,18}`)

// CommentURLs lists the comment URLs in text, in order of first appearance,
// each once however often it is printed.
func CommentURLs(text string) []string {
	var out []string
	for _, u := range anyCommentURL.FindAllString(text, -1) {
		if !contains(out, u) {
			out = append(out, u)
		}
	}
	return out
}

// EventHint names the hook event of a payload that did not parse whole,
// reading only the members that come before the damage. "" when it cannot
// tell. A PostToolUse payload gates nothing, so its caller need not refuse.
func EventHint(raw []byte) string {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return ""
	}
	// The loop ends on the first syntax error of a key token (err in its
	// condition, not a second refusal beside the Decode one below).
	var err error
	for err == nil && dec.More() {
		// Inside an object a token before More()==false is a key, always a
		// string: a non-string is a syntax error, which ends the loop.
		var kt json.Token
		kt, err = dec.Token()
		key, _ := kt.(string)
		var v json.RawMessage
		if dec.Decode(&v) != nil {
			return ""
		}
		if key == "hook_event_name" {
			var s string
			if json.Unmarshal(v, &s) != nil {
				return ""
			}
			return s
		}
	}
	return ""
}

// valueFlags take a value (`--f v` or `--f=v`); boolFlags do not. Together they
// are every flag of ghmerge and ghrelease at the time of writing. A flag in
// neither is refused by MergeTarget: guessing whether it eats the next word
// could name the wrong pull request.
var (
	valueFlags = []string{"--evidence", "--issues-waiver", "--no-release", "--no-review", "--review",
		"--token-file", "--wait", "--waive", "--backfill-max", "--main-evidence", "--no-sumdb",
		"--notes-file", "--replace-target", "--wait-main", "--wait-sumdb"}
	boolFlags = []string{"--delete-branch", "--squash", "--allow-lower", "--dry-run", "--make-latest",
		"--no-backfill", "--no-main-ci", "--release-only"}
	ownerRepo = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	allDigits = regexp.MustCompile(`^[0-9]{1,9}$`)
)

// MergeTarget names the pull request a ghmerge/ghrelease command line merges:
// the first two positional words, `owner/repo` then the number. It refuses
// what it cannot place, naming the cause, because a gate that does not know
// WHICH pull request is merged cannot say a review is for it.
func MergeTarget(command string) (repo string, number int, err error) {
	invs, err := invocations(command)
	if err != nil {
		return "", 0, err
	}
	var merges []invocation
	for _, iv := range invs {
		if iv.tool == "ghmerge" || iv.tool == "ghrelease" {
			merges = append(merges, iv)
		}
	}
	if len(merges) > 1 {
		return "", 0, errors.New("the command line names more than one ghmerge/ghrelease: run one per call so that its pull request is unambiguous")
	}
	if len(merges) == 0 {
		return "", 0, errors.New("no ghmerge/ghrelease on the command line")
	}
	// The words are the shell's own: a quoted value with spaces is ONE word, so
	// it cannot supply the positionals. A word the shell would compute is
	// refused wherever it stands before the positionals are complete.
	args := merges[0].args
	var pos []string
	for j := 0; j < len(args); j++ {
		if !args[j].static {
			return "", 0, errNotStatic(merges[0].tool, "a word", args[j])
		}
		t := args[j].text
		if strings.HasPrefix(t, "-") {
			name, _, has := strings.Cut(t, "=")
			switch {
			case contains(valueFlags, name):
				if !has {
					j++
					if j < len(args) && !args[j].static {
						return "", 0, errNotStatic(merges[0].tool, "the value of "+name, args[j])
					}
				}
			case contains(boolFlags, name):
			default:
				return "", 0, fmt.Errorf("flag %s is not one reviewledger knows, so it cannot tell whether it takes a value: name the pull request before the flags", name)
			}
			continue
		}
		pos = append(pos, t)
	}
	// ghrelease takes a tag after the number; ghmerge takes nothing after it.
	if max := map[string]int{"ghmerge": 2, "ghrelease": 3}[merges[0].tool]; len(pos) > max {
		return "", 0, fmt.Errorf("the command has %d positional words (%q ...): %s takes owner/repo and ONE pull request number, so the one reviewed cannot be told from the one merged", len(pos), pos[max], merges[0].tool)
	}
	if len(pos) == 0 || !ownerRepo.MatchString(pos[0]) {
		return "", 0, errors.New("the command does not name owner/repo before the pull request number: write `ghmerge owner/repo N`, so that the review can be tied to that pull request")
	}
	num := ""
	if len(pos) > 1 {
		num = pos[1]
	}
	if !allDigits.MatchString(num) {
		return "", 0, errors.New("the command does not name the pull request number after owner/repo")
	}
	n := 0
	fmt.Sscanf(num, "%d", &n)
	if n == 0 {
		return "", 0, errors.New("pull request number 0")
	}
	return pos[0], n, nil
}

func base(tok string) string { return tok[strings.LastIndexByte(tok, '/')+1:] }

// flagValue finds `--name value` or `--name=value` among the words of every
// call of one of tools. ok is false when no tool is called. A word of such a
// call that the shell would compute is an error: it could be the flag, or its
// value, and nothing here can tell.
func flagValue(command, name string, tools ...string) (vals []string, ok bool, err error) {
	invs, err := invocations(command)
	if err != nil {
		return nil, false, err
	}
	return flagValueIn(invs, name, tools...)
}

// flagValueIn is flagValue over invocations already listed.
func flagValueIn(invs []invocation, name string, tools ...string) (vals []string, ok bool, err error) {
	for _, iv := range invs {
		if !contains(tools, iv.tool) {
			continue
		}
		ok = true
		for j, w := range iv.args {
			switch {
			case !w.static:
				return nil, false, errNotStatic(iv.tool, "a word", w)
			case w.text == name && j+1 < len(iv.args):
				vals = append(vals, iv.args[j+1].text)
			case strings.HasPrefix(w.text, name+"="):
				vals = append(vals, strings.TrimPrefix(w.text, name+"="))
			}
		}
	}
	return vals, ok, nil
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

// GhissueBodyFile returns the --body-file of a command invoking ghissue.
func GhissueBodyFile(command string) (path string, ok bool, err error) {
	vals, ok, err := flagValue(command, "--body-file", "ghissue")
	if err != nil || !ok || len(vals) != 1 {
		return "", false, err
	}
	return vals[0], true, nil
}

// ResolveBodyFile places a --body-file path: a relative one is read from the
// working directory of the call as the harness reports it (the hook's own
// working directory is another place), which must itself be absolute.
func ResolveBodyFile(path, cwd string) (string, error) {
	if filepath.IsAbs(path) {
		return path, nil
	}
	if !filepath.IsAbs(cwd) {
		return "", fmt.Errorf("--body-file %q is relative and the hook input has no absolute cwd to place it", path)
	}
	return filepath.Join(cwd, path), nil
}

// ReviewURLs returns the --review values of a ghmerge/ghrelease command; gate
// is true when one of them is invoked at all. err is set when the command
// cannot be resolved statically (see shell.go): the caller refuses.
func ReviewURLs(command string) (urls []string, gate bool, err error) {
	cs, invs, err := parseCommand(command)
	if err != nil {
		return nil, false, err
	}
	urls, gate, err = flagValueIn(invs, "--review", "ghmerge", "ghrelease")
	if err != nil {
		return nil, false, err
	}
	if err := evidenceErr(command, cs, invs); err != nil {
		return nil, false, err
	}
	return urls, gate, nil
}

// CaptureDir is where raw hook payloads go: under the user config dir, never
// inside a repository.
func CaptureDir() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "fleettools", "reviewledger", "capture"), nil
}

// LedgerPath is the append-only JSONL.
func LedgerPath() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "fleettools", "reviewledger", "ledger.jsonl"), nil
}

// maxCaptures bounds the capture directory.
const maxCaptures = 500

// Capture writes the raw payload to dir (0700) as a 0600 file. It refuses a
// directory with .git in its path, and stops at maxCaptures files.
func Capture(dir string, raw []byte, now time.Time) (string, error) {
	for _, p := range strings.Split(filepath.ToSlash(dir), "/") {
		if p == ".git" {
			return "", errors.New("capture directory is inside a .git")
		}
	}
	mkerr := os.MkdirAll(dir, 0o700)
	ents, rderr := os.ReadDir(dir)
	if err := errors.Join(mkerr, rderr); err != nil {
		return "", err
	}
	if len(ents) >= maxCaptures {
		return "", fmt.Errorf("capture directory holds %d files: not writing more", len(ents))
	}
	name := filepath.Join(dir, fmt.Sprintf("%s-%d.json", now.UTC().Format("20060102T150405.000000000Z"), os.Getpid()))
	// A failed OpenFile leaves f nil, whose Write and Close report os.ErrInvalid.
	f, oerr := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	_, werr := f.Write(raw)
	return name, errors.Join(oerr, werr, f.Close())
}

// Fields reports which identity fields a captured payload carries, with their
// values, as a one-line summary per field. It is the judge of the forgeability
// test: what a subagent's call carries that the main session's does not.
func Fields(raw []byte) (map[string]string, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, k := range []string{"hook_event_name", "tool_name", "session_id", "agent_id", "agent_type", "transcript_path"} {
		if v, ok := m[k]; ok {
			var s string
			if json.Unmarshal(v, &s) != nil {
				s = string(v)
			}
			out[k] = s
		} else {
			out[k] = "<absent>"
		}
	}
	return out, nil
}
